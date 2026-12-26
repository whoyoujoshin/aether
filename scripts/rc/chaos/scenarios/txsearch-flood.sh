#!/bin/bash
# Whole-history transaction searches against a node under memory caps: Tokyo's public node, 2026-12-20/21.
#
# aether-1 then: CometBFT 0.38's kv indexer loads every matching
# transaction before it sorts and pages, so a search that matches the
# whole history (the explorer's "tx.height>0" every 6 s, or an address
# every find pays) cost about 840 MiB a request at 44,535 transactions.
# The public RPC node passed its MemoryHigh, filled swap and stalled,
# twice; the same searches against the sentry (Tokyo main) fit its
# unexplained memory and the 12-17 and 12-19 stalls.
#
# Here: v1 private behind sentry s1; v2, v3, v4 peer with s1 and each
# other; a public node pub (peers s1 and v2). A history of TXS
# transactions (bank sends between 16 accounts, each paying a fee, so the
# fee collector is a recipient in every one) is written first. Then pub
# is restarted under each memory regime and searched by C workers for
# FLOOD_S seconds; last, the same flood goes to the sentry.
#
#   scripts/rc/chaos/run.sh txsearch-flood      # about 40 minutes
. "$(dirname "$0")/../lib.sh"
TXS=${TXS:-40000}; FLOOD_S=${FLOOD_S:-60}; C=${C:-8}
CAP_MIB=${CAP_MIB:-1536}
chaos_init txsearch-flood
NODES="v1 s1 v2 v3 v4 pub"
VALIDATORS="v1:25 v2:25 v3:25 v4:25"
LINKS="v1>s1 v2>s1 v3>s1 v4>s1 v2>v3 v3>v4 v2>v4 pub>s1 pub>v2"
TIPNODES="v2 v3"
$BIN/chaosload keys -dir $S/spamkeys -n 16 > $S/fund.txt
FUND=$S/fund.txt
net_build
# The first third of the history is written with CometBFT's default
# mempool (5,000 transactions), the rest with 20,000 (what aether-1's
# operators set): a full mempool refuses every new transaction.
for n in $NODES; do cfg $n mempool size 5000; done
start_all
wait_height 3 90 || { echo "FAIL: no blocks"; exit 1; }

