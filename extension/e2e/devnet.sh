#!/bin/bash
# A small devnet for the extension's end-to-end tests, on its own ports so
# it can run beside other devnets: a one-validator aether-rc chain, a
# funded miner account, the "hello" paid service behind a paywall, and a
# second denom (a stand-in USDC voucher) in the miner's genesis balance.
# Everything listens on 127.0.0.1 only.
#
#   WORK=/tmp/aether-ext-e2e bash extension/e2e/devnet.sh        # start; prints env.sh when ready
#   WORK=/tmp/aether-ext-e2e bash extension/e2e/devnet.sh stop   # stop what it started (by pid)
#
#   AETHERD=<path>   use this aetherd instead of building one
#   BIN=<dir>        prebuilt rcgenesis, powminer, agentservices, paywall (and agentmcp); built if missing
#   PORT_BASE=36000  RPC is PORT_BASE+657, p2p +656, ABCI +658, gRPC +990,
#                    the service +500, its paywall +411
#
# $WORK/env.sh then holds what the tests read (AETHER_E2E_*).
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:?set WORK to a scratch directory}
PB=${PORT_BASE:-36000}
RPCP=$((PB + 657)); P2PP=$((PB + 656)); ABCIP=$((PB + 658)); GRPCP=$((PB + 990)); SVCP=$((PB + 500)); PAYP=$((PB + 411))
CID=${CHAIN_ID:-aether-rc-ext}; PRICE=0.0001uaeth

if [ "${1:-}" = stop ]; then
  [ -f "$S/pids" ] && for p in $(cat "$S/pids"); do kill "$p" 2>/dev/null; done
  rm -f "$S/pids"
  exit 0
fi

rm -rf "${S:?}"; mkdir -p "$S/bin"
BIN=${BIN:-$S/bin}
cd "$REPO"
if [ -n "${AETHERD:-}" ]; then cp "$AETHERD" "$S/bin/aetherd"; else go build -o "$S/bin/aetherd" ./cmd/aetherd || exit 1; fi
for c in rcgenesis powminer agentservices paywall; do
  [ -x "$BIN/$c" ] || go build -o "$BIN/$c" ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
B=$S/bin/aetherd; H=$S/a/.aether; KR="--keyring-backend test"
HOME=$S/a $B init founder --chain-id $CID --home $H >/dev/null 2>&1
for k in miner services owner; do HOME=$S/a $B keys add $k $KR --home $H >/dev/null 2>&1; done
addr() { HOME=$S/a $B keys show $1 -a $KR --home $H; }
MA=$(addr miner); PAYEE=$(addr services); OWNER=$(addr owner)
# The stand-in USDC: the voucher of "uusdc" over transfer/channel-9.
USDC_PATH=transfer/channel-9; USDC_BASE=uusdc
USDC_DENOM=ibc/$(printf '%s/%s' $USDC_PATH $USDC_BASE | sha256sum | cut -c1-64 | tr a-f A-F)
python3 - "$S" "$MA" <<'PYEOF'
import json,subprocess,sys
S,ma=sys.argv[1:]
out=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",f"{S}/a/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/a"})
json.dump([{"name":"founder","consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":ma}],open(S+"/operators.json","w"))
PYEOF
$BIN/rcgenesis --base $H/config/genesis.json --operators $S/operators.json --chain-id $CID \
  --genesis-time $(date -u +%Y-%m-%dT%H:%M:%SZ) --out $S/genesis.json >/dev/null || exit 1
python3 - "$S/genesis.json" "$MA" "$USDC_DENOM" <<'PYEOF'
import json,sys
p,ma,denom=sys.argv[1:]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
bank=g['app_state']['bank']
bank.setdefault('balances',[]).append({"address":ma,"coins":[{"denom":denom,"amount":"100000000"}]})
bank['supply']=sorted(bank.get('supply',[])+[{"denom":denom,"amount":"100000000"}],key=lambda c:c['denom'])
json.dump(g,open(p,'w'),indent=1)
PYEOF
cp $S/genesis.json $H/config/genesis.json
sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' \
  -e "s#^laddr = \"tcp://127.0.0.1:26657\"#laddr = \"tcp://127.0.0.1:$RPCP\"#" \
  -e "s#^laddr = \"tcp://0.0.0.0:26656\"#laddr = \"tcp://127.0.0.1:$P2PP\"#" \
  -e "s#^proxy_app = .*#proxy_app = \"tcp://127.0.0.1:$ABCIP\"#" \
  -e 's/^prometheus = .*/prometheus = false/' $H/config/config.toml
sed -i -e "s#^address = \"localhost:9090\"#address = \"127.0.0.1:$GRPCP\"#" $H/config/app.toml
HOME=$S/a $B start --home $H --minimum-gas-prices $PRICE > $S/node.log 2>&1 &
echo $! >> $S/pids
NODE=tcp://127.0.0.1:$RPCP
tip() { curl -s 127.0.0.1:$RPCP/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
bal() { HOME=$S/a $B q bank balances $1 --node $NODE -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))'; }
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
[ "$(tip)" -ge 3 ] || { echo "FAIL: the chain didn't start (see $S/node.log)"; exit 1; }
echo "== chain $CID up at $(tip), RPC 127.0.0.1:$RPCP, gRPC 127.0.0.1:$GRPCP"

# The founder mines until it can fund the tests, then stops.
HOME=$S/a $BIN/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:$RPCP --grpc 127.0.0.1:$GRPCP \
  --auto-submit --loop --fees 0uaeth > $S/founder-miner.log 2>&1 &
MP=$!
for i in $(seq 1 300); do [ "$(bal $MA)" -ge ${MINE_UAETH:-30000000} ] && break; sleep 2; done
kill $MP 2>/dev/null; sleep 3
echo "== miner $MA holds $(bal $MA) uaeth and 100000000 $USDC_DENOM"
HOME=$S/a $B tx bank send miner $PAYEE 1000000uaeth --chain-id $CID $KR --home $H --node $NODE --gas-prices $PRICE --gas 400000 -y -o json >/dev/null 2>&1
sleep 5

$BIN/agentservices --listen 127.0.0.1:$SVCP --grpc 127.0.0.1:$GRPCP > $S/agentservices.log 2>&1 &
echo $! >> $S/pids
$BIN/paywall --listen 127.0.0.1:$PAYP --upstream http://127.0.0.1:$SVCP/hello --pay-to $PAYEE --price 1uaeth \
  --grpc 127.0.0.1:$GRPCP --chain-id $CID --name "Aether hello" --description "A devnet hello." --free /help \
  --public-url http://127.0.0.1:$PAYP > $S/paywall-hello.log 2>&1 &
echo $! >> $S/pids
sleep 2
cat > $S/env.sh <<EOF
export AETHER_E2E_WORK=$S
export AETHER_E2E_RPC=http://127.0.0.1:$RPCP
export AETHER_E2E_GRPC=127.0.0.1:$GRPCP
export AETHER_E2E_CHAIN_ID=$CID
export AETHER_E2E_HELLO_PORT=$PAYP
export AETHER_E2E_SITE_PORT=$((PB + 899))
export AETHER_E2E_USDC_PATH=$USDC_PATH
export AETHER_E2E_USDC_BASE=$USDC_BASE
export AETHER_E2E_USDC_DENOM=$USDC_DENOM
export AETHER_E2E_MINER=$MA
export AETHER_E2E_PAYEE=$PAYEE
export AETHER_E2E_OWNER=$OWNER
EOF
echo "== ready: source $S/env.sh"
