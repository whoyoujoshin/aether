#!/bin/bash
# The notary (cmd/notary, docs/NOTARY.md) against a real node: a
# one-validator aether-rc chain, the notary's key made by `notary
# init-key` in an encrypted file keyring opened from a credential-style
# passphrase file, and the paywall in front of it as on Tokyo.
#
#   1. through the paywall: /help free, an unpaid notarize 402
#   2. 12 hashes at once straight to the notary: every one answered 200
#      with a receipt whose memo transaction is a send from the notary to
#      itself; /verify says valid; a forged receipt doesn't verify
#   3. a restart: a hash taken just before still gets its receipt, and
#      the earlier receipts are still served
#
#   scripts/rc/notary.sh
#
# Uses ports 26656-26658, 9090, 8501 and 8516. Stop leftovers with:
# pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-notary}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin $S/creds
cd "$REPO"
for c in aetherd rcgenesis powminer notary paywall; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
fail() { echo "FAIL: $*"; tail -20 $S/notary.log 2>/dev/null; pkill -f "$S/bin/"; exit 1; }
B=$S/bin/aetherd; CID=aether-rc-notary; PRICE=0.0001uaeth
H=$S/a/.aether; KR="--keyring-backend test"

HOME=$S/a $B init founder --chain-id $CID --home $H >/dev/null 2>&1
HOME=$S/a $B keys add miner $KR --home $H >/dev/null 2>&1
MA=$(HOME=$S/a $B keys show miner -a $KR --home $H)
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
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
echo "== chain up at $(tip)"

# The notary's key: an encrypted keyring, its passphrase where systemd
# would put a credential.
head -c 24 /dev/urandom | base64 > $S/creds/keyring; chmod 600 $S/creds/keyring
NA=$(CREDENTIALS_DIRECTORY=$S/creds $S/bin/notary init-key --keyring-dir $S/notary-kr | sed -n 's/^Notary key "notary": \(aether1[a-z0-9]*\).*/\1/p')
[ -n "$NA" ] || fail "init-key printed no address"
echo "== notary key $NA"

HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
for i in $(seq 1 300); do [ "$(bal $MA)" -ge 10000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
HOME=$S/a $B tx bank send miner $NA 5000000uaeth --chain-id $CID $KR --home $H --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y >/dev/null 2>&1
for i in $(seq 1 30); do [ "$(bal $NA)" -gt 0 ] && break; sleep 1; done
before=$(bal $NA)
echo "== notary funded: $before uaeth"

start_notary() {
  CREDENTIALS_DIRECTORY=$S/creds nohup $S/bin/notary --listen 127.0.0.1:8501 --grpc localhost:9090 --chain-id $CID \
    --keyring-dir $S/notary-kr --dir $S/notary-state --public-url http://127.0.0.1:8516 --interval 2s >> $S/notary.log 2>&1 &
  for i in $(seq 1 30); do curl -sf localhost:8501/help >/dev/null && return; sleep 1; done
  fail "the notary didn't start"
}
start_notary
nohup $S/bin/paywall --listen 127.0.0.1:8516 --upstream http://127.0.0.1:8501 --pay-to $MA --price "0.0005 AETH" \
  --grpc localhost:9090 --chain-id $CID --name "Aether notary" --free /help,/receipt,/verify --settlement-claims $S/claims > $S/paywall.log 2>&1 &
for i in $(seq 1 30); do curl -sf localhost:8516/help >/dev/null && break; sleep 1; done

echo "== 1: through the paywall"
[ "$(curl -s -o /dev/null -w '%{http_code}' localhost:8516/help)" = 200 ] || fail "/help through the paywall"
paid=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d "{\"hash\":\"$(printf x | sha256sum | cut -c1-64)\"}" localhost:8516/)
[ "$paid" = 402 ] || fail "an unpaid notarize answered $paid"
[ "$(curl -s -o /dev/null -w '%{http_code}' "localhost:8516/receipt?hash=$(printf x | sha256sum | cut -c1-64)")" = 404 ] || fail "/receipt through the paywall"
echo "   /help 200, unpaid notarize 402, /receipt free"

