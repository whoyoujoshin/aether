#!/bin/bash
# The signing programs no other rehearsal starts, against a real node: a
# one-validator aether-rc chain with fees on (0.0001uaeth), the account
# opener as on aether-1, and then
#
#   1. wallet (the CLI): two new accounts; `wallet open-account` opens one
#      through the opener, a second opening is turned down; `wallet send`
#      pays the other, at the node's own minimum gas price
#   2. walletapi (Aether Pay's back end) on an encrypted keyring: refused
#      without its token; unlock; a new account, opened through the
#      opener; the Mine tab's miner mines it a find the chain accepts;
#      then a send from it, and the send shows in its history
#   3. auxpowd (the merged-mining bridge) with cmd/auxpowtest as the pool:
#      two proofs of work accepted, the reward address paid
#
#   scripts/rc/services.sh
#
# Uses ports 26656-26658, 9090, 18080 (opener), 18490 (walletapi) and
# 18336 (auxpowd). Stop leftovers with: pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-services}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin
cd "$REPO"
for c in aetherd rcgenesis powminer faucet wallet walletapi auxpowd auxpowtest; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
fail() { echo "FAIL: $*"; pkill -f "$S/bin/"; exit 1; }
B=$S/bin/aetherd; CID=aether-rc-services; PRICE=0.0001uaeth
H=$S/a/.aether; KR="--keyring-backend test"
HOME=$S/a $B init founder --chain-id $CID --home $H >/dev/null 2>&1
for k in miner opener bridge; do HOME=$S/a $B keys add $k $KR --home $H >/dev/null 2>&1; done
addr() { HOME=$S/a $B keys show $1 -a $KR --home $H; }
MA=$(addr miner); OPENER=$(addr opener); BRIDGE=$(addr bridge)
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
# Sends from the founder; a refused broadcast is retried until the
# recipient's balance shows it.
fund() {
  local before; before=$(bal $1)
  for try in 1 2 3 4; do
    HOME=$S/a $B tx bank send miner $1 $2 --chain-id $CID $KR --home $H --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y -o json >/dev/null 2>&1
    for i in 1 2 3 4 5 6; do sleep 1; [ "$(bal $1)" -gt "$before" ] && return 0; done
  done
  return 1
}
waitbal() { for i in $(seq 1 ${3:-40}); do [ "$(bal $1)" -ge "$2" ] && return 0; sleep 1; done; return 1; }
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
[ "$(tip)" -ge 3 ] || fail "the node didn't start (see $S/node.log)"
echo "== chain up at $(tip)"

HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/founder-miner.log 2>&1 &
for i in $(seq 1 300); do [ "$(bal $MA)" -ge 15000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
echo "== founder holds $(bal $MA) uaeth"
fund $OPENER 5000000uaeth || fail "funding the opener"
fund $BRIDGE 2000000uaeth || fail "funding the bridge"
echo "== opener $(bal $OPENER), bridge $(bal $BRIDGE)"

# The opener, as on aether-1 except --caller-limit: everything here calls from 127.0.0.1.
$S/bin/faucet --opener --from opener $KR --keyring-dir $H --grpc localhost:9090 --chain-id $CID --port 18080 \
  --caller-limit 0 --gas-price auto > $S/opener.log 2>&1 &
for i in $(seq 1 30); do curl -s -o /dev/null -w '%{http_code}' "localhost:18080/challenge?address=$MA" | grep -q 200 && break; sleep 1; done
OPENURL=http://127.0.0.1:18080/request

echo "== 1. wallet: open-account, send"
WK=$S/wallet-keys; mkdir -p $WK
W="$S/bin/wallet --keyring-dir $WK --keyring-backend test --grpc localhost:9090 --chain-id $CID"
$W create alice > $S/wallet-alice.txt 2>&1 || { cat $S/wallet-alice.txt; fail "wallet create alice"; }
$W create bob > $S/wallet-bob.txt 2>&1 || { cat $S/wallet-bob.txt; fail "wallet create bob"; }
ALICE=$(grep -o 'aether1[0-9a-z]*' $S/wallet-alice.txt | head -1); BOB=$(grep -o 'aether1[0-9a-z]*' $S/wallet-bob.txt | head -1)
[ -n "$ALICE" ] && [ -n "$BOB" ] && [ "$ALICE" != "$BOB" ] || fail "wallet create printed no addresses"
$W open-account $ALICE --opener $OPENURL > $S/wallet-open.txt 2>&1 || { cat $S/wallet-open.txt; fail "wallet open-account"; }
sed 's/^/   /' $S/wallet-open.txt | head -4
waitbal $ALICE 1000 || fail "the opener's 0.001 AETH didn't reach $ALICE"
echo "   alice opened: $(bal $ALICE) uaeth"
$W open-account $ALICE --opener $OPENURL > $S/wallet-open-again.txt 2>&1
grep -q 'already has an account' $S/wallet-open-again.txt || { cat $S/wallet-open-again.txt; fail "a second opening of the same account wasn't turned down"; }
[ "$(bal $ALICE)" = 1000 ] || fail "a second opening paid again: alice holds $(bal $ALICE)"
echo "   a second opening turned down: $(head -1 $S/wallet-open-again.txt | cut -c1-120)"
fund $ALICE 1000000uaeth || fail "funding alice"
$W send alice $BOB 250000uaeth > $S/wallet-send.txt 2>&1 || { cat $S/wallet-send.txt; fail "wallet send"; }
waitbal $BOB 250000 || { cat $S/wallet-send.txt; fail "wallet send: 250000uaeth didn't reach bob"; }
AFTER=$(bal $ALICE)
[ "$AFTER" -lt 751000 ] && [ "$AFTER" -gt 700000 ] || fail "alice holds $AFTER after sending 250000 of 1001000: the fee isn't the node's minimum"
echo "   alice sent bob 250000uaeth; fee paid $(( 1001000 - 250000 - AFTER )) uaeth; wallet balance says: $($W balance $BOB 2>&1 | tr '\n' ' ' | cut -c1-120)"

echo "== 2. walletapi: encrypted keyring, opener, the Mine tab's miner, send"
PAY=$S/pay; mkdir -p $PAY; TOKEN=devnet-wallet-token; API=http://127.0.0.1:18490
AETHER_WALLET_TOKEN=$TOKEN $S/bin/walletapi --keyring-dir $PAY/keyring --keyring-backend file --grpc localhost:9090 --rpc http://localhost:26657 \
  --chain-id $CID --explorer "" --opener $OPENURL --port 18490 --lock-after 0 > $S/walletapi.log 2>&1 &
api() { local m=$1 p=$2; shift 2; curl -s -m 60 -X $m -H "X-Wallet-Token: $TOKEN" -H 'Content-Type: application/json' "$API$p" "$@"; }
jget() { python3 -c 'import json,sys
try: d=json.load(sys.stdin)
except Exception: print(""); sys.exit(0)
for k in sys.argv[1].split("."):
    d = d.get(k, "") if isinstance(d, dict) else ""
print(d if not isinstance(d, bool) else str(d).lower())' "$1"; }
for i in $(seq 1 30); do [ "$(curl -s -o /dev/null -w '%{http_code}' $API/api/version)" != 000 ] && break; sleep 1; done
code=$(curl -s -o /dev/null -w '%{http_code}' $API/api/accounts)
[ "$code" = 401 ] || fail "walletapi answered $code without its token, want 401"
r=$(api POST /api/keyring/unlock -d '{"password":"devnet-wallet-password"}'); [ "$(echo "$r" | jget unlocked)" = true ] || fail "unlock: $r"
r=$(api POST /api/accounts/create -d '{"name":"pay"}'); PAYADDR=$(echo "$r" | jget address)
[ -n "$PAYADDR" ] || fail "create account: $(echo "$r" | cut -c1-200)"
ls $PAY/keyring/keyring-file >/dev/null 2>&1 || fail "the account isn't in an encrypted file keyring under $PAY/keyring"
r=$(api POST /api/accounts/open -d '{"name":"pay"}'); [ "$(echo "$r" | jget opened)" = true ] || fail "open account: $r"
waitbal $PAYADDR 1000 || fail "the opener's 0.001 AETH didn't reach walletapi's account"
echo "   account $PAYADDR opened through the opener: $(bal $PAYADDR) uaeth"
r=$(api POST /api/mine/start -d '{"name":"pay","threads":2}'); [ "$(echo "$r" | jget running)" = true ] || fail "mine start: $(echo "$r" | cut -c1-300)"
for i in $(seq 1 240); do
  st=$(api GET /api/mine/status); [ "$(echo "$st" | jget accepted)" -ge 1 ] 2>/dev/null && break; sleep 2
done
echo "   miner: $(echo "$st" | python3 -c 'import json,sys;d=json.load(sys.stdin);print("%d finds, %d accepted, %.0f H/s on %d threads; submissions: %s" % (d.get("finds",0),d.get("accepted",0),d.get("rate",0),d.get("threads",0),[(s.get("height"),s.get("status"),s.get("reason","")) for s in d.get("submissions",[])][:6]))' 2>/dev/null)"
[ "$(echo "$st" | jget accepted)" -ge 1 ] 2>/dev/null || fail "walletapi's miner had no find accepted in 8 minutes"
api POST /api/mine/stop >/dev/null
waitbal $PAYADDR 1000000 || fail "the accepted find didn't pay walletapi's account"
# A find still on its way holds the account's next sequence number, and a
# send signed meanwhile is refused (code 32): wait until none is.
for i in $(seq 1 30); do
  api GET /api/mine/status | python3 -c 'import json,sys
sys.exit(1 if any(s.get("status") in ("waiting","sending","pending") for s in json.load(sys.stdin).get("submissions",[])) else 0)' 2>/dev/null && break
  sleep 1
done
sleep 3
before=$(bal $BOB)
for try in 1 2 3; do
  r=$(api POST /api/send -d "{\"from\":\"pay\",\"to\":\"$BOB\",\"amount\":\"500000\"}")
  [ "$(echo "$r" | jget code)" = 32 ] || break
  echo "   note: send refused for its sequence number (a find was still settling), trying again: $(echo "$r" | jget message | cut -c1-80)"
  sleep 4
done
[ "$(echo "$r" | jget success)" = true ] || fail "walletapi send: $(echo "$r" | cut -c1-300)"
TX=$(echo "$r" | jget tx_hash)
waitbal $BOB $(( before + 500000 )) || fail "walletapi's send didn't reach bob"
echo "   sent bob 500000uaeth: $TX"
sleep 3
api GET "/api/history?address=$PAYADDR" > $S/walletapi-history.json
grep -qi "$TX" $S/walletapi-history.json || fail "the send isn't in walletapi's history for the account"
echo "   history lists it ($(python3 -c 'import json,sys;print(len(json.load(open(sys.argv[1]))))' $S/walletapi-history.json 2>/dev/null) entries)"
r=$(api POST /api/keyring/lock); code=$(api GET /api/accounts -o /dev/null -w '%{http_code}')
[ "$code" = 423 ] || fail "after locking, walletapi answered $code for the accounts, want 423"
echo "   locked: accounts answer 423 until the password is given again"

echo "== 3. auxpowd: the merged-mining bridge, cmd/auxpowtest as the pool"
printf 'devnet-pool-password' > $S/rpc-pass; chmod 600 $S/rpc-pass
$W create pooled > $S/wallet-pooled.txt 2>&1; REWARD=$(grep -o 'aether1[0-9a-z]*' $S/wallet-pooled.txt | head -1)
[ -n "$REWARD" ] || fail "no reward address"
$S/bin/auxpowd --listen 127.0.0.1:18336 --node http://127.0.0.1:26657 --grpc 127.0.0.1:9090 --home $H --keyring-backend test \
  --from bridge --rpc-user pool --rpc-password-file $S/rpc-pass > $S/auxpowd.log 2>&1 &
for i in $(seq 1 30); do [ "$(curl -s -o /dev/null -w '%{http_code}' 127.0.0.1:18336/health)" = 200 ] && break; sleep 1; done
[ "$(curl -s -o /dev/null -w '%{http_code}' 127.0.0.1:18336/health)" = 200 ] || { tail -5 $S/auxpowd.log; fail "auxpowd isn't healthy"; }
bbefore=$(bal $BRIDGE)
$S/bin/auxpowtest --auxpowd http://127.0.0.1:18336 --rpc-user pool --rpc-password devnet-pool-password --reward-address $REWARD \
  --aether-chain-id $CID --rounds 2 --wait 6s > $S/auxpowtest.log 2>&1 || { tail -20 $S/auxpowtest.log; tail -5 $S/auxpowd.log; fail "auxpowtest (the pool)"; }
sed 's/^/   /' $S/auxpowtest.log | tail -6 | cut -c1-200
for i in $(seq 1 40); do [ "$(grep -c 'accepted at height' $S/auxpowd.log)" -ge 2 ] && break; sleep 1; done
[ "$(grep -c 'accepted at height' $S/auxpowd.log)" -ge 2 ] || { tail -5 $S/auxpowd.log; fail "the chain didn't accept both of auxpowd's submissions"; }
grep 'accepted at height' $S/auxpowd.log | sed 's/^.*[0-9] \([0-9A-F]\{12\}\)[0-9A-F]*: /   \1...: /' | cut -c1-140
waitbal $REWARD 2000000 30 || { tail -5 $S/auxpowd.log; fail "two accepted proofs paid the reward address $(bal $REWARD) uaeth"; }
echo "   reward address $REWARD holds $(bal $REWARD) uaeth; the bridge paid $(( bbefore - $(bal $BRIDGE) )) uaeth in fees"
[ "$(bal $BRIDGE)" -lt "$bbefore" ] || fail "the bridge's submissions paid no fee: did it sign them?"

pkill -f "$S/bin/"
echo "PASS: services rehearsal ($S)"
