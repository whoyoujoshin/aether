#!/bin/bash
# A one-validator aether-rc-pay devnet for the Aether Pay end-to-end run
# (desktop/e2e/README.md). Everything listens on localhost, on its own
# ports: RPC 37657, P2P 37656, gRPC 37090.
#
#   AETHERD=/path/to/aetherd BIN=/dir/with/rcgenesis+powminer WORK=/scratch/dir desktop/e2e/devnet.sh
#
# Leaves aetherd running (pid in $WORK/aetherd.pid) with a funded "miner"
# key in $WORK/a/.aether (test keyring) to send from:
#   desktop/e2e/devnet.sh fund <aether1…> <uaeth>
set -u
: "${AETHERD:?}" "${BIN:?}" "${WORK:?}"
CID=aether-rc-pay; PRICE=0.0001uaeth
H=$WORK/a/.aether; KR="--keyring-backend test"; NODE=tcp://127.0.0.1:37657
a() { HOME=$WORK/a "$AETHERD" "$@"; }
tip() { curl -s 127.0.0.1:37657/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
bal() { a q bank balances "$1" --node $NODE -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))'; }
if [ "${1:-}" = fund ]; then
  a tx bank send miner "$2" "${3}uaeth" --chain-id $CID $KR --home "$H" --node $NODE --gas-prices $PRICE --gas 400000 -y -o json | head -c 300; echo
  sleep 5; echo "balance of $2: $(bal "$2") uaeth"; exit 0
fi
mkdir -p "$WORK/a"
a init founder --chain-id $CID --home "$H" >/dev/null 2>&1
a keys add miner $KR --home "$H" >/dev/null 2>&1
MA=$(a keys show miner -a $KR --home "$H")
python3 - "$WORK" "$AETHERD" "$MA" <<'PYEOF'
import json,subprocess,sys
S,aetherd,ma=sys.argv[1:]
out=subprocess.run([aetherd,"comet","show-validator","--home",f"{S}/a/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/a"})
json.dump([{"name":"founder","consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":ma}],open(S+"/operators.json","w"))
PYEOF
"$BIN/rcgenesis" --base "$H/config/genesis.json" --operators "$WORK/operators.json" --chain-id $CID \
  --genesis-time "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --out "$WORK/genesis.json" >/dev/null || exit 1
python3 - "$WORK/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
json.dump(g,open(p,'w'),indent=1)
PYEOF
cp "$WORK/genesis.json" "$H/config/genesis.json"
sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' \
  -e 's#^laddr = "tcp://127.0.0.1:26657"#laddr = "tcp://127.0.0.1:37657"#' \
  -e 's#^laddr = "tcp://0.0.0.0:26656"#laddr = "tcp://127.0.0.1:37656"#' \
  -e 's/^pprof_laddr = .*/pprof_laddr = ""/' -e 's/^prometheus = .*/prometheus = false/' "$H/config/config.toml"
sed -i -e 's#^address = "localhost:9090"#address = "127.0.0.1:37090"#' "$H/config/app.toml"
a start --home "$H" --minimum-gas-prices $PRICE --api.enable=false > "$WORK/node.log" 2>&1 &
echo $! > "$WORK/aetherd.pid"
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
echo "chain $CID up at $(tip)"
HOME=$WORK/a "$BIN/powminer" --miner "$MA" --from miner $KR --chain-id $CID --rpc http://127.0.0.1:37657 --grpc 127.0.0.1:37090 \
  --auto-submit --loop --fees 0uaeth > "$WORK/founder-miner.log" 2>&1 &
MP=$!
for i in $(seq 1 300); do [ "$(bal "$MA")" -ge 15000000 ] && break; sleep 2; done
kill $MP; sleep 2
echo "miner $MA holds $(bal "$MA") uaeth"
