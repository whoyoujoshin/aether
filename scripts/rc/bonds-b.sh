#!/bin/bash
# Bonds version B through real transactions (x/escrow/bonds.go,
# docs/JOBS.md "Bonds"), on a one-validator aether-rc chain, where the
# rule is on from block 1:
#
#   1. the seller posts a bond naming the arbiter (bond:<seller>:<arbiter>)
#      and one naming nobody (bond:<seller>)
#   2. the buyer hires the seller with that arbiter (job:<id> terms)
#   3. the arbiter refunds the hire: the buyer gets the hire back and the
#      same again from the first bond; the second is untouched
#   4. a second hire the seller refunds itself: nothing taken
#
#   scripts/rc/bonds-b.sh
#
# Uses ports 26656-26658 and 9090. Stop leftovers with: pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-bonds-b}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin
cd "$REPO"
for c in aetherd rcgenesis powminer; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
fail() { echo "FAIL: $*"; exit 1; }
B=$S/bin/aetherd; CID=aether-rc-bonds; PRICE=0.0001uaeth
H=$S/a/.aether; KR="--keyring-backend test"
BOARD=aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl # jobs.Address(): the app's bond payee (TestBondTake_PayeeIsTheJobBoard)

HOME=$S/a $B init founder --chain-id $CID --home $H >/dev/null 2>&1
for k in miner seller buyer arbiter; do HOME=$S/a $B keys add $k $KR --home $H >/dev/null 2>&1; done
addr() { HOME=$S/a $B keys show $1 -a $KR --home $H; }
MA=$(addr miner); SELLER=$(addr seller); BUYER=$(addr buyer); ARB=$(addr arbiter)
python3 - "$S" "$MA" <<'PYEOF'
import json,subprocess,sys
S,ma=sys.argv[1:]
out=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",f"{S}/a/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/a"})
json.dump([{"name":"founder","consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":ma}],open(S+"/operators.json","w"))
PYEOF
$S/bin/rcgenesis --base $H/config/genesis.json --operators $S/operators.json --chain-id $CID \
  --genesis-time $(date -u +%Y-%m-%dT%H:%M:%SZ) --out $S/genesis.json >/dev/null || fail rcgenesis
python3 - "$S/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
json.dump(g,open(p,'w'),indent=1)
PYEOF
cp $S/genesis.json $H/config/genesis.json
sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' $H/config/config.toml
HOME=$S/a $B start --home $H --minimum-gas-prices $PRICE > $S/node.log 2>&1 &
tip() { curl -s localhost:26657/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
bal() { HOME=$S/a $B q bank balances $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))'; }
TX="--chain-id $CID $KR --home $H --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y -o json"
code() { python3 -c 'import json,sys;print(json.load(sys.stdin).get("code",1))' 2>/dev/null || echo 1; }
send() { HOME=$S/a $B tx bank send miner $1 $2 $TX >/dev/null 2>&1; sleep 5; }
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
echo "== chain up at $(tip)"

HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
for i in $(seq 1 300); do [ "$(bal $MA)" -ge 40000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
for a in $SELLER $BUYER $ARB; do send $a 12000000uaeth; done
echo "== seller $(bal $SELLER), buyer $(bal $BUYER), arbiter $(bal $ARB)"

esc() { HOME=$S/a $B tx escrow "$@" $TX; }
lastid() { HOME=$S/a $B q escrow list $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;e=json.load(sys.stdin).get("escrows",[]);print(max(int(x["id"]) for x in e) if e else 0)'; }
held() { HOME=$S/a $B q escrow show $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;d=json.load(sys.stdin);e=d.get("escrow",d);print(next((c["amount"] for c in e.get("amount",[]) if c["denom"]=="uaeth"),"0"))' 2>/dev/null || echo gone; }

echo "== 1: bonds"
[ "$(esc create $BOARD 5000000uaeth --from seller --expires-in 168h --on-expiry refund --terms "bond:$SELLER:$ARB" | code)" = 0 ] || fail "bond naming the arbiter"
sleep 5; B1=$(lastid $SELLER)
[ "$(esc create $BOARD 3000000uaeth --from seller --expires-in 168h --on-expiry refund --terms "bond:$SELLER" | code)" = 0 ] || fail "bond naming nobody"
sleep 5; B2=$(lastid $SELLER)
echo "   bond $B1 names the arbiter: $(held $B1); bond $B2 names nobody: $(held $B2)"

echo "== 2-3: a hire, refunded by the arbiter"
[ "$(esc create $SELLER 2000000uaeth --from buyer --arbiter $ARB --expires-in 48h --on-expiry release --terms job:0123456789abcdef | code)" = 0 ] || fail hire
sleep 5; H1=$(lastid $BUYER)
before=$(bal $BUYER)
OUT=$(esc refund $H1 --from arbiter); [ "$(echo "$OUT" | code)" = 0 ] || fail "arbiter refund: $OUT"
sleep 5
HASH=$(echo "$OUT" | python3 -c 'import json,sys;print(json.load(sys.stdin)["txhash"])')
after=$(bal $BUYER)
echo "   buyer $before -> $after (+$((after - before)))"
[ $((after - before)) -eq 4000000 ] || fail "buyer should get the hire back and the same from the bond"
[ "$(held $B1)" = 3000000 ] || fail "bond $B1 should hold 3000000, holds $(held $B1)"
[ "$(held $B2)" = 3000000 ] || fail "bond $B2 (names nobody) should be untouched"
HOME=$S/a $B q tx $HASH --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c '
import json,sys
for e in json.load(sys.stdin)["events"]:
    if e["type"]=="escrow_bond_taken": print("   event:", {a["key"]: a["value"] for a in e["attributes"] if a["key"]!="msg_index"})'

echo "== 4: a hire the seller refunds itself"
[ "$(esc create $SELLER 1000000uaeth --from buyer --arbiter $ARB --expires-in 48h --on-expiry release --terms job:fedcba9876543210 | code)" = 0 ] || fail hire2
sleep 5; H2=$(lastid $BUYER)
[ "$(esc refund $H2 --from seller | code)" = 0 ] || fail "seller refund"
sleep 5
[ "$(held $B1)" = 3000000 ] || fail "a seller's own refund took from the bond"
echo "   bond $B1 still $(held $B1)"
pkill -f "$S/bin/"
echo "PASS: bonds version B on $CID ($S)"
