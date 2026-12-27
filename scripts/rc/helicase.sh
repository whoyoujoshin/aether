#!/bin/bash
# Helicase (docs/HELICASE.md), the relaying a validator does in the blocks
# it proposes, against two real chains: a one-validator aether-rc chain
# started with --helicase.counterparty-rpc and --helicase.client-id, as
# London runs it, and counterpartyd beside it (addresses cparty1..., so
# the two chains have two prefixes).
#
# cmd/helicasetest then opens the path with the relayer's handshake and
# checks, with nothing relaying onto Aether except the proposer:
#
#   in       the counterparty sends to Aether: Helicase delivers it
#   out      Aether sends to the counterparty: Helicase brings the
#            acknowledgement back
#   timeout  an Aether send nobody relays: Helicase proves it never
#            arrived, and Aether refunds the sender
#
# and that every transaction that did this carries no signature, the memo
# "helicase" and the Helicase address as its sender.
#
# The inflow cap is on from block 1 on an aether-rc chain, so genesis
# lists the counterparty's stake over channel-0 (the first channel a
# fresh chain opens); without that the "in" transfer would be refused.
#
#   scripts/rc/helicase.sh
#
# Uses ports 26656-26658, 9090 (Aether), 26556-26558 and 9080
# (counterparty). Stop leftovers with: pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-helicase}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin
cd "$REPO"
for c in aetherd rcgenesis powminer counterpartyd helicasetest; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
fail() { echo "FAIL: $*"; pkill -f "$S/bin/"; exit 1; }
B=$S/bin/aetherd; C=$S/bin/counterpartyd
ACID=aether-rc-helicase; CCID=counterparty-1; PRICE=0.0001uaeth; CPRICE=0.0001stake
AH=$S/a/.aether; CH=$S/c/.cparty; KR="--keyring-backend test"

# --- Aether: one founder, fast epochs, Helicase following the counterparty ---
HOME=$S/a $B init founder --chain-id $ACID --home $AH >/dev/null 2>&1
for k in miner relayer user; do HOME=$S/a $B keys add $k $KR --home $AH >/dev/null 2>&1; done
aaddr() { HOME=$S/a $B keys show $1 -a $KR --home $AH; }
MA=$(aaddr miner); AR=$(aaddr relayer); AU=$(aaddr user)
python3 - "$S" "$MA" <<'PYEOF'
import json,subprocess,sys
S,ma=sys.argv[1:]
out=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",f"{S}/a/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/a"})
json.dump([{"name":"founder","consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":ma}],open(S+"/operators.json","w"))
PYEOF
$S/bin/rcgenesis --base $AH/config/genesis.json --operators $S/operators.json --chain-id $ACID \
  --genesis-time $(date -u +%Y-%m-%dT%H:%M:%SZ) --out $S/genesis.json >/dev/null || fail rcgenesis
python3 - "$S/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
ic=g['app_state'].setdefault('inflowcap',{})
ic.setdefault('params',{})['entries']=[{"channel_id":"channel-0","denom":"stake","cap":"1000000000000"}]
json.dump(g,open(p,'w'),indent=1)
PYEOF
cp $S/genesis.json $AH/config/genesis.json
sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' $AH/config/config.toml
HOME=$S/a $B start --home $AH --minimum-gas-prices $PRICE \
  --helicase.counterparty-rpc http://127.0.0.1:26557 --helicase.client-id 07-tendermint-0 --helicase.interval 2s > $S/aether.log 2>&1 &

