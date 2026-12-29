#!/bin/bash
# The Aether Arbiter (arbiter/, docs/ARBITER.md) against a real node: a
# one-validator aether-rc chain, the job board's host, the arbiter's key
# made by `arbiter init-key` in an encrypted keyring, the paywall in front
# of it as on Tokyo, and a stand-in for the Claude API whose verdict the
# script sets (the real model is never called).
#
#   1. through the paywall: /help free, an unpaid ruling 402
#   2. job A, judged "release": the free /check (through the paywall) says
#      the model would decide it without asking it; then the seller is paid,
#      and the release's memo names the sha256 of the ruling the arbiter
#      serves; asked again: 409
#   3. job B, judged "refund", whose seller has a bond naming the arbiter:
#      the buyer gets the hire back and the hire's amount from the bond
#   4. job C, nothing delivered: turned down before its deliverWithin
#      (1m), refunded after it, without asking the model
#   5. job D, hired above the seller's offer: turned down (hire_unchecked),
#      by /check too
#   6. a restart: the rulings are still served
#
#   scripts/rc/arbiter.sh
#
# Uses ports 26656-26658, 9090, 8404, 8502, 8517 and 8599. Stop leftovers
# with: pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-arbiter}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin $S/creds
cd "$REPO"
for c in aetherd rcgenesis powminer paywall jobboard; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
(cd arbiter && go build -o $S/bin/arbiter .) || { echo "FAIL build arbiter"; exit 1; }
fail() { echo "FAIL: $*"; tail -20 $S/arbiter.log 2>/dev/null; pkill -f "$S/bin/"; exit 1; }
B=$S/bin/aetherd; CID=aether-rc-arbiter; PRICE=0.0001uaeth
H=$S/a/.aether; KR="--keyring-backend test"
TXF="--chain-id $CID $KR --home $H --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y -o json"
BOARD=aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl

HOME=$S/a $B init founder --chain-id $CID --home $H >/dev/null 2>&1
for k in miner buyer seller; do HOME=$S/a $B keys add $k $KR --home $H >/dev/null 2>&1; done
addr() { HOME=$S/a $B keys show $1 -a $KR --home $H; }
MA=$(addr miner); BUYER=$(addr buyer); SELLER=$(addr seller)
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

