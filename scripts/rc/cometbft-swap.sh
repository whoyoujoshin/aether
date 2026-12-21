#!/bin/bash
# CometBFT v0.38.26 -> v0.38.27 (GHSA-xhmq-g59g-c4cv) on a four-operator
# aether-rc devnet, as a rolling swap with no height:
#
#   v1: aetherd from main before the bump (OLD_REF, default origin/main)
#   v2: aetherd from this tree (CometBFT v0.38.27)
#
# v0.38.27 works out a block's time from commit votes only, where
# v0.38.26 counted nil votes too, and takes the median strictly past
# half. A v2 node accepts either time; a v1 node only its own. So while
# both run, a v2 proposer's block is refused by v1 nodes whenever a nil
# vote moves the median, and that round fails. Aether sees nil
# precommits often, so this measures it: one node runs with near-zero
# propose and prevote timeouts and so often precommits nil, as
# validators on aether-1 do. Once more than two thirds run v0.38.27, a
# block whose time v0.38.26 works out differently commits, and v0.38.26
# panics ("+2/3 committed an invalid block"): stage 2 shows it on d.
#
#   stage 0: all on v1          stage 1: a, b on v2 (half the nodes)
#   stage 2: a, b, c on v2      stage 3: all on v2
#
# For each stage: blocks made, blocks committed after round 0, nil
# precommits in the commits, the longest gap. Then app hashes, and a
# fresh full node on v2 syncs every block from genesis (the old blocks
# carry the old median). Uses ports 26056-26458; about 20 minutes on 4
# cores. Stop leftovers with pkill -f "aether-cbft/".
#
#   scripts/rc/cometbft-swap.sh
#   OLD_REF=<commit> WORK=/some/dir scripts/rc/cometbft-swap.sh
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-cbft}
OLD_REF=${OLD_REF:-origin/main}
for p in $(pgrep -f "rc/cometbft-swap.sh"); do [ "$p" != $$ ] && [ "$p" != $PPID ] && kill $p 2>/dev/null; done # an earlier run of this script
pkill -f "$S/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin/v1 $S/bin/v2
cd "$REPO"
git worktree remove --force $S/old 2>/dev/null
git worktree add --detach $S/old "$OLD_REF" >/dev/null 2>&1 || { echo "FAIL worktree $OLD_REF"; exit 1; }
grep -q 'cometbft v0.38.26' $S/old/go.mod || { echo "FAIL: $OLD_REF isn't on CometBFT v0.38.26"; exit 1; }
grep -q 'cometbft v0.38.27' go.mod || { echo "FAIL: this tree isn't on CometBFT v0.38.27"; exit 1; }
(cd $S/old && go build -trimpath -o $S/bin/v1/aetherd ./cmd/aetherd) || { echo "FAIL build v1"; exit 1; }
for c in rcgenesis powminer validatorkeygen; do go build -trimpath -o $S/bin/v1/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }; done
go build -trimpath -o $S/bin/v2/aetherd ./cmd/aetherd || exit 1
git worktree remove --force $S/old
echo "v1 aetherd $(sha256sum $S/bin/v1/aetherd | cut -c1-16)… (CometBFT v0.38.26)  v2 aetherd $(sha256sum $S/bin/v2/aetherd | cut -c1-16)… (v0.38.27)"
B=$S/bin/v1/aetherd; CID=aether-rc-cbft; PRICE=0.0001uaeth
OPS="a b c d"
off() { case $1 in a) echo 0;; b) echo 1;; c) echo 2;; d) echo 3;; esac; }
rpcp() { echo 26$(off $1)57; }
grpcp() { echo 9$(off $1)90; }

for op in $OPS; do
  H=$S/$op/.aether
  HOME=$S/$op $B init $op --chain-id $CID --home $H >/dev/null 2>&1
  HOME=$S/$op $B keys add miner --keyring-backend test --home $H >/dev/null 2>&1
  HOME=$S/$op $B keys show miner -a --keyring-backend test --home $H > $S/m$op
  cp $B $S/$op/aetherd # each operator runs its own copy, swapped in place
done
python3 - "$S" <<'PYEOF'
import json,subprocess,sys
S=sys.argv[1]; ops=[]
for op in "abcd":
    out=subprocess.run([S+"/bin/v1/aetherd","comet","show-validator","--home",f"{S}/{op}/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/{op}"})
    ops.append({"name":"operator-"+op,"consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":open(f"{S}/m{op}").read().strip()})
