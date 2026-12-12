#!/bin/bash
# Halt recovery rehearsed (docs/HALT-RECOVERY.md): an aether-rc-halt devnet
# of three validators at a third of the power each, plus a full node. One
# validator stops, so the chain halts (two-thirds is not more than
# two-thirds). The other nodes stop, run `aetherd rescue-drop-validators`,
# and restart on a binary carrying the matching x/pow rescue; blocks
# resume without the dropped validator. Then the dropped node does the
# same and follows as a full node.
#
#   bash scripts/rc/halt-rescue.sh        # WORK=<dir> to choose where
# Ports 27156-27458 and 9391-9394, beside other devnets (below the
# ephemeral range, which busy devnets fill with outgoing connections).
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-halt}
CID=aether-rc-halt
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin
cd "$REPO"
go build -o $S/bin/aetherd ./cmd/aetherd && go build -o $S/bin/rcgenesis ./cmd/rcgenesis || { echo "FAIL build"; exit 1; }
B=$S/bin/aetherd
home() { echo $S/n$1/.aether; }
for i in 1 2 3 4; do
  HOME=$S/n$i $B init n$i --chain-id $CID --home $(home $i) >/dev/null 2>&1
  HOME=$S/n$i $B keys add miner --keyring-backend test --home $(home $i) >/dev/null 2>&1
done
python3 - "$S" <<'PY'
import json,subprocess,sys
S=sys.argv[1]; ops=[]
for i in (1,2,3):
    h=f"{S}/n{i}/.aether"; env={"HOME":f"{S}/n{i}"}
    pk=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",h],capture_output=True,text=True,env=env)
    ma=subprocess.run([S+"/bin/aetherd","keys","show","miner","-a","--keyring-backend","test","--home",h],capture_output=True,text=True,env=env).stdout.strip()
    ops.append({"name":f"n{i}","consensus_pubkey":json.loads(pk.stdout or pk.stderr),"miner":ma})
json.dump(ops,open(S+"/operators.json","w"))
PY
$S/bin/rcgenesis --base $(home 1)/config/genesis.json --operators $S/operators.json --chain-id $CID \
  --genesis-time $(date -u +%Y-%m-%dT%H:%M:%SZ) --out $S/genesis.json >/dev/null || exit 1
ids=()
for i in 1 2 3 4; do
  cp $S/genesis.json $(home $i)/config/genesis.json
  ids+=("$(HOME=$S/n$i $B comet show-node-id --home $(home $i) 2>&1 | tail -1)@127.0.0.1:27${i}56")
done
for i in 1 2 3 4; do
  peers=$(printf '%s\n' "${ids[@]}" | grep -v "27${i}56" | paste -sd,)
  C=$(home $i)/config
  sed -i -e 's/^timeout_commit = .*/timeout_commit = "1s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' \
    -e "s#laddr = \"tcp://127.0.0.1:26657\"#laddr = \"tcp://127.0.0.1:27${i}57\"#" -e "s#laddr = \"tcp://0.0.0.0:26656\"#laddr = \"tcp://0.0.0.0:27${i}56\"#" \
    -e "s#^proxy_app = .*#proxy_app = \"tcp://127.0.0.1:27${i}58\"#" -e "s#^persistent_peers = .*#persistent_peers = \"$peers\"#" \
    -e 's/^addr_book_strict = .*/addr_book_strict = false/' -e 's/^allow_duplicate_ip = .*/allow_duplicate_ip = true/' $C/config.toml
  sed -i -e "s#address = \"localhost:9090\"#address = \"localhost:939${i}\"#" -e "s#address = \"0.0.0.0:9090\"#address = \"0.0.0.0:939${i}\"#" \
    -e 's#^enable = true#enable = false#' $C/app.toml
