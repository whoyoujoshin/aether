#!/bin/bash
# The history indexer (docs/HISTORY-INDEXER.md) against real nodes: a
# one-validator aether-rc chain whose validator keeps the kv index, and a
# full node beside it with [tx_index] indexer = "psql" writing to a
# throwaway PostgreSQL, with historyd in front of it.
#
#   1. the full node block-syncs and indexes into Postgres; historyd checks
#      every block and serves
#   2. traffic: native finds, bank sends, job escrows; historyd compare finds
#      every query answered the same, byte for byte, by historyd and by the
#      validator's kv index, oldest first and newest first, page by page
#   3. a database outage while blocks keep coming (the attributes table
#      renamed for a few blocks): the sink loses those blocks, historyd stops
#      serving (503, Unavailable), repairs them from the node once the table
#      is back, serves again, and the answers match again
#
#   scripts/rc/history.sh
#
# Needs PostgreSQL 16 server binaries (HISTORY_PG_BIN, else
# /usr/lib/postgresql/*/bin). Uses ports 26656-26658, 26666-26668, 9090,
# 9190, 9095 and 8099. KEEP=1 leaves everything running after a failure.
# Stop leftovers with: pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-history}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
PGB=${HISTORY_PG_BIN:-$(ls -d /usr/lib/postgresql/*/bin 2>/dev/null | sort | tail -1)}
[ -x "$PGB/initdb" ] || { echo "FAIL: no PostgreSQL server binaries"; exit 1; }
AS=(); [ "$(id -u)" = 0 ] && AS=(runuser -u postgres --)
[ -d $S/pg/data ] && "${AS[@]}" $PGB/pg_ctl -D $S/pg/data -m immediate stop >/dev/null 2>&1
rm -rf "${S:?}"; mkdir -p $S/bin $S/pg; chmod 755 $S $S/pg
[ "$(id -u)" = 0 ] && chown postgres $S/pg
cd "$REPO"
for c in aetherd rcgenesis powminer historyd; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
stopall() { pkill -f "$S/bin/"; "${AS[@]}" $PGB/pg_ctl -D $S/pg/data -m immediate stop >/dev/null 2>&1; }
fail() { echo "FAIL: $*"; curl -s localhost:8099/healthz 2>/dev/null; echo; tail -15 $S/historyd.log 2>/dev/null; [ -n "${KEEP:-}" ] || stopall; exit 1; }
B=$S/bin/aetherd; CID=aether-rc-history; PRICE=0.0001uaeth; KR="--keyring-backend test"
A=$S/a/.aether; F=$S/f/.aether
PSQL() { psql -h $S/pg -U postgres -d aether_history -v ON_ERROR_STOP=1 -qAt "$@"; }

echo "== PostgreSQL"
"${AS[@]}" $PGB/initdb -D $S/pg/data -U postgres --auth=trust -E UTF8 >/dev/null || fail initdb
"${AS[@]}" $PGB/pg_ctl -D $S/pg/data -w -l $S/pg/log -o "-k $S/pg -c listen_addresses='' -p 5432" start >/dev/null || fail "postgres start"
psql -h $S/pg -U postgres -qc "CREATE ROLE aether LOGIN" -c "CREATE DATABASE aether_history OWNER aether" || fail createdb
$S/bin/historyd schema | psql -h $S/pg -U aether -d aether_history -v ON_ERROR_STOP=1 -q || fail "schema as the owner"
CONN="host=$S/pg port=5432 user=aether dbname=aether_history sslmode=disable"

echo "== the chain"
HOME=$S/a $B init founder --chain-id $CID --home $A >/dev/null 2>&1
for k in miner buyer seller; do HOME=$S/a $B keys add $k $KR --home $A >/dev/null 2>&1; done
MA=$(HOME=$S/a $B keys show miner -a $KR --home $A)
BU=$(HOME=$S/a $B keys show buyer -a $KR --home $A)
SE=$(HOME=$S/a $B keys show seller -a $KR --home $A)
python3 - "$S" "$MA" <<'PYEOF'
import json,subprocess,sys
S,ma=sys.argv[1:]
out=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",f"{S}/a/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/a"})
json.dump([{"name":"founder","consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":ma}],open(S+"/operators.json","w"))
PYEOF
$S/bin/rcgenesis --base $A/config/genesis.json --operators $S/operators.json --chain-id $CID \
  --genesis-time $(date -u +%Y-%m-%dT%H:%M:%SZ) --out $S/genesis.json >/dev/null || fail rcgenesis
python3 - "$S/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
json.dump(g,open(p,'w'),indent=1)
PYEOF
cp $S/genesis.json $A/config/genesis.json
sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' \
  -e 's/^addr_book_strict = .*/addr_book_strict = false/' -e 's/^allow_duplicate_ip = .*/allow_duplicate_ip = true/' $A/config/config.toml
HOME=$S/a $B start --home $A --minimum-gas-prices $PRICE > $S/validator.log 2>&1 &
tip() { curl -s localhost:${1:-26657}/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
bal() { HOME=$S/a $B q bank balances $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))'; }
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
[ "$(tip)" -ge 3 ] || fail "the validator didn't start"

echo "== the indexer node (psql)"
HOME=$S/f $B init indexer --chain-id $CID --home $F >/dev/null 2>&1
cp $S/genesis.json $F/config/genesis.json
VID=$(HOME=$S/a $B comet show-node-id --home $A 2>&1 | tail -1)
sed -i -e 's/^pprof_laddr = .*/pprof_laddr = ""/' -e 's/^addr_book_strict = .*/addr_book_strict = false/' -e 's/^allow_duplicate_ip = .*/allow_duplicate_ip = true/' \
  -e 's#laddr = "tcp://127.0.0.1:26657"#laddr = "tcp://127.0.0.1:26667"#' -e 's#laddr = "tcp://0.0.0.0:26656"#laddr = "tcp://0.0.0.0:26666"#' \
  -e 's#^proxy_app = .*#proxy_app = "tcp://127.0.0.1:26668"#' -e "s#^persistent_peers = .*#persistent_peers = \"$VID@127.0.0.1:26656\"#" \
  -e 's/^indexer = .*/indexer = "psql"/' -e "s#^psql-conn = .*#psql-conn = \"$CONN\"#" \
  -e 's/^discard_abci_responses = .*/discard_abci_responses = false/' $F/config/config.toml
grep -q '^indexer = "psql"' $F/config/config.toml || fail "psql indexer not set"
sed -i -e 's#address = "localhost:9090"#address = "localhost:9190"#' -e 's#address = "0.0.0.0:9090"#address = "0.0.0.0:9190"#' \
  -e 's#address = "tcp://localhost:1317"#address = "tcp://localhost:1318"#' -e 's#address = "tcp://0.0.0.0:1317"#address = "tcp://0.0.0.0:1318"#' $F/config/app.toml
HOME=$S/f $B start --home $F --minimum-gas-prices $PRICE > $S/indexer.log 2>&1 &

echo "== traffic"
HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
for i in $(seq 1 300); do [ "$(bal $MA)" -ge 30000000 ] && break; sleep 2; done
[ "$(bal $MA)" -ge 30000000 ] || fail "the miner earned too little"
pkill -f "powminer --miner $MA"; sleep 3
tx() { HOME=$S/a $B tx "$@" --chain-id $CID $KR --home $A --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y -o json 2>/dev/null \
  | python3 -c 'import json,sys;r=json.load(sys.stdin);sys.exit(r.get("code",1))' || fail "tx $*"; sleep 3; }
tx bank send miner $BU 10000000uaeth
for i in 1 2 3; do tx bank send miner $SE ${i}000uaeth --note "pay $i"; done
for i in 1 2 3; do tx escrow create $SE 100000uaeth --expires-in 72h --on-expiry refund --terms "job:abc$i" --from buyer; done
tx escrow create $SE 1000uaeth --expires-in 72h --on-expiry refund --terms "invoice 7" --from buyer
HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
sleep 20
T=$(tip); echo "   tip $T"

echo "== 1: historyd"
nohup $S/bin/historyd serve --db "$CONN" --chain-id $CID --rpc http://127.0.0.1:26667 --grpc-listen 127.0.0.1:9095 \
  --health 127.0.0.1:8099 --interval 1s > $S/historyd.log 2>&1 &
ok() { curl -s localhost:8099/healthz | python3 -c 'import json,sys;h=json.load(sys.stdin);print("yes" if h["ok"] else "no "+h.get("reason",""))' 2>/dev/null; }
for i in $(seq 1 120); do [ "$(ok)" = yes ] && break; sleep 1; done
[ "$(ok)" = yes ] || fail "historyd never served: $(ok)"
curl -s localhost:8099/healthz; echo
$S/bin/historyd check --db "$CONN" --chain-id $CID --rpc http://127.0.0.1:26667 >/dev/null || fail "historyd check"
echo "   serving; historyd check ok"

compare() {
  local hi=$(( $(tip 26667) - 3 ))
  $S/bin/historyd compare --history 127.0.0.1:9095 --node localhost:9090 --page-size 7 \
    --query "transfer.recipient='$MA' AND tx.height>=1 AND tx.height<=$hi" \
    --query "message.sender='$MA' AND tx.height>=1 AND tx.height<=$hi" \
    --query "tx.fee_payer='$MA' AND tx.height>=1 AND tx.height<=$hi" \
    --query "transfer.recipient='$SE' AND tx.height>=1 AND tx.height<=$hi" \
    --query "message.sender='$BU' AND tx.height>=1 AND tx.height<=$hi" \
    --query "escrow_created.terms CONTAINS 'job:' AND tx.height>=1 AND tx.height<=$hi" \
    --query "tx.height>=1 AND tx.height<=$hi" \
    --query "tx.height>=$((hi-10)) AND tx.height<=$hi" || fail "historyd and the kv index differ"
}
echo "== 2: the same answers as the kv index"
compare

echo "== 3: a database outage while blocks keep coming"
before=$(tip 26667)
PSQL -c "ALTER TABLE attributes RENAME TO attributes_off"
for i in $(seq 1 40); do [ $(( $(tip 26667) - before )) -ge 4 ] && break; sleep 1; done
grep -q "failed to index" $S/indexer.log || fail "the sink didn't fail while the table was gone"
for i in $(seq 1 20); do [ "$(ok)" != yes ] && break; sleep 1; done
st=$(ok); [ "$st" != yes ] || fail "historyd kept serving with blocks missing"
echo "   while out: $st"
code=$(curl -s -o /dev/null -w '%{http_code}' localhost:8099/healthz); [ "$code" = 503 ] || fail "/healthz answered $code"
PSQL -c "ALTER TABLE attributes_off RENAME TO attributes"
after=$(tip 26667)
for i in $(seq 1 60); do [ "$(ok)" = yes ] && break; sleep 1; done
[ "$(ok)" = yes ] || fail "historyd didn't recover: $(ok)"
lost=$(grep -c "failed to index" $S/indexer.log)
echo "   the sink logged $lost failed writes (heights $before..$after); historyd repaired them and serves again"
grep -q "stopped serving searches" $S/historyd.log || fail "no stop notice"
grep -q "serving searches again" $S/historyd.log || fail "no resume notice"
[ "$(PSQL -c 'SELECT count(*) FROM history_gaps')" = 0 ] || fail "gaps left"
compare
for i in $(seq 1 20); do [ "$(tip)" -gt "$after" ] && break; sleep 1; done
[ "$(tip)" -gt "$after" ] || fail "the chain stopped"

echo "== app hashes"
for h in 5 $before $after; do
  a=$(curl -s "localhost:26657/block?height=$h" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["block"]["header"]["app_hash"])')
  f=$(curl -s "localhost:26667/block?height=$h" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["block"]["header"]["app_hash"])')
  [ "$a" = "$f" ] || fail "app hash at $h: $a vs $f"
done
echo "   validator and indexer node agree"
echo "== db: $(PSQL -c "SELECT pg_size_pretty(pg_database_size('aether_history'))"), $(PSQL -c 'SELECT count(*) FROM tx_results') transactions"
stopall
echo PASS