say "writing a history of $TXS transactions"
t0=$(date +%s)
m1=$($BIN/chaosload spam -dir $S/spamkeys -grpc 127.0.0.1:$(grpcp v2) -chain-id $CHAIN -total $((TXS/3)) 2>&1 | tail -1)
say "mempool 5000: $m1"
for n in $NODES; do cfg $n mempool size 20000; stop $n; start $n; sleep 6; done
m2=$($BIN/chaosload spam -dir $S/spamkeys -grpc 127.0.0.1:$(grpcp v2) -chain-id $CHAIN -total $((TXS*2/3)) 2>&1 | tail -1)
say "mempool 20000: $m2"
for i in $(seq 1 120); do [ "$(curl -s -m 2 127.0.0.1:$(rpcp v2)/num_unconfirmed_txs | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["n_txs"])')" = 0 ] && break; sleep 2; done
total=$(curl -s -m 60 "127.0.0.1:$(rpcp v2)/tx_search?query=%22tx.height%3E0%22&per_page=1" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["total_count"])')
say "history: $total transactions in $(tip) blocks, written in $(( $(date +%s) - t0 )) s; data dir of pub $(du -sm $(home pub)/data | cut -f1) MB"
FEECOL=$(HOME=$S/v2 $B q auth module-account fee_collector --node tcp://127.0.0.1:$(rpcp v2) -o json 2>/dev/null | python3 -c 'import json,sys;j=json.load(sys.stdin);print(j["account"].get("base_account",j["account"].get("value",{})).get("address",""))' 2>/dev/null)
ACC0=$(head -1 $S/fund.txt)
sampler 1

report "Writing the history (16 senders, each sending as fast as the node takes them): with \`[mempool] size = 5000\` (CometBFT's default) $m1; with 20000, $m2."
report ""
report "History: $total transactions. Each row: pub restarted under the regime, then $FLOOD_S s of searches from $C workers (unless the row says otherwise). The cap is a memory cgroup of $CAP_MIB MiB (what MemoryMax sets); this machine has no swap."
report ""
report "| Regime on the searched node | Search | Searches answered / failed | Median / slowest answer (s) | Peak memory (MiB) | Most blocks behind | /status unanswered (s of ${FLOOD_S}) | Killed and restarted | Caught up again after (s) |"
report "|---|---|---|---|---|---|---|---|---|"

restart_pub() { # cap(bytes or "") stall(yes/no) gomemlimit("" or value)
  supervise_stop pub; stop pub; kill9 pub 2>/dev/null; sleep 1
  NODE_CG[pub]=$1; NODE_CGSTALL[pub]=$2
  NODE_ENV[pub]=${3:+GOMEMLIMIT=$3}
  start pub
  local i; for i in $(seq 1 120); do t=$(tipof pub); [ "$t" != -1 ] && [ "$t" -ge $(( $(tip) - 1 )) ] && break; sleep 1; done
  sleep 3
}
flood_row() { # node regime-label search-label mode query [workers] [supervised yes/no]
  local n=$1 c=${6:-$C} t0 t1 f k0
  k0=$(oom_kills $n)
  [ "${7:-no}" = yes ] && supervise $n
  t0=$(now)
  if [ $5 = slab ]; then local h; h=$(tip); q="tx.height>=$((h-120)) AND tx.height<=$h"; else q=$5; fi
  if [ $4 = rpc ]; then tgt=${VIA_RPC:-http://127.0.0.1:$(rpcp $n)}; else tgt=${VIA_GRPC:-127.0.0.1:$(grpcp $n)}; fi
  f=$($BIN/chaosload flood -mode $4 -target $tgt -query "$q" -c $c -duration ${FLOOD_S}s -timeout 90s | tail -1)
  t1=$(now)
  # recovery: until the node is within one block of the others again
  local rec=none i t
  for i in $(seq 1 180); do t=$(tipof $n); [ "$t" != -1 ] && [ "$t" -ge $(( $(tip) - 1 )) ] && { rec=$i; break; }; sleep 1; done
  local st; st=$(stalls --from $t0 --to $t1 | grep "^  $n ")
  local restarts=0; [ -f $S/restarts.$n ] && restarts=$(cat $S/restarts.$n)
  local kills=$(( $(oom_kills $n) - k0 ))
  local stuck=""; [ "$(under_oom $n)" = 1 ] && stuck=" (still stopped at the cap when the flood ended)"
  [ "$rec" = none ] && rec="never (in 3 min)$stuck" || rec="$rec"
  report "| $2 | $3 | $(echo "$f" | python3 -c 'import json,sys;j=json.load(sys.stdin);print("%d / %d | %.1f / %.1f"%(j["ok"],j["err"],j["p50_s"],j["max_s"]))') | $(echo "$st" | awk '{print $(NF-1)}') | $(echo "$st" | awk '{print $4}') | $(echo "$st" | awk '{print $9}') | $kills killed, $restarts restarted | $rec |"
  supervise_stop $n; rm -f $S/restarts.$n
}
CAP=$(( CAP_MIB * 1024 * 1024 ))
G70=$(( CAP_MIB * 69 / 100 ))MiB

restart_pub "" no ""
flood_row pub "no cap, no GOMEMLIMIT" "GetTxsEvent, every bank send" grpc "message.action='/cosmos.bank.v1beta1.MsgSend'"
if [ "${ROWS:-all}" = all ]; then
restart_pub "" no ""
flood_row pub "no cap, no GOMEMLIMIT" "tx.height>0, 1 worker" rpc "tx.height>0" 1
restart_pub "" no ""
flood_row pub "no cap, no GOMEMLIMIT" "tx.height>0" rpc "tx.height>0"
restart_pub "" no ""
flood_row pub "no cap, no GOMEMLIMIT" "GetTxsEvent, one of the 16 senders" grpc "message.sender='$ACC0'"
restart_pub "" no ""
flood_row pub "no cap, no GOMEMLIMIT" "one 120-block slab (what wallet.RecentTxs asks since v1.0.28)" rpc slab
restart_pub $CAP yes ""
flood_row pub "cap, the node stops at it (MemoryHigh or swap), no GOMEMLIMIT" "tx.height>0" rpc "tx.height>0"
restart_pub $CAP yes ${CAP_MIB}MiB
flood_row pub "cap, the node stops at it, GOMEMLIMIT = cap (the 12-17 setting)" "tx.height>0" rpc "tx.height>0"
restart_pub $CAP yes $G70
flood_row pub "cap, the node stops at it, GOMEMLIMIT = 69% of cap" "tx.height>0" rpc "tx.height>0"
restart_pub $CAP no ""
flood_row pub "cap, killed at it, Restart=on-failure, no GOMEMLIMIT" "tx.height>0" rpc "tx.height>0" $C yes
restart_pub $CAP no $G70
flood_row pub "cap, killed at it, Restart=on-failure, GOMEMLIMIT = 69% of cap (pub's regime since 12-20)" "tx.height>0" rpc "tx.height>0" $C yes
restart_pub $CAP no $G70
flood_row pub "same" "tx.height>0, 2 workers" rpc "tx.height>0" 2 yes
fi

# Caddy in front, with the rules Tokyo's Caddy has had since 12-21: 403 on
# /tx_search and /block_search of the RPC and on GetTxsEvent of the gRPC.
CADDY=${CADDY:-$(command -v caddy)}
if [ -n "$CADDY" ] && [ -x "$CADDY" ]; then
  CR=$(( $(port_base) + 480 )); CG=$(( $(port_base) + 481 ))
  cat > $S/Caddyfile <<CEOF
{
	admin off
	auto_https off
	servers {
		protocols h1 h2c
	}
}
http://127.0.0.1:$CR {
	@search path /tx_search /block_search
	respond @search 403
	reverse_proxy 127.0.0.1:$(rpcp pub)
}
http://127.0.0.1:$CG {
	@txsearch path /cosmos.tx.v1beta1.Service/GetTxsEvent
	respond @txsearch 403
	reverse_proxy h2c://127.0.0.1:$(grpcp pub)
}
CEOF
  cp "$CADDY" $BIN/caddy 2>/dev/null
  nohup $BIN/caddy run --config $S/Caddyfile --adapter caddyfile > $S/log/caddy.log 2>&1 &
  echo $! > $S/pid/caddy; sleep 2
  [ "$(curl -s -o /dev/null -m 5 -w '%{http_code}' http://127.0.0.1:$CR/health)" = 200 ] || { echo "FAIL: caddy did not start (see $S/log/caddy.log)"; exit 1; }
  restart_pub $CAP no $G70
  VIA_RPC=http://127.0.0.1:$CR flood_row pub "same, behind Caddy with a 403 on /tx_search and /block_search" "tx.height>0" rpc "tx.height>0" $C yes
  restart_pub $CAP no $G70
  VIA_GRPC=127.0.0.1:$CG flood_row pub "same, behind Caddy with a 403 on GetTxsEvent" "GetTxsEvent, every bank send" grpc "message.action='/cosmos.bank.v1beta1.MsgSend'" $C yes
  kill "$(cat $S/pid/caddy)" 2>/dev/null
