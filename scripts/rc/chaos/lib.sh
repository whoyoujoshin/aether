#!/bin/bash
# The resilience harness's devnet library. A scenario (scenarios/*.sh)
# sources this, declares a network and builds it:
#
#   chaos_init my-scenario
#   NODES="lon s1 s2 v2 v3"                  # every node
#   VALIDATORS="lon:45 v2:28 v3:27"          # genesis validators and their share of the power
#   LINKS="lon>s1 v2>s1 v3>s1 v2>v3"         # a>b: a dials b (a's persistent_peers names b)
#   net_build                                # homes, genesis, config, the proxy
#   start_all; wait_height 5
#
# Every node is the real aetherd (scripts/rc/build-aetherd.sh) on an
# aether-rc-* chain, so every aether-1 rule is on from block 1. Every p2p
# link runs through chaosproxy, so a scenario can delay, hold or cut it
# (px "node=s1&hold=1"). pex is off: a node has exactly the links declared,
# which is how a private validator behind sentries is made.
#
# Knobs (set before net_build): TC (timeout_commit, "1s"), EPOCH (pow
# epoch length, 20), DIFF (native difficulty, 20000), FUND (file of
# addresses to fund in genesis), CHAIN (chain ID, aether-rc-chaos).
# Ports, all on 127.0.0.1, in one block of 1,000 from 20000 + PORT_OFF:
# node i (in NODES order) has p2p +6+10i, RPC +7+10i, ABCI +8+10i, gRPC
# +300+i, REST +400+i; link k listens on +500+k; the proxy's control is
# +999. PORT_OFF (a multiple of 1000) moves the block, so devnets can run
# side by side.
#
# Nothing here reaches outside 127.0.0.1.
set -u
CHAOS_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO=$(cd "$CHAOS_DIR/../../.." && pwd)
CHAOS_WORK=${CHAOS_WORK:-${TMPDIR:-/tmp}/aether-chaos}
BIN=$CHAOS_WORK/bin
PORT_OFF=${PORT_OFF:-0}   # a multiple of 1000 (up to 11000), so devnets can run side by side
port_base() { echo $((20000 + PORT_OFF)); }
PX=127.0.0.1:$(( $(port_base) + 999 ))
TC=${TC:-1s}; EPOCH=${EPOCH:-20}; DIFF=${DIFF:-20000}; CHAIN=${CHAIN:-aether-rc-chaos}; FUND=${FUND:-}
PRICE=0.0001uaeth
declare -A NODE_BIN NODE_ENV NODE_CG NODE_CGSTALL NODE_IDX

say() { echo "[$(date -u +%H:%M:%S)] $*"; }

# chaos_build: the binaries, once per work dir. aetherd is the
# reproducible build; the rest are ordinary builds of this checkout.
chaos_build() {
  mkdir -p "$BIN"
  local commit; commit=$(cd "$REPO" && git rev-parse --short=12 HEAD)
  if [ ! -x "$BIN/aetherd" ] || [ "$(cat "$BIN/.commit" 2>/dev/null)" != "$commit" ]; then
    say "building binaries at $commit"
    local gov; gov=$(awk '$1 == "go" { print $2; exit }' "$REPO/go.mod")
    if (cd "$REPO" && bash scripts/rc/build-aetherd.sh) > "$BIN/build-aetherd.log" 2>&1; then
      cp "$REPO/dist/rc/aetherd-linux-amd64" "$BIN/aetherd"
    else
      # A dirty tree: the same flags, but not a build to compare sums with.
      say "build-aetherd.sh refused (uncommitted changes?); building aetherd with the same flags"
      (cd "$REPO" && GOTOOLCHAIN=go$gov CGO_ENABLED=0 GOFLAGS=-mod=readonly go build -trimpath -buildvcs=false -ldflags="-buildid=" -o "$BIN/aetherd" ./cmd/aetherd) || return 1
    fi
    for c in rcgenesis powminer validatorkeygen; do
      (cd "$REPO" && GOTOOLCHAIN=go$gov CGO_ENABLED=0 go build -trimpath -o "$BIN/$c" ./cmd/$c) || { echo "FAIL build $c"; return 1; }
    done
    for c in chaosproxy chaosload; do
      (cd "$REPO" && GOTOOLCHAIN=go$gov CGO_ENABLED=0 go build -trimpath -o "$BIN/$c" ./scripts/rc/chaos/tools/$c) || { echo "FAIL build $c"; return 1; }
    done
    echo "$commit" > "$BIN/.commit"
  fi
  say "aetherd sha256 $(sha256sum "$BIN/aetherd" | cut -c1-16)… (commit $commit)"
}

