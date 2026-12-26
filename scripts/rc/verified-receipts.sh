#!/bin/bash
# Verified receipts (docs/VERIFIED-RECEIPTS.md) against a real node: a
# one-validator aether-rc chain on which things happen, and the TypeScript
# and Python light clients proving them from one trusted header, trusting
# nothing else the node says.
#
# On the chain:
#   - a payment with a memo, and a payment that fails in its block (the
#     sender hasn't the money; the fee is paid, nothing moves);
#   - a hash notarized by cmd/notary (its key in an encrypted keyring);
#   - a bond the seller posts naming the arbiter, a job posted and hired
#     three times: released by the buyer, refunded by the arbiter (which
#     takes the hire's amount from the bond), and left open.
#
# Then both clients (clients/ts/test/live/receiptsLive.ts,
# clients/python/tests/live_receipts.py) start from the header at a height
# before any of it and check: the payment (and that asking one uaeth more,
# another memo or another payee is refused), the failed payment refused,
# the same node passing the failed payment off as a success refused, the
# notary receipt, each hire's outcome, the escrows in the chain's state
# and what the bond still holds.
#
# Takes about 3 minutes, and uses ports 26656-26658, 9090, 1317 and 8501.
#
#   scripts/rc/verified-receipts.sh              # work dir: $TMPDIR/aether-receipts
#   KEEP=yes scripts/rc/verified-receipts.sh     # leave the devnet running afterwards
#
# Stop leftovers with: pkill -f "aether-receipts/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-receipts}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin $S/creds
cd "$REPO"
for c in aetherd rcgenesis powminer notary; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
fail() { echo "FAIL: $*"; pkill -f "$S/bin/"; exit 1; }
B=$S/bin/aetherd; CID=aether-rc-receipts; PRICE=0.0001uaeth
H=$S/a/.aether; KR="--keyring-backend test"
BOARD=aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl # the job board's keyless address (jobs.Address())