echo "== 2: 12 hashes at once"
pids=()
for i in $(seq 1 12); do
  agent=""; [ $((i % 3)) = 0 ] && agent=',"agent":"8453:1237117"'
  curl -s -X POST -H 'Content-Type: application/json' -d "{\"hash\":\"$(printf "doc$i" | sha256sum | cut -c1-64)\"$agent}" localhost:8501/ > $S/r$i.json &
  pids+=($!)
done
wait "${pids[@]}"
python3 - "$S" "$NA" <<'PYEOF' || fail "receipts"
import json,sys
S,na=sys.argv[1:]
txs=set()
for i in range(1,13):
    r=json.load(open(f"{S}/r{i}.json"))
    assert r["status"]=="anchored", (i,r)
    rc=r["receipt"]; assert rc["notary"]==na and rc["height"]>0, rc
    txs.add(rc["txHash"])
    json.dump(rc,open(f"{S}/receipt{i}.json","w"))
print(f"   12 anchored in {len(txs)} transaction(s)")
PYEOF
TXH=$(python3 -c "import json;print(json.load(open('$S/receipt1.json'))['txHash'])")
HOME=$S/a $B q tx $TXH --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c '
import json,sys
t=json.load(sys.stdin); m=t["tx"]["body"]["messages"][0]
assert t["code"]==0, t["code"]
assert m["from_address"]==m["to_address"]=="'$NA'", m
assert t["tx"]["body"]["memo"].startswith("notary:v1:"), t["tx"]["body"]["memo"]
assert int(t["tx"]["body"]["timeout_height"])>0
print("   on chain:", t["tx"]["body"]["memo"], "timeout_height", t["tx"]["body"]["timeout_height"])' || fail "the anchoring transaction"
for i in 1 3 12; do
  v=$(curl -s -X POST -H 'Content-Type: application/json' --data @$S/receipt$i.json localhost:8516/verify)
  echo "$v" | python3 -c 'import json,sys;v=json.load(sys.stdin);assert v["valid"],v' || fail "receipt $i didn't verify: $v"
done
python3 -c "
import json;r=json.load(open('$S/receipt2.json'));r['hash']='00'*32;json.dump(r,open('$S/forged.json','w'))"
v=$(curl -s -X POST -H 'Content-Type: application/json' --data @$S/forged.json localhost:8516/verify)
echo "$v" | python3 -c 'import json,sys;v=json.load(sys.stdin);assert not v["valid"] and not v["proof"],v' || fail "a forged receipt verified: $v"
echo "   receipts 1, 3, 12 verify through the paywall; a forged one doesn't"

echo "== 3: a restart"
LATE=$(printf late | sha256sum | cut -c1-64)
curl -s -m 1 -X POST -H 'Content-Type: application/json' -d "{\"hash\":\"$LATE\"}" localhost:8501/ >/dev/null
pkill -f "$S/bin/notary"; sleep 1
start_notary
for i in $(seq 1 30); do
  st=$(curl -s "localhost:8501/receipt?hash=$LATE" | python3 -c 'import json,sys;print(json.load(sys.stdin)["receipts"][0]["status"])' 2>/dev/null)
  [ "$st" = anchored ] && break; sleep 1
done
[ "$st" = anchored ] || fail "the hash taken before the restart: $st"
[ "$(curl -s "localhost:8501/receipt?hash=$(printf doc5 | sha256sum | cut -c1-64)" | python3 -c 'import json,sys;print(json.load(sys.stdin)["receipts"][0]["status"])')" = anchored ] || fail "an earlier receipt after the restart"
after=$(bal $NA)
echo "   the late hash anchored after the restart; earlier receipts still served"
echo "   the notary spent $((before - after)) uaeth on $(ls $S/notary-state/batches | wc -l) batch(es)"
pkill -f "$S/bin/"
echo "PASS: notary on $CID ($S)"
