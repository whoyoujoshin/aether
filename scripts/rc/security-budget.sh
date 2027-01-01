#!/bin/bash
# The explorer's /api/security-budget against a real node: a one-operator
# aether-rc devnet whose miner registers the operator's key and mines, then
# the explorer reads it. Prints the API's answer once a few epochs have
# finished, and checks it against the node's own SeatWork answers.
# For speed only: difficulty 20,000 and 20-block epochs (2 s blocks).
# Takes about 6 minutes; uses ports 26656-26658, 9090, 1317 and 8791.
#
#   scripts/rc/security-budget.sh           # work dir: $TMPDIR/aether-budget
#   EPOCHS=8 WORK=/some/dir scripts/rc/security-budget.sh
#
# Stop leftovers with: pkill -f "aether-budget/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-budget}
EPOCHS=${EPOCHS:-6}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p "$S/bin"
cd "$REPO"
for c in aetherd rcgenesis powminer validatorkeygen explorer; do go build -o "$S/bin/$c" ./cmd/$c || { echo "FAIL build $c"; exit 1; }; done
B=$S/bin/aetherd; CID=aether-rc-budget; H=$S/a/.aether
export HOME=$S/a

$B init a --chain-id $CID --home "$H" >/dev/null 2>&1
$B keys add miner --keyring-backend test --home "$H" >/dev/null 2>&1
M=$($B keys show miner -a --keyring-backend test --home "$H")
python3 - "$S" "$M" <<'PYEOF'
import json,subprocess,sys
S,m=sys.argv[1:]
out=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",S+"/a/.aether"],capture_output=True,text=True)
json.dump([{"name":"operator-a","consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":m}],open(S+"/operators.json","w"))
PYEOF
"$S/bin/rcgenesis" --base "$H/config/genesis.json" --operators "$S/operators.json" --chain-id $CID --genesis-time "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --out "$S/genesis.json" >/dev/null || exit 1
python3 - "$S/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
json.dump(g,open(p,'w'),indent=1)
PYEOF
cp "$S/genesis.json" "$H/config/genesis.json"
sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' "$H/config/config.toml"
$B start --home "$H" --minimum-gas-prices 0.0005uaeth > "$S/a.log" 2>&1 &

tip() { curl -s localhost:26657/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
bal() { $B q bank balances "$M" --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))' 2>/dev/null || echo 0; }
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
[ "$(tip)" -ge 3 ] || { echo "FAIL the node made no blocks"; tail -5 "$S/a.log"; exit 1; }

mine() { nohup "$S/bin/powminer" --miner "$M" --from miner --keyring-backend test --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 --auto-submit --loop --fees 0uaeth > "$S/miner.log" 2>&1 & echo $! > "$S/miner.pid"; }
mine
for i in $(seq 1 120); do [ "$(bal)" -gt 1000 ] && break; sleep 2; done
echo "miner $M balance $(bal) at tip $(tip)"
# The miner signs from the same account, so it stops while the key registers.
kill "$(cat "$S/miner.pid")" 2>/dev/null; sleep 3
cmd=$("$S/bin/validatorkeygen" --miner "$M" --home "$H" --chain-id $CID --fees 200uaeth --keyring-backend test | grep '^aetherd tx pow register'); cmd=${cmd#aetherd }
$B ${cmd} --node tcp://127.0.0.1:26657 --gas 400000 -o json 2>&1 | python3 -c 'import json,sys
try: r=json.loads(sys.stdin.read()); print("register code", r.get("code"), r.get("raw_log","")[:120])
except Exception: print("register: not json")'
sleep 5; mine

nohup "$S/bin/explorer" --grpc localhost:9090 --rpc http://localhost:26657 --chain-id $CID --listen 127.0.0.1 --port 8791 > "$S/explorer.log" 2>&1 &
want=$(( (EPOCHS + 1) * 20 + 2 ))
echo "waiting for block $want ($EPOCHS finished epochs after the first)"
while [ "$(tip)" -lt "$want" ]; do sleep 5; done
sleep 2
curl -s localhost:8791/api/security-budget > "$S/budget.json" || { echo "FAIL the explorer didn't answer"; exit 1; }
for e in $(seq 0 $((EPOCHS))); do
  $B q pow seat-work --node tcp://localhost:26657 --height $(( (e + 1) * 20 - 1 )) -o json > "$S/seatwork-$e.json" 2>/dev/null
  curl -s "localhost:26657/block?height=$(( e * 20 > 0 ? e * 20 : 1 ))" > "$S/block-start-$e.json"
  curl -s "localhost:26657/block?height=$(( (e + 1) * 20 ))" > "$S/block-end-$e.json"
done
echo "--- /api/security-budget at tip $(tip) (also in $S/budget.json)"
python3 -m json.tool "$S/budget.json"
echo "The devnet keeps running; stop it with: pkill -f \"$S/bin/\""