HOME=$S/a $B init founder --chain-id $CID --home $H >/dev/null 2>&1
for k in miner buyer seller arbiter merchant poor; do HOME=$S/a $B keys add $k $KR --home $H >/dev/null 2>&1; done
addr() { HOME=$S/a $B keys show $1 -a $KR --home $H; }
MA=$(addr miner); BUYER=$(addr buyer); SELLER=$(addr seller); ARB=$(addr arbiter); MERCHANT=$(addr merchant); POOR=$(addr poor)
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
RPC=http://127.0.0.1:26657
tip() { curl -s $RPC/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
bal() { HOME=$S/a $B q bank balances $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))'; }
TX="--chain-id $CID $KR --home $H --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y -o json"
# Sends a transaction and prints its hash once a block holds it, whatever its result.
tx() {
  local out hash
  out=$(HOME=$S/a $B tx "$@" $TX 2>&1)
  hash=$(echo "$out" | python3 -c 'import json,sys;r=json.load(sys.stdin);print(r["txhash"] if r.get("code",0)==0 else "")' 2>/dev/null)
  [ -n "$hash" ] || { echo "tx $* refused: $out" >&2; return 1; }
  for i in $(seq 1 30); do
    curl -s "$RPC/tx?hash=0x$hash" | grep -q '"tx_result"' && { echo $hash; return 0; }
    sleep 1
  done
  echo "tx $* never landed" >&2; return 1
}
code() { curl -s "$RPC/tx?hash=0x$1" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["tx_result"].get("code",0))'; }
ok() { [ "$(code $1)" = 0 ] || fail "$2 failed in its block (code $(code $1))"; }
lastid() { HOME=$S/a $B q escrow list $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;e=json.load(sys.stdin).get("escrows",[]);print(max(int(x["id"]) for x in e) if e else 0)'; }
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
echo "== chain up at $(tip)"

head -c 24 /dev/urandom | base64 > $S/creds/keyring; chmod 600 $S/creds/keyring
NA=$(CREDENTIALS_DIRECTORY=$S/creds $S/bin/notary init-key --keyring-dir $S/notary-kr | sed -n 's/^Notary key "notary": \(aether1[a-z0-9]*\).*/\1/p')
[ -n "$NA" ] || fail "notary init-key printed no address"

HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc $RPC --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
for i in $(seq 1 300); do [ "$(bal $MA)" -ge 45000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
[ "$(bal $MA)" -ge 45000000 ] || fail "the miner earned too little"
for a in $BUYER $SELLER $ARB; do ok "$(tx bank send miner $a 12000000uaeth)" "funding $a"; done
ok "$(tx bank send miner $NA 3000000uaeth)" "funding the notary"
ok "$(tx bank send miner $POOR 100000uaeth)" "funding the poor account"
TRUST=$(tip)
echo "== funded; the clients will trust the header at $TRUST"
sleep 3

echo "== a payment, and one that fails"
MEMO=$(printf "invoice 42" | sha256sum | cut -c1-64)
PAY=$(tx bank send buyer $MERCHANT 500000uaeth --note $MEMO) || fail "the payment"; ok $PAY "the payment"
FAILED=$(tx bank send poor $MERCHANT 5000000uaeth) || fail "the failing payment never reached a block"
[ "$(code $FAILED)" != 0 ] || fail "the payment from an account without the money succeeded"
echo "   paid $PAY; failed $FAILED (code $(code $FAILED)); merchant holds $(bal $MERCHANT)"

echo "== a notarization"
CREDENTIALS_DIRECTORY=$S/creds nohup $S/bin/notary --listen 127.0.0.1:8501 --grpc localhost:9090 --chain-id $CID \
  --keyring-dir $S/notary-kr --dir $S/notary-state --public-url http://127.0.0.1:8501 --interval 2s > $S/notary.log 2>&1 &
for i in $(seq 1 30); do curl -sf localhost:8501/help >/dev/null && break; sleep 1; done
DATA=$(printf "the document" | sha256sum | cut -c1-64)
pids=()
for d in before "the document" after; do
  curl -s -m 60 -X POST -H 'Content-Type: application/json' -d "{\"hash\":\"$(printf "$d" | sha256sum | cut -c1-64)\"}" localhost:8501/ > "$S/n-$(printf "$d" | sha256sum | cut -c1-8).json" &
  pids+=($!)
done
wait "${pids[@]}"
python3 - "$S/n-$(echo $DATA | cut -c1-8).json" "$S/receipt.json" <<'PYEOF' || fail "the notary's receipt: $(tail -5 $S/notary.log)"
import json,sys
r=json.load(open(sys.argv[1])); assert r["status"]=="anchored", r
json.dump(r["receipt"],open(sys.argv[2],"w"))
print("   receipt: leaf %d of %d, anchored at %d by %s" % (r["receipt"]["index"], r["receipt"]["treeSize"], r["receipt"]["height"], r["receipt"]["txHash"]))
PYEOF
pkill -f "$S/bin/notary"

echo "== a bond, a job and three hires"
esc() { tx escrow "$@"; }
BONDTX=$(esc create $BOARD 5000000uaeth --from seller --expires-in 168h --on-expiry refund --terms "bond:$SELLER:$ARB") || fail "the bond"; ok $BONDTX "the bond"
BOND=$(lastid $SELLER)
SPEC=$(printf "translate the README" | sha256sum | cut -c1-64)
POST=$(tx bank send buyer $BOARD 1uaeth --note job-post:$SPEC) || fail "the post"; ok $POST "the post"
JOB=$(echo $POST | tr A-F a-f | cut -c1-16)
hire() { esc create $SELLER $1 --from buyer --arbiter $ARB --expires-in 48h --on-expiry release --terms job:$JOB; }
HIRE1=$(hire 2000000uaeth) || fail "hire 1"; ok $HIRE1 "hire 1"; E1=$(lastid $BUYER)
RELEASE=$(esc release $E1 --from buyer) || fail "the release"; ok $RELEASE "the release"
HIRE2=$(hire 1500000uaeth) || fail "hire 2"; ok $HIRE2 "hire 2"; E2=$(lastid $BUYER)
before=$(bal $BUYER)
REFUND=$(esc refund $E2 --from arbiter) || fail "the arbiter's refund"; ok $REFUND "the arbiter's refund"
[ $(( $(bal $BUYER) - before )) = 3000000 ] || fail "the buyer should get the hire back and the same from the bond"
HIRE3=$(hire 1000000uaeth) || fail "hire 3"; ok $HIRE3 "hire 3"; E3=$(lastid $BUYER)
echo "   bond $BOND; job $JOB; escrows $E1 (released), $E2 (refunded by the arbiter, bond pays), $E3 (open)"
# A transaction's result is proven by the next block's header, and state by the one after it.
T=$(tip); while [ "$(tip)" -lt $((T + 3)) ]; do sleep 1; done

python3 - > $S/evidence.json <<PYEOF
import json
print(json.dumps({
  "rpc": "$RPC", "chainId": "$CID", "trustHeight": $TRUST,
  "buyer": "$BUYER", "seller": "$SELLER", "arbiter": "$ARB", "notary": "$NA",
  "payment": {"tx": "$PAY", "to": "$MERCHANT", "from": "$BUYER", "amount": "500000", "memo": "$MEMO"},
  "failed": {"tx": "$FAILED", "to": "$MERCHANT"},
  "receipt": json.load(open("$S/receipt.json")), "dataHash": "$DATA",
  "jobs": [
    {"jobId": "$JOB", "hireTx": "$HIRE1", "postTx": "$POST", "settleTx": "$RELEASE", "escrowId": "$E1", "outcome": "released-by-buyer", "settledBy": "$BUYER"},
    {"jobId": "$JOB", "hireTx": "$HIRE2", "postTx": "$POST", "settleTx": "$REFUND", "escrowId": "$E2", "outcome": "refunded-by-arbiter", "settledBy": "$ARB"},
    {"jobId": "$JOB", "hireTx": "$HIRE3", "postTx": "$POST", "escrowId": "$E3", "outcome": "open"},
  ],
  "openEscrow": "$E3", "bond": {"id": "$BOND", "uaeth": "3500000"},
}, indent=1))
PYEOF

FAIL=0
echo "--- TypeScript verified receipts against the devnet"
(cd clients/ts && npx tsc -p . && RECEIPTS_EVIDENCE=$S/evidence.json node dist/test/live/receiptsLive.js) || FAIL=1
echo "--- Python verified receipts against the devnet"
(cd clients/python && RECEIPTS_EVIDENCE=$S/evidence.json python3 tests/live_receipts.py) || FAIL=1
if [ "${KEEP:-}" = yes ]; then
  echo "The devnet keeps running (evidence in $S/evidence.json); stop it with: pkill -f \"$S/bin/\""
else
  pkill -f "$S/bin/" 2>/dev/null
fi
[ $FAIL = 0 ] && echo "PASS: verified receipts on $CID ($S)" || { echo "FAIL"; exit 1; }