json.dump(ops,open(S+"/operators.json","w"),indent=1)
PYEOF
GT=$(date -u -d '+20 seconds' +%Y-%m-%dT%H:%M:%SZ)
$S/bin/v1/rcgenesis --base $S/a/.aether/config/genesis.json --operators $S/operators.json --chain-id $CID --genesis-time $GT --out $S/genesis.json || exit 1
python3 - "$S/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
json.dump(g,open(p,'w'),indent=1)
PYEOF
for op in $OPS; do cp $S/genesis.json $S/$op/.aether/config/genesis.json; done

# Config as RC-1.md's checklist has it (but 2 s blocks), on per-operator
# ports, every validator peering with the other three.
for op in $OPS; do
  o=$(off $op); C=$S/$op/.aether/config
  sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' -e 's/^addr_book_strict = .*/addr_book_strict = false/' -e 's/^allow_duplicate_ip = .*/allow_duplicate_ip = true/' \
    -e '/^\[mempool\]/,/^\[/ s/^size = .*/size = 20000/' \
    -e "s#laddr = \"tcp://127.0.0.1:26657\"#laddr = \"tcp://127.0.0.1:26${o}57\"#" -e "s#laddr = \"tcp://0.0.0.0:26656\"#laddr = \"tcp://0.0.0.0:26${o}56\"#" -e "s#^proxy_app = .*#proxy_app = \"tcp://127.0.0.1:26${o}58\"#" $C/config.toml
  sed -i -e "s#address = \"localhost:9090\"#address = \"localhost:9${o}90\"#" -e "s#address = \"0.0.0.0:9090\"#address = \"0.0.0.0:9${o}90\"#" -e "s#address = \"tcp://localhost:1317\"#address = \"tcp://localhost:1${o}17\"#" -e "s#address = \"tcp://0.0.0.0:1317\"#address = \"tcp://0.0.0.0:1${o}17\"#" \
    -e "s/^minimum-gas-prices = .*/minimum-gas-prices = \"$PRICE\"/" -e '/^\[mempool\]/,/^\[/ s/^max-txs = .*/max-txs = 20000/' $C/app.toml
done
for op in $OPS; do echo "$(HOME=$S/$op $B comet show-node-id --home $S/$op/.aether 2>&1 | tail -1)@127.0.0.1:26$(off $op)56" > $S/id$op; done
for op in $OPS; do
  peers=$(for p in $OPS; do [ $p != $op ] && cat $S/id$p; done | paste -sd,)
  sed -i "s#^persistent_peers = .*#persistent_peers = \"$peers\"#" $S/$op/.aether/config/config.toml
  python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["address"])' $S/$op/.aether/config/priv_validator_key.json > $S/cons$op
done

# NIL (default c) precommits nil often, as validators on aether-1 do:
# with near-zero propose and prevote timeouts it moves on before it has
# seen the proposal or a polka. It mines like the others, so its nil
# votes carry real weight in the median. With c, stage 2 has a nil voter
# on v0.38.27 and d alone on v0.38.26.
NIL=${NIL:-c}
sed -i -e 's/^timeout_propose = .*/timeout_propose = "1ms"/' -e 's/^timeout_prevote = .*/timeout_prevote = "1ms"/' $S/$NIL/.aether/config/config.toml