# chaos_build_extra cmd...: other commands of this repo a scenario needs.
chaos_build_extra() {
  local gov; gov=$(awk '$1 == "go" { print $2; exit }' "$REPO/go.mod")
  for c in "$@"; do
    [ -x "$BIN/$c" ] || (cd "$REPO" && GOTOOLCHAIN=go$gov CGO_ENABLED=0 go build -trimpath -o "$BIN/$c" ./cmd/$c) || { echo "FAIL build $c"; return 1; }
  done
}

chaos_stop_all() { # every process whose binary lives under the work dir, and the samplers
  local p exe sig
  for sig in TERM KILL; do
    for p in /proc/[0-9]*; do
      exe=$(readlink $p/exe 2>/dev/null) || continue
      case $exe in "$CHAOS_WORK"/*) kill -CONT ${p#/proc/} 2>/dev/null; kill -$sig ${p#/proc/} 2>/dev/null;; esac
    done
    for p in "$CHAOS_WORK"/*/pid/sampler "$CHAOS_WORK"/*/pid/boundary_log "$CHAOS_WORK"/*/pid/supervise-*; do [ -f "$p" ] && kill -$sig "$(cat $p)" 2>/dev/null; done
    sleep 1
  done
  local d
  for d in /sys/fs/cgroup/memory/aether-chaos$PORT_OFF/*/; do [ -d "$d" ] && rmdir "$d" 2>/dev/null; done
  return 0
}

chaos_init() { # scenario
  SCN=$1; S=$CHAOS_WORK/$SCN
  chaos_stop_all
  rm -rf "${S:?}"; mkdir -p "$S/pid" "$S/log"
  chaos_build || exit 1
  B=$BIN/aetherd
  REPORT=$S/report.md; : > "$REPORT"
  say "scenario $SCN, work dir $S"
}

report() { echo "$*" | tee -a "$REPORT"; }

idx() { echo "${NODE_IDX[$1]}"; }
p2pp() { echo $(( $(port_base) + 6 + 10 * $(idx $1) )); }
rpcp() { echo $(( $(port_base) + 7 + 10 * $(idx $1) )); }
grpcp() { echo $(( $(port_base) + 300 + $(idx $1) )); }
restp() { echo $(( $(port_base) + 400 + $(idx $1) )); }
home() { echo "$S/$1/.aether"; }
is_validator() { [[ " $VALIDATORS " == *" $1:"* ]]; }

# toml FILE SECTION KEY VALUE: set KEY in [SECTION] ("" for the top of the file).
toml() {
  python3 - "$@" <<'PYEOF'
import re,sys
path,section,key,val=sys.argv[1:5]
lines=open(path).read().split("\n"); cur=""; done=False
for i,l in enumerate(lines):
    m=re.match(r"^\[([^\]]+)\]\s*$",l)
    if m: cur=m.group(1); continue
    if cur==section and re.match(r"^%s\s*="%re.escape(key),l):
        lines[i]="%s = %s"%(key,val); done=True; break
if not done: sys.exit("toml: no %s in [%s] of %s"%(key,section,path))
open(path,"w").write("\n".join(lines))
PYEOF
}
cfg() { toml "$(home $1)/config/config.toml" "$2" "$3" "$4"; }   # node section key value
appcfg() { toml "$(home $1)/config/app.toml" "$2" "$3" "$4"; }

net_build() {
  local i=0 n
  for n in $NODES; do NODE_IDX[$n]=$i; i=$((i+1)); done
  for n in $NODES; do
    HOME=$S/$n $B init $n --chain-id $CHAIN --home "$(home $n)" >/dev/null 2>&1
    HOME=$S/$n $B keys add miner --keyring-backend test --home "$(home $n)" >/dev/null 2>&1
    HOME=$S/$n $B keys show miner -a --keyring-backend test --home "$(home $n)" > $S/miner.$n
    echo "$(HOME=$S/$n $B comet show-node-id --home "$(home $n)" 2>&1 | tail -1)" > $S/id.$n
  done
  # Genesis: cmd/rcgenesis as on genesis day, then the devnet's own
  # changes: powers as declared, a short epoch, low difficulty, funded
  # load accounts.
  python3 - "$S" "$B" "$VALIDATORS" <<'PYEOF'
import json,subprocess,sys
S,B,vals=sys.argv[1:]
ops=[];names={}
for v in vals.split():
    n=v.split(":")[0]
    out=subprocess.run([B,"comet","show-validator","--home",f"{S}/{n}/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/{n}"})
    ops.append({"name":n,"consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":open(f"{S}/miner.{n}").read().strip()})
    names[json.load(open(f"{S}/{n}/.aether/config/priv_validator_key.json"))["address"]]=n
json.dump(ops,open(S+"/operators.json","w"),indent=1)
json.dump(names,open(S+"/names.json","w"),indent=1)
PYEOF
  local first=${VALIDATORS%%:*}
  GT=$(date -u -d '+12 seconds' +%Y-%m-%dT%H:%M:%SZ)
  $BIN/rcgenesis --base "$(home $first)/config/genesis.json" --operators $S/operators.json --chain-id $CHAIN --genesis-time $GT --out $S/genesis.json >/dev/null || { echo "FAIL rcgenesis"; exit 1; }
  python3 - "$S/genesis.json" "$VALIDATORS" "$EPOCH" "$DIFF" "$FUND" <<'PYEOF'
import json,sys
p,vals,epoch,diff,fund=sys.argv[1:]
g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=int(diff),min_difficulty=1000,difficulty=int(diff),epoch_length=int(epoch),target_block_time=2)
share={v.split(":")[0]:int(v.split(":")[1]) for v in vals.split()}
for v in g['consensus']['validators']:
    v['power']=str(share[v['name']]*10000)
if fund:
    bal=g['app_state']['bank'].setdefault('balances',[])
    for a in open(fund).read().split():
        bal.append({"address":a,"coins":[{"denom":"uaeth","amount":"1000000000000"}]})
        g['app_state'].setdefault('auth',{}).setdefault('accounts',[]).append({"@type":"/cosmos.auth.v1beta1.BaseAccount","address":a,"pub_key":None,"account_number":"0","sequence":"0"})
    bal.sort(key=lambda b:b["address"])
    g['app_state']['bank']['supply']=[]
json.dump(g,open(p,'w'),indent=1)
PYEOF
  local links=() k=0 l a b
  for n in $NODES; do
    cp $S/genesis.json "$(home $n)/config/genesis.json"
    local C; C="$(home $n)/config"
    sed -i -e "s#laddr = \"tcp://127.0.0.1:26657\"#laddr = \"tcp://127.0.0.1:$(rpcp $n)\"#" -e "s#laddr = \"tcp://0.0.0.0:26656\"#laddr = \"tcp://127.0.0.1:$(p2pp $n)\"#" \
      -e "s#^proxy_app = .*#proxy_app = \"tcp://127.0.0.1:$(( $(rpcp $n) + 1 ))\"#" -e 's/^pprof_laddr = .*/pprof_laddr = ""/' $C/config.toml
    cfg $n consensus timeout_commit "\"$TC\""
    cfg $n p2p pex false; cfg $n p2p addr_book_strict false; cfg $n p2p allow_duplicate_ip true
    cfg $n mempool size 20000
    sed -i -e "s#address = \"localhost:9090\"#address = \"127.0.0.1:$(grpcp $n)\"#" -e "s#address = \"0.0.0.0:9090\"#address = \"127.0.0.1:$(grpcp $n)\"#" \
      -e "s#address = \"tcp://localhost:1317\"#address = \"tcp://127.0.0.1:$(restp $n)\"#" -e "s#address = \"tcp://0.0.0.0:1317\"#address = \"tcp://127.0.0.1:$(restp $n)\"#" \
      -e "s/^minimum-gas-prices = .*/minimum-gas-prices = \"$PRICE\"/" $C/app.toml
  done
  for n in $NODES; do
    local peers=""
    for l in $LINKS; do
      a=${l%%>*}; b=${l##*>}
      [ "$a" = "$n" ] || continue
      k=0; local m; for m in $LINKS; do [ "$m" = "$l" ] && break; k=$((k+1)); done
      peers="$peers,$(cat $S/id.$b)@127.0.0.1:$(( $(port_base) + 500 + k ))"
    done
    cfg $n p2p persistent_peers "\"${peers#,}\""
  done
  k=0
  for l in $LINKS; do
    b=${l##*>}
    links+=(-link "$l=127.0.0.1:$(( $(port_base) + 500 + k ))>127.0.0.1:$(p2pp $b)"); k=$((k+1))
  done
  nohup $BIN/chaosproxy -control $PX "${links[@]}" > $S/log/proxy.log 2>&1 &
  echo $! > $S/pid/proxy
  sleep 0.5
  say "network built: nodes [$NODES], validators [$VALIDATORS], links [$LINKS], genesis at $GT"
}

# px QUERY: a fault on the proxy, e.g. px "node=s1&hold=1", px "link=lon>s1&delay=300", px "all=1&down=0"
px() { curl -s -m 5 "http://$PX/set?$1" >/dev/null; }
px_reset() { curl -s -m 5 "http://$PX/reset" >/dev/null; }

# start NODE: in its memory cgroup if NODE_CG[node] (bytes) is set (cgroup
# v1 memory.limit_in_bytes, the hard cap systemd's MemoryMax sets), with
# NODE_ENV[node] in its environment and NODE_BIN[node] as its binary.
# At the cap the kernel kills the process, as with MemoryMax and no swap;
# with NODE_CGSTALL[node]=yes it stops the process there instead until
# memory is freed (memory.oom_control), which is how a node behaves that
# is squeezed by MemoryHigh or is swapping: alive, sockets open, not
# running.
start() {
  local n=$1 bin=${NODE_BIN[$1]:-$B} cg=${NODE_CG[$1]:-} pre=""
  if [ -n "$cg" ]; then
    local d=/sys/fs/cgroup/memory/aether-chaos$PORT_OFF/$n
    mkdir -p $d && echo $cg > $d/memory.limit_in_bytes
    [ -f $d/memory.memsw.limit_in_bytes ] && echo $cg > $d/memory.memsw.limit_in_bytes 2>/dev/null
    echo $([ "${NODE_CGSTALL[$n]:-}" = yes ] && echo 1 || echo 0) > $d/memory.oom_control
    pre="echo \$\$ > $d/cgroup.procs;"
  fi
  HOME=$S/$n nohup env ${NODE_ENV[$n]:-} bash -c "$pre exec $bin start --home $(home $n)" >> $S/log/$n.log 2>&1 &
  echo $! > $S/pid/$n
}
start_all() { local n; for n in $NODES; do start $n; done; }
pidof_node() { cat $S/pid/$1 2>/dev/null; }
alive() { kill -0 "$(pidof_node $1)" 2>/dev/null; }
stop() { # graceful, then kill
  local p; p=$(pidof_node $1); kill $p 2>/dev/null
  local i; for i in $(seq 1 30); do kill -0 $p 2>/dev/null || return 0; sleep 0.5; done
  kill -9 $p 2>/dev/null
}
kill9() { kill -9 "$(pidof_node $1)" 2>/dev/null; }
freeze() { kill -STOP "$(pidof_node $1)"; }   # the process stops running but keeps its sockets, like a host that stalls
thaw() { kill -CONT "$(pidof_node $1)"; }
rss() { awk '/VmRSS/ {print int($2/1024)}' /proc/$(pidof_node $1)/status 2>/dev/null || echo -1; }

tipof() { curl -s -m 1 127.0.0.1:$(rpcp $1)/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo -1; }
tip() { local n t best=-1; for n in ${TIPNODES:-$NODES}; do t=$(tipof $n); [ "$t" -gt "$best" ] && best=$t; done; echo $best; }
anyrpc() { local n; for n in ${1:-$NODES}; do [ "$(tipof $n)" != -1 ] && { rpcp $n; return; }; done; rpcp ${NODES%% *}; }
wait_height() { # height [seconds]
  local i; for i in $(seq 1 ${2:-180}); do [ "$(tip)" -ge "$1" ] && return 0; sleep 1; done; return 1
}
wait_node_height() { # node height [seconds]
  local i; for i in $(seq 1 ${3:-180}); do [ "$(tipof $1)" -ge "$2" ] && return 0; sleep 1; done; return 1
}
wait_blocks() { wait_height $(( $(tip) + $1 )) ${2:-300}; }
vals() { python3 $CHAOS_DIR/measure.py vals $(anyrpc "${1:-}") $S/names.json 2>/dev/null; }
powerof() { vals | grep -o " $1 [0-9.]*%" | grep -o '[0-9.]*' | tail -1; }
blocks() { python3 $CHAOS_DIR/measure.py blocks $(anyrpc) "$1" "$2" $S/names.json "${@:3}"; }   # from to [--md label|--json]
# signed NODE HEIGHT: commit, nil or absent in HEIGHT's commit
signed() {
  python3 - "$(anyrpc)" "$2" "$1" $S/names.json <<'PYEOF' 2>/dev/null
import json,sys,urllib.request
port,h,name,nf=sys.argv[1:]
names=json.load(open(nf))
c=json.load(urllib.request.urlopen(f"http://127.0.0.1:{port}/commit?height={h}"))["result"]["signed_header"]["commit"]["signatures"]
f={names.get(s["validator_address"]):s["block_id_flag"] for s in c if s["block_id_flag"]!=1}
print({2:"commit",3:"nil"}.get(f.get(name),"absent"))
PYEOF
}
wait_signs() { # node [seconds]: until node's precommit is in a commit made from now on
  local t0; t0=$(tip); local i t
  for i in $(seq 1 ${2:-120}); do
    t=$(tip); [ "$t" -gt $((t0+1)) ] && [ "$(signed $1 $((t-1)))" = commit ] && { echo $((t-1)); return 0; }
    sleep 1
  done; return 1
}
apphashes() { # height: every node's app hash in the header after it
  local n; for n in $NODES; do printf "%s %s  " $n "$(curl -s -m 3 "127.0.0.1:$(rpcp $n)/block?height=$1" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["block"]["header"]["app_hash"][:12])' 2>/dev/null || echo -)"; done; echo
}
bal() { HOME=$S/${NODES%% *} $B q bank balances $1 --node tcp://127.0.0.1:$(anyrpc) -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))' 2>/dev/null || echo 0; }

# sampler [interval]: one CSV row per interval with every node's height,
# RPC answer time and memory, until sampler_stop.
sampler() {
  local args=() n; for n in $NODES; do args+=("$n:$(rpcp $n):$S/pid/$n"); done
  nohup python3 $CHAOS_DIR/measure.py sample $S/samples.csv ${1:-1} "${args[@]}" > /dev/null 2>&1 &
  echo $! > $S/pid/sampler
}
sampler_stop() { kill "$(cat $S/pid/sampler 2>/dev/null)" 2>/dev/null; }
stalls() { python3 $CHAOS_DIR/measure.py stalls $S/samples.csv "$@"; }
now() { date +%s.%N | cut -c1-13; }

# mine NODE DUTY [VIA]: NODE's operator mines to its miner account, through
# its own node or, with VIA, through another node (a miner that keeps
# working while its validator is down).
mine() {
  local via=${3:-$1}
  HOME=$S/$1 nohup $BIN/powminer --miner $(cat $S/miner.$1) --from miner --keyring-backend test --chain-id $CHAIN \
    --rpc http://127.0.0.1:$(rpcp $via) --grpc 127.0.0.1:$(grpcp $via) --auto-submit --loop --fees 0uaeth --duty $2 >> $S/log/miner-$1.log 2>&1 &
  echo $! > $S/pid/miner-$1
}
mine_stop() { kill "$(cat $S/pid/miner-$1 2>/dev/null)" 2>/dev/null; }
# register NODE: its miner registers the node's consensus key (takes the genesis seat over).
register() {
  local cmd; cmd=$($BIN/validatorkeygen --miner $(cat $S/miner.$1) --home "$(home $1)" --chain-id $CHAIN --fees 200uaeth --keyring-backend test | grep '^aetherd tx pow register')
  cmd=${cmd#aetherd }
  HOME=$S/$1 $B ${cmd} --node tcp://127.0.0.1:$(rpcp $1) --gas 400000 -o json 2>&1 | python3 -c 'import json,sys
try: r=json.loads(sys.stdin.read()); print("register code", r.get("code"), r.get("raw_log","")[:120])
except Exception as e: print("register: not json")'
}
mine_and_register() { # "node:duty ..." : every operator mines, then registers from its first reward
  local e n
  for e in $1; do mine ${e%%:*} ${e##*:} ${MINE_VIA:-}; done
  for e in $1; do
    n=${e%%:*}
    local i; for i in $(seq 1 200); do [ "$(bal $(cat $S/miner.$n))" -gt 1000 ] && break; sleep 2; done
    # the miner signs from the same account, so a find can take the
    # sequence the registration was signed with: try again
    local r t; for t in 1 2 3 4 5 6 7 8; do r=$(register $n); [[ "$r" == "register code 0"* ]] && break; sleep 3; done
    say "$n: balance $(bal $(cat $S/miner.$n)), $r"
  done
}
seatwork() { HOME=$S/${NODES%% *} $B q pow seat-work --node tcp://127.0.0.1:$(anyrpc) -o json 2>/dev/null; }

# seat_settle "lon:44 v2:19 ...": on a fresh chain every genesis validator
# is set to equal power at block 1, and power then follows seat work, so
# unequal power is made the way aether-1 makes it: every operator mines and
# registers its key, with duty in proportion to the share wanted
# (TOTAL_DUTY cores in all), and we wait until the seat rule has moved each
# power to within TOL points of its target (10 points an epoch at most).
# The miners go on mining for the rest of the scenario, so the powers keep
# following work as on aether-1; with MINE_VIA=node they all submit
# through that node, which a scenario picks as one it never faults, so a
# fault on a validator doesn't also take its seat work away.
seat_settle() {
  local e n duties="" tol=${TOL:-7} i ok
  for e in $1; do duties="$duties ${e%%:*}:$(python3 -c "print(round(${e##*:}/100*${TOTAL_DUTY:-1.0},3))")"; done
  mine_and_register "$duties"
  for i in $(seq 1 ${SETTLE_TRIES:-80}); do
    sleep 10; ok=yes
    for e in $1; do
      python3 -c "import sys; sys.exit(0 if abs(float('$(powerof ${e%%:*})' or -100)-${e##*:})<=$tol else 1)" || ok=no
    done
    [ $ok = yes ] && break
  done
  say "powers ($([ $ok = yes ] && echo settled || echo 'NOT settled, carrying on')): $(vals)"
}

# wait_power NODE LO HI [tries]: until NODE's share is within LO..HI
# percent (checked every 10 s). Powers follow mining and wander a few
# points an epoch; a phase that needs "over a third" waits for it.
wait_power() {
  local i
  for i in $(seq 1 ${4:-90}); do
    python3 -c "import sys; p=float('$(powerof $1)' or -1); sys.exit(0 if $2<=p<=$3 else 1)" && return 0
    sleep 10
  done
  say "WARNING: $1 holds $(powerof $1)%, not within $2..$3"; return 1
}

# seat_freeze: stop every miner. Once the 3-epoch window holds no seat
# work nobody qualifies, and the seat rule then leaves the set as it is
# (computeSeats reports no change), so the powers stay where they are for
# the rest of the scenario, whatever the faults do to the miners.
seat_freeze() {
  local f; for f in $S/pid/miner-*; do [ -f "$f" ] && kill "$(cat $f)" 2>/dev/null; done
  local e0=$(( $(tip) / EPOCH ))
  while [ $(( $(tip) / EPOCH )) -lt $(( e0 + 4 )) ]; do sleep 2; done
  local a b; a=$(vals | sed 's/^height [0-9]*: //'); wait_blocks $EPOCH 600; b=$(vals | sed 's/^height [0-9]*: //')
  say "powers frozen: $b$([ "$a" = "$b" ] || echo "  (WARNING: still moving, were $a)")"
}

# next_block_after [seconds]: seconds until the tip passes what it is now.
next_block_after() {
  local t0 h0; t0=$(date +%s.%N); h0=$(tip)
  local i; for i in $(seq 1 $(( ${1:-300} * 5 ))); do
    [ "$(tip)" -gt "$h0" ] && { python3 -c "import time;print('%.1f'%(time.time()-$t0))"; return 0; }
    sleep 0.2
  done; echo "none in ${1:-300}"; return 1
}

# supervise NODE: restart NODE 5 s after it dies, as a unit with
# Restart=on-failure and RestartSec=5 does; restarts are counted in
# $S/restarts.NODE. supervise_stop NODE ends it.
supervise() {
  local n=$1; echo 0 > $S/restarts.$n
  ( while sleep 1; do
      alive $n && continue
      sleep 5; start $n; echo $(( $(cat $S/restarts.$n) + 1 )) > $S/restarts.$n
    done ) &
  echo $! > $S/pid/supervise-$n
}
supervise_stop() { kill "$(cat $S/pid/supervise-$1 2>/dev/null)" 2>/dev/null; rm -f $S/pid/supervise-$1; }
oom_kills() { awk '/^oom_kill / {print $2}' /sys/fs/cgroup/memory/aether-chaos$PORT_OFF/$1/memory.oom_control 2>/dev/null || echo 0; }
under_oom() { awk '/^under_oom/ {print $2}' /sys/fs/cgroup/memory/aether-chaos$PORT_OFF/$1/memory.oom_control 2>/dev/null || echo 0; }

# boundary_log: until killed, one line in $S/boundaries.txt per epoch
# boundary passed: the height and every validator's share of the power.
boundary_log() {
  ( last=-1
    while sleep 2; do
      t=$(tip); [ "$t" -gt 0 ] || continue
      e=$(( t / EPOCH ))
      [ $e -ne $last ] && { last=$e; echo "$(date -u +%H:%M:%S) $(vals)" >> $S/boundaries.txt; }
    done ) &
  echo $! > $S/pid/boundary_log
}
boundary_log_stop() { kill "$(cat $S/pid/boundary_log 2>/dev/null)" 2>/dev/null; }

chaos_done() {
  sampler_stop; boundary_log_stop
  if [ "${CHAOS_KEEP:-}" = yes ]; then
    say "left running (CHAOS_KEEP=yes); stop with: scripts/rc/chaos/run.sh stop"
  else
    chaos_stop_all
    local n; for n in $NODES; do rm -rf "$S/$n"; done   # the chain data; logs, samples and the report stay
  fi
  say "report: $REPORT"
}