else
  say "no caddy binary (set CADDY=/path/to/caddy): skipping the rows behind Caddy"
fi
if [ "${ROWS:-all}" = all ]; then
supervise_stop pub; stop pub; cfg pub tx_index indexer '"null"'
restart_pub $CAP no $G70
flood_row pub "same, [tx_index] indexer = \"null\"" "tx.height>0" rpc "tx.height>0" $C yes

# The sentry: the same flood on s1, v1's only peer.
report ""
report "**The same flood ($C workers, tx.height>0, $FLOOD_S s) on the sentry s1, v1's only peer:**"
report ""
report "| Regime on s1 | Blocks made | Mean block time (s) | v1's precommits: commit / nil / absent | s1 peak memory (MiB) | s1 /status unanswered (s) |"
report "|---|---|---|---|---|---|"
sentry_row() { # label cap stall gomemlimit
  stop s1; NODE_CG[s1]=$2; NODE_CGSTALL[s1]=$3; NODE_ENV[s1]=${4:+GOMEMLIMIT=$4}; start s1
  sleep 20; wait_blocks 5 120
  [ $3 = no ] && supervise s1
  local h0 t0 t1; h0=$(tip); t0=$(now)
  $BIN/chaosload flood -mode rpc -target http://127.0.0.1:$(rpcp s1) -query "tx.height>0" -c $C -duration ${FLOOD_S}s -timeout 90s > /dev/null
  t1=$(now); local h1; h1=$(tip)
  local st; st=$(stalls --from $t0 --to $t1 | grep "^  s1 ")
  local j; j=$(python3 $CHAOS_DIR/measure.py blocks $(anyrpc "$TIPNODES") $h0 $((h1-1)) $S/names.json --json)
  report "| $1 | $(echo "$j" | python3 -c 'import json,sys;j=json.load(sys.stdin);d=j["validators"]["v1"];print("%d | %.2f | %d / %d / %d"%(j["blocks"],j["mean_s"],d["commit"],d["nil"],d["absent"]))') | $(echo "$st" | awk '{print $(NF-1)}') | $(echo "$st" | awk '{print $9}') |"
  supervise_stop s1; rm -f $S/restarts.s1
  [ "$(under_oom s1)" = 1 ] && { kill9 s1; sleep 1; }
}
sentry_row "cap, the node stops at it, no GOMEMLIMIT (Tokyo main on 12-17: GOMEMLIMIT equal to its limit, swap full)" $CAP yes ""
sentry_row "cap, killed at it, Restart=on-failure, GOMEMLIMIT = 69% of cap" $CAP no $G70
stop s1; kill9 s1 2>/dev/null; cfg s1 tx_index indexer '"null"'
sentry_row "same, [tx_index] indexer = \"null\" on the sentry" $CAP no $G70
fi
report ""
report "App hashes: $(apphashes $(( $(tip) - 2 )))"
chaos_done