# txok HASH: waits for a transaction's block and fails unless it succeeded.
txok() {
  for i in $(seq 1 30); do
    code=$(HOME=$S/a $B q tx $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;print(json.load(sys.stdin)["code"])' 2>/dev/null)
    [ -n "$code" ] && { [ "$code" = 0 ] && return 0; fail "tx $1 failed with code $code"; }
    sleep 1
  done
  fail "tx $1 never landed"
}
# send FROM TO AMOUNT [MEMO]: a bank send, waited for; prints its hash.
send() {
  local h; h=$(HOME=$S/a $B tx bank send $1 $2 $3 --note "${4:-}" $TXF 2>/dev/null | python3 -c 'import json,sys;print(json.load(sys.stdin)["txhash"])')
  [ -n "$h" ] || fail "send $1 -> $2 $3"
  txok $h; echo $h
}
# escrow FROM PAYEE AMOUNT TERMS ON_EXPIRY EXPIRES [ARBITER]: prints its hash.
escrow() {
  local arb=""; [ -n "${7:-}" ] && arb="--arbiter $7"
  local h; h=$(HOME=$S/a $B tx escrow create $2 $3 --terms "$4" --on-expiry $5 --expires-in $6 $arb --from $1 $TXF 2>/dev/null | python3 -c 'import json,sys;print(json.load(sys.stdin)["txhash"])')
  [ -n "$h" ] || fail "escrow $1 -> $2 $3 $4"
  txok $h; echo $h
}

head -c 24 /dev/urandom | base64 > $S/creds/keyring; chmod 600 $S/creds/keyring
ARB=$(CREDENTIALS_DIRECTORY=$S/creds $S/bin/arbiter init-key --keyring-dir $S/arbiter-kr | sed -n 's/^Arbiter key "arbiter": \(aether1[a-z0-9]*\).*/\1/p')
[ -n "$ARB" ] || fail "init-key printed no address"
echo "== arbiter key $ARB"

HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
for i in $(seq 1 400); do [ "$(bal $MA)" -ge 40000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
send miner $BUYER 20000000uaeth >/dev/null
send miner $SELLER 5000000uaeth >/dev/null
send miner $ARB 2000000uaeth >/dev/null
echo "== funded: buyer $(bal $BUYER), seller $(bal $SELLER), arbiter $(bal $ARB) uaeth"

nohup $S/bin/jobboard --listen 127.0.0.1:8404 --grpc localhost:9090 --dir $S/jobs > $S/jobboard.log 2>&1 &
# The stand-in for the Claude API: its verdict is whatever $S/verdict says.
echo release > $S/verdict
cat > $S/stub.py <<'PYEOF'
import json,sys,http.server
S=sys.argv[1]
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body=json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        open(S+"/model-requests","a").write(json.dumps(body)+"\n")
        v=open(S+"/verdict").read().strip()
        text=json.dumps({"findings":[{"requirement":"the work the spec asks for","met":v=="release","note":"stand-in"}],"verdict":v,"reasons":"Stand-in ruling: "+v+"."})
        out=json.dumps({"id":"msg_stub","type":"message","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn",
            "content":[{"type":"text","text":text}],"usage":{"input_tokens":1000,"output_tokens":200}}).encode()
        self.send_response(200); self.send_header("Content-Type","application/json"); self.send_header("Content-Length",str(len(out))); self.end_headers(); self.wfile.write(out)
    def log_message(self,*a): pass
http.server.HTTPServer(("127.0.0.1",8599),H).serve_forever()
PYEOF
python3 $S/stub.py $S > $S/stub.log 2>&1 &

start_arbiter() {
  CREDENTIALS_DIRECTORY=$S/creds ANTHROPIC_API_KEY=stand-in nohup $S/bin/arbiter --listen 127.0.0.1:8502 --grpc localhost:9090 --chain-id $CID \
    --keyring-dir $S/arbiter-kr --dir $S/rulings --job-board http://127.0.0.1:8404/jobs --public-url http://127.0.0.1:8517 \
    --model-base-url http://127.0.0.1:8599 --min-deliver-within 1m >> $S/arbiter.log 2>&1 &
  for i in $(seq 1 30); do curl -sf localhost:8502/help >/dev/null && return; sleep 1; done
  fail "the arbiter didn't start"
}
start_arbiter
nohup $S/bin/paywall --listen 127.0.0.1:8517 --upstream http://127.0.0.1:8502 --pay-to $MA --price "0.01 AETH" \
  --grpc localhost:9090 --chain-id $CID --name "Aether Arbiter" --free /help,/check,/ruling,/rulings --settlement-claims $S/claims > $S/paywall.log 2>&1 &
for i in $(seq 1 30); do curl -sf localhost:8517/help >/dev/null && curl -sf localhost:8404/jobs/healthz >/dev/null && break; sleep 1; done

# job TITLE WITHIN: posts a job as the buyer; prints its id.
job() {
  python3 -c 'import json,sys;print(json.dumps({"title":sys.argv[1],"description":"Write three short lines about "+sys.argv[1]+".","budget":"1 AETH","deliverWithin":sys.argv[2]},separators=(",",":")),end="")' "$1" "$2" > $S/spec
  local sh; sh=$(sha256sum $S/spec | cut -c1-64)
  local h; h=$(send buyer $BOARD 1uaeth "job-post:$sh")
  curl -sf -X PUT --data-binary @$S/spec localhost:8404/jobs/blobs/$sh >/dev/null || fail "storing the spec"
  echo $h | cut -c1-16 | tr 'A-F' 'a-f'
}
# deliver ID TEXT: the seller delivers.
deliver() {
  printf '%s' "$2" > $S/work
  local wh; wh=$(sha256sum $S/work | cut -c1-64)
  send seller $BOARD 1uaeth "job-deliver:$1:$wh" >/dev/null
  curl -sf -X PUT --data-binary @$S/work localhost:8404/jobs/blobs/$wh >/dev/null || fail "storing the delivery"
}
# rule ID: asks the arbiter directly (the paywall is checked in part 1).
rule() { curl -s -o $S/rule-$1.json -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d "{\"jobId\":\"$1\"}" localhost:8502/; }
# onchain ID: checks the ruling's settlement on chain: success, the memo
# names sha256(rulingJson), and the message settles the ruling's escrow.
onchain() {
  local txh; txh=$(python3 -c "import json;print(json.load(open('$S/rule-$1.json'))['txHash'])")
  HOME=$S/a $B q tx $txh --node tcp://localhost:26657 -o json > $S/tx-$1.json 2>/dev/null || fail "no tx $txh"
  python3 - "$S/rule-$1.json" "$S/tx-$1.json" "$ARB" "$2" <<'PYEOF' || fail "job $1's settlement on chain"
import hashlib,json,sys
r=json.load(open(sys.argv[1])); t=json.load(open(sys.argv[2])); arb=sys.argv[3]; want=sys.argv[4]
assert t["code"]==0, t["code"]
assert hashlib.sha256(r["rulingJson"].encode()).hexdigest()==r["rulingSha256"]
ruling=json.loads(r["rulingJson"])
assert t["tx"]["body"]["memo"]=="arbiter:v1:%s:%s"%(ruling["jobId"],r["rulingSha256"]), t["tx"]["body"]["memo"]
m=t["tx"]["body"]["messages"][0]
assert m["@type"]==("/aether.escrow.v1.MsgReleaseEscrow" if want=="release" else "/aether.escrow.v1.MsgRefundEscrow"), m
assert m["sender"]==arb and int(m["id"])==ruling["escrowId"], m
assert ruling["verdict"]==want, ruling
print("   on chain: %s of escrow %s, memo %s…, gas %s/%s"%(want,m["id"],t["tx"]["body"]["memo"][:40],t["gas_used"],t["gas_wanted"]))
PYEOF
}

echo "== 1: through the paywall"
[ "$(curl -s -o /dev/null -w '%{http_code}' localhost:8517/help)" = 200 ] || fail "/help through the paywall"
paid=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"jobId":"0123456789abcdef"}' localhost:8517/)
[ "$paid" = 402 ] || fail "an unpaid ruling answered $paid"
echo "   /help 200, unpaid ruling 402"

echo "== 2: job A, judged release"
A=$(job "the sea" 24h)
send seller $BOARD 1uaeth "job-offer:$A:1 AETH:on it" >/dev/null
escrow buyer $SELLER 1000000uaeth "job:$A" refund 72h $ARB >/dev/null
deliver $A "The sea is wide. The sea is deep. The sea is blue."
touch $S/model-requests; calls=$(wc -l < $S/model-requests)
chk=$(curl -s -w ' %{http_code}' "localhost:8517/check?job=$A")
case "$chk" in *'"method":"model"'*' 200') ;; *) fail "job A's /check through the paywall: $chk" ;; esac
[ "$(wc -l < $S/model-requests)" = "$calls" ] || fail "/check asked the model"
echo "   /check (free, through the paywall): 200, method model, the model not asked"
s0=$(bal $SELLER)
code=$(rule $A); [ "$code" = 200 ] || fail "job A: $code $(cat $S/rule-$A.json)"
onchain $A release
[ $(( $(bal $SELLER) - s0 )) = 1000000 ] || fail "the seller wasn't paid the hire"
grep -q '\\"delivery\\": \\"The sea is wide' $S/model-requests || fail "the model wasn't sent the delivery as JSON"
code=$(rule $A); [ "$code" = 409 ] && grep -q already_ruled $S/rule-$A.json || fail "asked again: $code"
echo "   seller +1 AETH; asked again: 409 already_ruled"