start() { # op
  HOME=$S/$1 AETHER_INVARIANTS_EVERY=1 AETHER_INVARIANTS_HALT=yes nohup $S/$1/aetherd start --home $S/$1/.aether >> $S/$1.log 2>&1 &
  echo $! > $S/pid$1
}
stop() { # op
  local p; p=$(cat $S/pid$1); kill $p 2>/dev/null
  for i in $(seq 1 30); do kill -0 $p 2>/dev/null || return 0; sleep 1; done
  kill -9 $p 2>/dev/null
}
alive() { kill -0 $(cat $S/pid$1) 2>/dev/null && echo up || echo exited; }
tipof() { curl -s -m 3 localhost:$(rpcp $1)/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo -; }
tip() { for op in $OPS; do t=$(tipof $op); [ "$t" != - ] && { echo $t; return; }; done; echo 0; }
anyrpc() { for op in $OPS; do [ "$(tipof $op)" != - ] && { rpcp $op; return; }; done; rpcp a; }
vals() { python3 - "$S" "$(anyrpc)" <<'PYEOF' 2>/dev/null
import json,sys,urllib.request
S,port=sys.argv[1:]
name={open(f"{S}/cons{o}").read().strip():o for o in "abcd"}
v=json.load(urllib.request.urlopen(f"http://localhost:{port}/validators?per_page=50"))["result"]
t=sum(int(x["voting_power"]) for x in v["validators"])
print("powers at", v["block_height"]+":", " ".join("%s %.1f%%"%(name.get(x["address"],x["address"][:6]),100*int(x["voting_power"])/t) for x in v["validators"]))
PYEOF
}
# signers H: which operators signed block H (the commit in block H+1).
signers() { python3 - "$S" "$(anyrpc)" "$1" <<'PYEOF' 2>/dev/null
import json,sys,urllib.request
S,port,h=sys.argv[1:]
name={open(f"{S}/cons{o}").read().strip():o for o in "abcd"}
c=json.load(urllib.request.urlopen(f"http://localhost:{port}/commit?height={h}"))["result"]["signed_header"]["commit"]["signatures"]
print("".join(sorted(name.get(s["validator_address"],"?") for s in c if s.get("signature"))))
PYEOF
}
waitsigns() { # op [from]: until op signs a block made after it restarted (the tip when this is called), up to 120 s
  local t0=${2:-$(tip)}
  for i in $(seq 1 60); do t=$(tip); [ "$t" -gt $((t0+1)) ] && signers $((t-1)) | grep -q $1 && { echo $((t-1)); return 0; }; sleep 2; done; return 1
}
powerof() { vals | grep -o "$1 [0-9.]*%" | grep -o '[0-9.]*'; }
# Block intervals from the headers of blocks $1..$2: the longest gap.
gaps() { python3 - "$(anyrpc)" "$1" "$2" <<'PYEOF'
import json,sys,urllib.request
from datetime import datetime
port,a,b=sys.argv[1],int(sys.argv[2]),int(sys.argv[3])
ts=[]
for lo in range(a,b+1,20):
    r=json.load(urllib.request.urlopen(f"http://localhost:{port}/blockchain?minHeight={lo}&maxHeight={min(lo+19,b)}"))["result"]["block_metas"]
    ts+= [(int(m["header"]["height"]),m["header"]["time"]) for m in r]
ts.sort()
f=lambda s: datetime.fromisoformat(s[:26].rstrip("Z")+"+00:00" if "." in s else s.replace("Z","+00:00"))
d=[((f(ts[i+1][1])-f(ts[i][1])).total_seconds(),ts[i+1][0]) for i in range(len(ts)-1)]
m=max(d); print("blocks %d-%d: %d blocks, mean %.1f s, longest gap %.1f s (before block %d)"%(a,b,len(ts),sum(x for x,_ in d)/len(d),m[0],m[1]))
PYEOF
}
bal() { HOME=$S/a $B q bank balances $1 --node tcp://localhost:$(anyrpc) -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))' 2>/dev/null || echo 0; }
mine() { # op
  HOME=$S/$1 nohup $S/bin/v1/powminer --miner $(cat $S/m$1) --from miner --keyring-backend test --chain-id $CID \
    --rpc http://127.0.0.1:$(rpcp $1) --grpc localhost:$(grpcp $1) --auto-submit --loop --fees 0uaeth --duty 0.15 >> $S/miner-$1.log 2>&1 &
}
register() { # op
  local cmd; cmd=$($S/bin/v1/validatorkeygen --miner $(cat $S/m$1) --home $S/$1/.aether --chain-id $CID --fees 200uaeth --keyring-backend test | grep '^aetherd tx pow register')
  cmd=${cmd#aetherd }
  HOME=$S/$1 $B ${cmd} --node tcp://127.0.0.1:$(rpcp $1) --gas 400000 -o json 2>&1 | python3 -c 'import json,sys
try: r=json.loads(sys.stdin.read()); print("register code", r.get("code"), r.get("raw_log","")[:120])
except Exception as e: print("register: not json")'
}
apphash() { # height: each node's app hash for the block after it (agreement check)
  for op in $OPS; do printf "%s %s  " $op "$(curl -s -m 3 "localhost:$(rpcp $op)/block?height=$1" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["block"]["header"]["app_hash"][:12])' 2>/dev/null || echo -)"; done; echo
}


# stats A B: rounds and nil votes in the commits of blocks A..B.
stats() { python3 - "$S" "$(anyrpc)" "$1" "$2" <<'PYEOF'
import json,sys,urllib.request
S,port,a,b=sys.argv[1],sys.argv[2],int(sys.argv[3]),int(sys.argv[4])
late=nil=0; rounds={}
for h in range(a,b+1):
    c=json.load(urllib.request.urlopen(f"http://localhost:{port}/commit?height={h}"))["result"]["signed_header"]["commit"]
    r=int(c["round"]); rounds[r]=rounds.get(r,0)+1
    if r>0: late+=1
    nil+=sum(1 for s in c["signatures"] if int(s["block_id_flag"])==3)
print("blocks %d-%d: %d committed after round 0 (rounds %s), %d nil precommits in the commits"%(a,b,late,dict(sorted(rounds.items())),nil))
PYEOF
}
# refusals: how many times each node has logged refusing a block's time.
refusals() { for op in $OPS; do printf '%s ' $(grep -c 'invalid block time' $S/$op.log); done; }
stage() { # name
  sleep 6
  local a=$(tip) r0; r0=$(refusals)
  sleep 200
  local b=$(( $(tip) - 2 ))
  local who=""; for op in $OPS; do who="$who $op=$(basename "$(dirname "$(readlink -f $S/$op/aetherd.src)")")"; done
  echo "--- stage $1 ($who )"
  stats $a $b; gaps $a $b; vals
  echo "invalid block time refusals logged in this stage (a b c d): $(python3 -c 'import sys;a,b=sys.argv[1].split(),sys.argv[2].split();print(" ".join(str(int(y)-int(x)) for x,y in zip(a,b)))' "$r0" "$(refusals)")"
}
swap() { # op
  t0=$(tip); stop $1; cp $S/bin/v2/aetherd $S/$1/aetherd; ln -sf $S/bin/v2/aetherd $S/$1/aetherd.src; start $1
  if h=$(waitsigns $1 $t0); then echo "  $1 on v2, signed block $h"; else echo "  FAIL: $1 not signing after 120 s"; fi
}

echo "=== genesis at $GT"
for op in $OPS; do ln -sf $S/bin/v1/aetherd $S/$op/aetherd.src; start $op; done
for i in $(seq 1 120); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
echo "=== every operator mines, registers its key from its first reward"
for op in $OPS; do mine $op; done
for op in $OPS; do
  for i in $(seq 1 150); do [ "$(bal $(cat $S/m$op))" -gt 1000 ] && break; sleep 2; done
  register $op
done
for i in $(seq 1 6); do sleep 20; done
echo "tip $(tip): $(vals)"

stage 0
swap a; swap b
stage 1
swap c
stage 2
echo "d (v0.38.26) after stage 2: tip $(tipof d) vs $(tip); process $(alive d); consensus failures in its log: $(grep -c 'CONSENSUS FAILURE' $S/d.log)"
swap d
stage 3
T=$(tip); apphash $((T-2))

echo "=== a fresh full node on v2 syncs from genesis"
F=$S/f/.aether
HOME=$S/f $S/bin/v2/aetherd init f --chain-id $CID --home $F >/dev/null 2>&1
cp $S/genesis.json $F/config/genesis.json
sed -i -e 's/^pprof_laddr = .*/pprof_laddr = ""/' -e 's/^addr_book_strict = .*/addr_book_strict = false/' -e 's/^allow_duplicate_ip = .*/allow_duplicate_ip = true/' \
  -e 's#laddr = "tcp://127.0.0.1:26657"#laddr = "tcp://127.0.0.1:26457"#' -e 's#laddr = "tcp://0.0.0.0:26656"#laddr = "tcp://0.0.0.0:26456"#' -e 's#^proxy_app = .*#proxy_app = "tcp://127.0.0.1:26458"#' \
  -e "s#^persistent_peers = .*#persistent_peers = \"$(cat $S/ida)\"#" $F/config/config.toml
sed -i -e 's#address = "localhost:9090"#address = "localhost:9490"#' -e 's#address = "0.0.0.0:9090"#address = "0.0.0.0:9490"#' -e 's#address = "tcp://localhost:1317"#address = "tcp://localhost:1417"#' -e 's#address = "tcp://0.0.0.0:1317"#address = "tcp://0.0.0.0:1417"#' \
  -e "s/^minimum-gas-prices = .*/minimum-gas-prices = \"$PRICE\"/" $F/config/app.toml
HOME=$S/f nohup $S/bin/v2/aetherd start --home $F >> $S/f.log 2>&1 &
echo $! > $S/pidf
for i in $(seq 1 90); do
  ft=$(curl -s -m 3 localhost:26457/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0)
  [ "$ft" -ge "$T" ] && break; sleep 2
done
echo "fresh node at $ft (validators at $(tip)); $(grep -c -i 'wrong Block.Header.AppHash\|invalid block time' $S/f.log) bad-block lines in its log"
echo "app hash at $((T-2)): validators $(apphash $((T-2)) | awk '{print $2}'), fresh node $(curl -s -m 3 "localhost:26457/block?height=$((T-2))" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["block"]["header"]["app_hash"][:12])' 2>/dev/null || echo -)"
echo "=== invariant breaks logged across all nodes: $(cat $S/?.log | grep -c 'invariant broken'); invalid block time lines: $(cat $S/?.log | grep -c 'invalid block time')"
pkill -f "$S/"