# --- the counterparty ---
HOME=$S/c $C init cval --chain-id $CCID --home $CH >/dev/null 2>&1
HOME=$S/c $C keys add val $KR --home $CH >/dev/null 2>&1
HOME=$S/c $C keys add relayer $KR --home $CH >/dev/null 2>&1
VA=$(HOME=$S/c $C keys show val -a $KR --home $CH); CR=$(HOME=$S/c $C keys show relayer -a $KR --home $CH)
HOME=$S/c $C genesis add-genesis-account $VA 1000000000000stake --home $CH >/dev/null 2>&1 || fail "cparty genesis account"
HOME=$S/c $C genesis add-genesis-account $CR 100000000000stake --home $CH >/dev/null 2>&1 || fail "cparty relayer account"
HOME=$S/c $C genesis gentx val 500000000000stake --chain-id $CCID $KR --home $CH >/dev/null 2>&1 || fail gentx
HOME=$S/c $C genesis collect-gentxs --home $CH >/dev/null 2>&1 || fail collect-gentxs
sed -i -e 's#^laddr = "tcp://127.0.0.1:26657"#laddr = "tcp://127.0.0.1:26557"#' -e 's#^laddr = "tcp://0.0.0.0:26656"#laddr = "tcp://0.0.0.0:26556"#' \
  -e 's#^proxy_app = .*#proxy_app = "tcp://127.0.0.1:26558"#' -e 's/^timeout_commit = .*/timeout_commit = "1s"/' \
  -e 's/^pprof_laddr = .*/pprof_laddr = ""/' $CH/config/config.toml
sed -i -e 's#address = "localhost:9090"#address = "localhost:9080"#' -e 's#address = "0.0.0.0:9090"#address = "0.0.0.0:9080"#' $CH/config/app.toml
python3 - "$CH/config/app.toml" <<'PYEOF'
import re,sys
p=sys.argv[1]; s=open(p).read()
s=re.sub(r'(\[api\]\s*\n(?:#.*\n|\s*\n)*enable = )true', r'\1false', s)
s=re.sub(r'(\[grpc-web\]\s*\n(?:#.*\n|\s*\n)*enable = )true', r'\1false', s)
open(p,'w').write(s)
PYEOF
HOME=$S/c $C start --home $CH --minimum-gas-prices $CPRICE > $S/cparty.log 2>&1 &

tip() { curl -s localhost:$1/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
for i in $(seq 1 90); do [ "$(tip 26657)" -ge 3 ] && [ "$(tip 26557)" -ge 3 ] && break; sleep 1; done
[ "$(tip 26557)" -ge 3 ] || fail "counterparty didn't start (see $S/cparty.log)"
[ "$(tip 26657)" -ge 3 ] || fail "aether didn't start (see $S/aether.log)"
echo "== both chains up: aether $(tip 26657), $CCID $(tip 26557)"

abal() { HOME=$S/a $B q bank balances $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))'; }
# The founder mines until it can fund the relayer (the handshake only)
# and the user, then stops.
HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $ACID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
for i in $(seq 1 300); do [ "$(abal $MA)" -ge 12000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
echo "== founder holds $(abal $MA) uaeth"
for to in $AR $AU; do
  HOME=$S/a $B tx bank send miner $to 4000000uaeth --chain-id $ACID $KR --home $AH --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y >/dev/null 2>&1
  sleep 6
done
echo "   aether relayer $AR: $(abal $AR) uaeth; user $AU: $(abal $AU) uaeth; counterparty relayer $CR"
[ "$(abal $AR)" -gt 0 ] && [ "$(abal $AU)" -gt 0 ] || fail "aether keys not funded"

echo "== helicasetest: handshake, then in, out and timeout through Helicase alone"
$S/bin/helicasetest --aether-rpc http://127.0.0.1:26657 --aether-grpc 127.0.0.1:9090 --aether-chain-id $ACID --aether-home $AH \
  --aether-relayer-key relayer --aether-user-key user --aether-gas-prices $PRICE \
  --cparty-rpc http://127.0.0.1:26557 --cparty-grpc 127.0.0.1:9080 --cparty-chain-id $CCID --cparty-home $CH --cparty-key relayer \
  --cparty-gas-prices $CPRICE --cparty-denom stake --keyring-backend test --wait 120s > $S/helicasetest.log 2>&1
RC=$?
cat $S/helicasetest.log
[ $RC = 0 ] || { echo "--- helicase lines in the node's log"; grep -i helicase $S/aether.log | tail -15 | cut -c1-300; fail "helicasetest exited $RC"; }
N=$(grep -ci 'helicase' $S/aether.log)
echo "   the node's log has $N helicase lines"
pkill -f "$S/bin/"
echo "PASS: helicase rehearsal ($S)"