echo "== 3: job B, judged refund, the seller bonded naming the arbiter"
escrow seller $BOARD 2000000uaeth "bond:$SELLER:$ARB" refund 200h >/dev/null
B_=$(job "the hills" 24h)
send seller $BOARD 1uaeth "job-offer:$B_:1 AETH" >/dev/null
escrow buyer $SELLER 1000000uaeth "job:$B_" release 72h $ARB >/dev/null
deliver $B_ "Not about hills at all."
echo refund > $S/verdict
b0=$(bal $BUYER)
code=$(rule $B_); [ "$code" = 200 ] || fail "job B: $code $(cat $S/rule-$B_.json)"
onchain $B_ refund
got=$(( $(bal $BUYER) - b0 ))
[ "$got" = 2000000 ] || fail "the buyer got $got uaeth back, want the hire plus as much from the bond (2000000)"
echo "   buyer +2 AETH: the hire, and 1 AETH from the seller's bond"

echo "== 4: job C, nothing delivered (deliverWithin 1m)"
C=$(job "the wind" 1m)
send seller $BOARD 1uaeth "job-offer:$C:1 AETH" >/dev/null
escrow buyer $SELLER 1000000uaeth "job:$C" release 72h $ARB >/dev/null
calls=$(wc -l < $S/model-requests)
code=$(rule $C); [ "$code" = 409 ] && grep -q not_due $S/rule-$C.json || fail "before it was due: $code $(cat $S/rule-$C.json)"
echo "   before 1m: 409 not_due"
sleep 65
code=$(rule $C); [ "$code" = 200 ] || fail "job C after it was due: $code $(cat $S/rule-$C.json)"
onchain $C refund
grep -q '"method":"no-delivery"' <(python3 -c "import json;print(json.load(open('$S/rule-$C.json'))['rulingJson'])") || fail "job C's method"
[ "$(wc -l < $S/model-requests)" = "$calls" ] || fail "a no-delivery refund asked the model"
echo "   after 1m: refunded (no-delivery), the model not asked"