done
start() { HOME=$S/n$1 $2 start --home $(home $1) --minimum-gas-prices 0.0001uaeth >> $S/n$1.log 2>&1 & }
stop() { pkill -f -- "--home $(home $1)"; sleep 2; }
tip() { curl -s localhost:27${1}57/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
vals() { curl -s "localhost:27${1}57/validators" | python3 -c 'import json,sys;r=json.load(sys.stdin)["result"];print(r["total"], [(v["address"][:8],v["voting_power"]) for v in r["validators"]])'; }
cons() { python3 -c "import json;print(json.load(open('$(home $1)/config/priv_validator_key.json'))['address'])"; }
for i in 1 2 3 4; do start $i $B; done
for t in $(seq 1 90); do [ "$(tip 1)" -ge 12 ] && break; sleep 1; done
echo "== running: tip $(tip 1); validators $(vals 1)"

C3=$(cons 3)
echo "== stop validator 3 ($C3)"
stop 3
sleep 15; H1=$(tip 1); sleep 15; H2=$(tip 1)
echo "   tip $H1, then $H2 fifteen seconds later"
[ "$H1" = "$H2" ] || { echo "FAIL: the chain didn't halt"; exit 1; }
H=$H2
echo "== halted at $H; building the rescue binary for $CID:$((H+1)):$C3"
go build -o $S/bin/aetherd-rescue -ldflags "-X github.com/whoyoujoshin/aether/x/pow.rescueSpec=$CID:$((H+1)):$C3" ./cmd/aetherd || exit 1
R=$S/bin/aetherd-rescue
for i in 1 2 4; do stop $i; done
for i in 1 2 4; do echo "-- node $i: last block $(HOME=$S/n$i $R rescue-drop-validators $C3 --expect-height $H --home $(home $i) 2>&1 | head -1)"; done
echo "-- node 1, dry run:"; HOME=$S/n1 $R rescue-drop-validators $C3 --expect-height $H --home $(home 1) 2>&1 | sed 's/^/   /'
echo "-- a wrong height is refused:"; HOME=$S/n1 $R rescue-drop-validators $C3 --expect-height $((H-1)) --home $(home 1) 2>&1 | tail -1 | sed 's/^/   /'
for i in 1 2 4; do HOME=$S/n$i $R rescue-drop-validators $C3 --expect-height $H --home $(home $i) --yes $([ $i != 4 ] && echo --reset-sign-state) > $S/rescue-n$i.out 2>&1 || { cat $S/rescue-n$i.out; exit 1; }; done
echo "== nodes 1, 2 and the full node restart on the rescue binary"
for i in 1 2 4; do start $i $R; done
for t in $(seq 1 120); do [ "$(tip 1)" -ge $((H+10)) ] && break; sleep 1; done
echo "   tip $(tip 1) (halted at $H) after ${t}s; full node at $(tip 4)"
echo "   validators: $(vals 1)"
grep -h "halt rescue" $S/n1.log | head -2 | cut -c1-200
# The miner the rescue dropped, as x/pow names it (a genesis validator's
# address made from its consensus key, until a miner registers that key).
D3=$(grep -ho 'halt rescue: dropped.*miner=[^ ]*' $S/n1.log | head -1 | sed 's/\x1b\[[0-9;]*m//g' | grep -o 'aether1[0-9a-z]*' | tail -1)
ACT=$(HOME=$S/n1 $R q pow active-validators --node tcp://localhost:27157 -o json 2>&1)
N=$(echo "$ACT" | python3 -c 'import json,sys
d=json.load(sys.stdin); print(len(next((x for x in d.values() if isinstance(x,list)),[])))' 2>/dev/null || echo "?")
echo "   x/pow active validators: $N (was 3); dropped: $D3"
[ -n "$D3" ] && ! echo "$ACT" | grep -q "$D3" && [ "$N" = 2 ] || { echo "FAIL: x/pow's active set is not the two validators left"; exit 1; }
echo "== node 3 comes back: the same rescue, then it follows"
HOME=$S/n3 $R rescue-drop-validators $C3 --expect-height $H --home $(home 3) --yes > $S/rescue-n3.out 2>&1 || cat $S/rescue-n3.out
start 3 $R
for t in $(seq 1 90); do [ "$(tip 3)" -ge "$(tip 1)" ] && [ "$(tip 3)" -gt $((H+10)) ] && break; sleep 1; done
T=$(( $(tip 1) - 2 ))
echo "   node 3 at $(tip 3), node 1 at $(tip 1)"
for i in 1 2 3 4; do printf "   app hash at %d on node %d: " $T $i; curl -s "localhost:27${i}57/block?height=$T" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["block"]["header"]["app_hash"][:16])'; done
for i in 1 2 3 4; do stop $i; done
echo "== done"