echo "== 5: job D, hired above the offer"
D=$(job "the rain" 24h)
send seller $BOARD 1uaeth "job-offer:$D:0.5 AETH" >/dev/null
escrow buyer $SELLER 1000000uaeth "job:$D" release 72h $ARB >/dev/null
deliver $D "Rain."
code=$(rule $D); [ "$code" = 409 ] && grep -q hire_unchecked $S/rule-$D.json && grep -q '"ruled":false' $S/rule-$D.json || fail "job D: $code $(cat $S/rule-$D.json)"
chk=$(curl -s -w ' %{http_code}' "localhost:8517/check?job=$D")
case "$chk" in *hire_unchecked*' 409') ;; *) fail "job D's /check: $chk" ;; esac
echo "   409 hire_unchecked, ruled false; /check says the same"

echo "== 6: a restart"
pkill -f "$S/bin/arbiter"; sleep 1
start_arbiter
for j in $A $B_ $C; do
  curl -s "localhost:8517/ruling?job=$j" | python3 -c 'import hashlib,json,sys;r=json.load(sys.stdin);assert r["status"]=="settled" and hashlib.sha256(r["rulingJson"].encode()).hexdigest()==r["rulingSha256"],r' || fail "ruling $j after the restart"
done
n=$(curl -s localhost:8517/rulings | python3 -c 'import json,sys;print(len(json.load(sys.stdin)["rulings"]))')
[ "$n" = 3 ] || fail "/rulings lists $n"
echo "   3 rulings served through the paywall (free), each hashing to its memo"
echo "   the arbiter spent $((2000000 - $(bal $ARB))) uaeth on 3 settlements"
pkill -f "$S/bin/"; pkill -f "$S/stub.py"
echo "PASS: arbiter on $CID ($S)"
