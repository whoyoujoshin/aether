#!/bin/bash
# The Arbiter's 2-of-3 check-runner quorum (arbiter/quorum.go,
# docs/JOB-CHECK-RUNNER.md "Quorum") against a real node: a one-validator
# aether-rc chain, the job board's host, three local jobcheckd, each with
# its own signing key and HMAC secret, and the arbiter asking all three
# (--no-judge: checked jobs only, the model is never called).
#
# No container runs here. Each jobcheckd is the real binary with its real
# docker backend, pointed (--docker) at a stand-in for the docker CLI that
# runs the check's script on this machine, or, told to by a file, passes
# or fails everything: that is how a runner "lies". Only for a check this
# script wrote itself. The sandbox is tested elsewhere
# (AETHER_DOCKER_TESTS=1 go test ./jobcheck/).
#
#   1. job A, a delivery that passes, three honest runners: released; the
#      ruling carries at least two signed verdicts, each from a different
#      runner with its own nonce, each for this job, delivery hash and
#      check hash, and each signature verifies under that runner's key
#      (checked here with openssl, not with our own code)
#   2. job B, a delivery that fails, one runner stopped: the two left
#      agree, and the buyer is refunded
#   3. job C, a delivery that passes, one runner stopped and one lying
#      ("fails"): one pass and one fail is no quorum: 503
#      check_quorum_failed, nothing stored, nothing settled. With two
#      runners stopped the free /check says so before any payment
#   4. job C again, all three up, one still lying: the two honest runners
#      decide, the seller is paid, and the ruling keeps the liar's signed
#      verdict as dissent
#   5. job D, the arbiter pinning the wrong keys for two runners: their
#      verdicts verify under no pinned key, so no quorum, nothing settled
#   6. job D, the arbiter given one runner by the one-runner flags, as
#      before this change: ruled on that runner's verdict
#   7. a restart: the rulings are still served
#
#   scripts/rc/check-quorum.sh
#
# Uses ports 26656-26658, 9090, 8404, 8502 and 8511-8513. Stop leftovers
# with: pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-check-quorum}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin $S/creds $S/fakebin
cd "$REPO"
for c in aetherd rcgenesis powminer jobboard jobcheckd; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
(cd arbiter && go build -o $S/bin/arbiter .) || { echo "FAIL build arbiter"; exit 1; }
fail() { echo "FAIL: $*"; tail -20 $S/arbiter.log 2>/dev/null; pkill -f "$S/bin/"; exit 1; }
B=$S/bin/aetherd; CID=aether-rc-quorum; PRICE=0.0001uaeth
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

txok() {
  for i in $(seq 1 30); do
    code=$(HOME=$S/a $B q tx $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;print(json.load(sys.stdin)["code"])' 2>/dev/null)
    [ -n "$code" ] && { [ "$code" = 0 ] && return 0; fail "tx $1 failed with code $code"; }
    sleep 1
  done
  fail "tx $1 never landed"
}
send() {
  local h; h=$(HOME=$S/a $B tx bank send $1 $2 $3 --note "${4:-}" $TXF 2>/dev/null | python3 -c 'import json,sys;print(json.load(sys.stdin)["txhash"])')
  [ -n "$h" ] || fail "send $1 -> $2 $3"
  txok $h; echo $h
}
escrow() {
  local h; h=$(HOME=$S/a $B tx escrow create $2 $3 --terms "$4" --on-expiry $5 --expires-in $6 --arbiter $7 --from $1 $TXF 2>/dev/null | python3 -c 'import json,sys;print(json.load(sys.stdin)["txhash"])')
  [ -n "$h" ] || fail "escrow $1 -> $2 $3 $4"
  txok $h; echo $h
}

head -c 24 /dev/urandom | base64 > $S/creds/keyring; chmod 600 $S/creds/keyring
ARB=$(CREDENTIALS_DIRECTORY=$S/creds $S/bin/arbiter init-key --keyring-dir $S/arbiter-kr | sed -n 's/^Arbiter key "arbiter": \(aether1[a-z0-9]*\).*/\1/p')
[ -n "$ARB" ] || fail "init-key printed no address"

HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
for i in $(seq 1 400); do [ "$(bal $MA)" -ge 40000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
send miner $BUYER 20000000uaeth >/dev/null
send miner $SELLER 5000000uaeth >/dev/null
send miner $ARB 2000000uaeth >/dev/null
echo "== funded: buyer $(bal $BUYER), seller $(bal $SELLER), arbiter $(bal $ARB) uaeth"
nohup $S/bin/jobboard --listen 127.0.0.1:8404 --grpc localhost:9090 --dir $S/jobs > $S/jobboard.log 2>&1 &

# The stand-in for the docker CLI (see the top of this file). The file
# named by $QUORUM_MODE says what this runner does: "real" runs the
# check's script here, "pass" and "fail" answer without looking.
cat > $S/fakebin/docker <<'DKEOF'
#!/bin/bash
case "$1" in
  pull|rm) exit 0;;
  image) echo "[\"${@: -1}\"]"; exit 0;;   # image inspect: the digest asked for
  run) ;;
  *) exit 0;;
esac
case "$(cat "$QUORUM_MODE")" in
  pass) echo "stand-in: pass"; exit 0;;
  fail) echo "stand-in: fail"; exit 1;;
esac
sleep 1   # an honest run takes longer than a lie
shift; delivery=""; script=""
while [ $# -gt 0 ]; do
  case "$1" in
    --mount) case "$2" in
        *dst=/aether/delivery*) delivery=${2#type=bind,src=}; delivery=${delivery%%,*};;
        *dst=/aether/check*) script=${2#type=bind,src=}; script=${script%%,*};;
      esac; shift 2;;
    --entrypoint) entry=$2; shift 2; shift; break;;   # then the image, then the arguments
    --rm|--read-only) shift;;
    *) shift 2;;
  esac
done
args=(); for a in "$@"; do [ "$a" = /aether/check ] && a=$script; args+=("$a"); done
AETHER_DELIVERY=$delivery exec "$entry" "${args[@]}"
DKEOF
chmod +x $S/fakebin/docker

# Three runners: each its own signing key and its own HMAC secret.
for n in 1 2 3; do
  mkdir -p $S/r$n; echo real > $S/r$n/mode
  PUB[$n]=$($S/bin/jobcheckd init-key --key-file $S/r$n/sign.key | sed -n 's/^jobcheckd public key: //p')
  [ -n "${PUB[$n]}" ] || fail "runner $n: init-key printed no public key"
  head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > $S/r$n/hmac.secret; chmod 600 $S/r$n/hmac.secret
done
start_runner() {
  QUORUM_MODE=$S/r$1/mode nohup $S/bin/jobcheckd --listen 127.0.0.1:851$1 --backend docker --docker $S/fakebin/docker \
    --secret-file $S/r$1/hmac.secret --key-file $S/r$1/sign.key >> $S/r$1/log 2>&1 &
  for i in $(seq 1 30); do curl -sf localhost:851$1/healthz >/dev/null && return; sleep 1; done
  fail "runner $1 didn't start"
}
stop_runner() { pkill -f "jobcheckd --listen 127.0.0.1:851$1"; sleep 1; }
for n in 1 2 3; do start_runner $n; done
echo "== three runners up: ${PUB[1]:0:12}… ${PUB[2]:0:12}… ${PUB[3]:0:12}…"

URLS=http://127.0.0.1:8511,http://127.0.0.1:8512,http://127.0.0.1:8513
SECRETS=$S/r1/hmac.secret,$S/r2/hmac.secret,$S/r3/hmac.secret
# start_arbiter RUNNERS SECRETS PUBKEYS
start_arbiter() {
  CREDENTIALS_DIRECTORY=$S/creds nohup $S/bin/arbiter --listen 127.0.0.1:8502 --grpc localhost:9090 --chain-id $CID \
    --keyring-dir $S/arbiter-kr --dir $S/rulings --job-board http://127.0.0.1:8404/jobs --public-url http://127.0.0.1:8502 \
    --no-judge --job-checks runner --job-check-runner "$1" --job-check-secret-file "$2" --job-check-pubkey "$3" >> $S/arbiter.log 2>&1 &
  for i in $(seq 1 30); do curl -sf localhost:8502/help >/dev/null && return; sleep 1; done
  fail "the arbiter didn't start"
}
stop_arbiter() { pkill -f "$S/bin/arbiter"; sleep 1; }
start_arbiter $URLS $SECRETS "${PUB[1]},${PUB[2]},${PUB[3]}"
curl -s localhost:8502/help | grep -q "3 isolated runners" || fail "/help doesn't say three runners decide a checked job"

# job TITLE: posts a checked job as the buyer; prints its id. Its check
# passes a delivery that is the line "answer: 42".
job() {
  python3 -c 'import json,sys
spec={"title":sys.argv[1],"description":"Deliver the line: answer: 42","budget":"1 AETH","deliverWithin":"24h",
  "check":{"image":"busybox@sha256:"+"0"*64,"command":["sh","/aether/check"],"script":"grep -qx \"answer: 42\" \"$AETHER_DELIVERY\"\n","timeoutSeconds":30}}
print(json.dumps(spec,separators=(",",":")),end="")' "$1" > $S/spec
  local sh; sh=$(sha256sum $S/spec | cut -c1-64)
  local h; h=$(send buyer $BOARD 1uaeth "job-post:$sh")
  curl -sf -X PUT --data-binary @$S/spec localhost:8404/jobs/blobs/$sh >/dev/null || fail "storing the spec"
  echo $h | cut -c1-16 | tr 'A-F' 'a-f'
}
# hired TITLE TEXT: a job posted, offered on, hired naming the arbiter and
# delivered; prints its id.
hired() {
  local id; id=$(job "$1")
  send seller $BOARD 1uaeth "job-offer:$id:1 AETH" >/dev/null
  escrow buyer $SELLER 1000000uaeth "job:$id" refund 72h $ARB >/dev/null
  printf '%s\n' "$2" > $S/work
  local wh; wh=$(sha256sum $S/work | cut -c1-64)
  send seller $BOARD 1uaeth "job-deliver:$id:$wh" >/dev/null
  curl -sf -X PUT --data-binary @$S/work localhost:8404/jobs/blobs/$wh >/dev/null || fail "storing the delivery"
  echo $id
}
rule() { curl -s -o $S/rule-$1.json -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d "{\"jobId\":\"$1\"}" localhost:8502/; }
# unruled ID: nothing is stored for the job and its escrow is untouched.
unruled() {
  [ "$(curl -s -o /dev/null -w '%{http_code}' "localhost:8502/ruling?job=$1")" = 404 ] || fail "job $1 has a ruling"
  [ "$(bal $SELLER)" = "$2" ] && [ "$(bal $BUYER)" = "$3" ] || fail "job $1: money moved without a quorum"
}
# quorum ID VERDICT VERDICTS DISSENT: the ruling's settlement on chain and
# its quorum: every signed verdict checked with openssl against the key of
# the runner it names, which must be one of the three.
quorum() {
  local txh; txh=$(python3 -c "import json;print(json.load(open('$S/rule-$1.json'))['txHash'])")
  HOME=$S/a $B q tx $txh --node tcp://localhost:26657 -o json > $S/tx-$1.json 2>/dev/null || fail "no tx $txh"
  python3 - "$S" "$1" "$2" "$3" "$4" "$ARB" "${PUB[1]}" "${PUB[2]}" "${PUB[3]}" <<'PYEOF' || fail "job $1's ruling"
import hashlib,json,subprocess,sys
S,job,want,nver,ndis,arb=sys.argv[1:7]; pinned=sys.argv[7:]
r=json.load(open(f"{S}/rule-{job}.json")); t=json.load(open(f"{S}/tx-{job}.json"))
assert t["code"]==0, t["code"]
assert hashlib.sha256(r["rulingJson"].encode()).hexdigest()==r["rulingSha256"]
ruling=json.loads(r["rulingJson"])
assert t["tx"]["body"]["memo"]=="arbiter:v1:%s:%s"%(job,r["rulingSha256"]), t["tx"]["body"]["memo"]
m=t["tx"]["body"]["messages"][0]
assert m["@type"]==("/aether.escrow.v1.MsgReleaseEscrow" if want=="release" else "/aether.escrow.v1.MsgRefundEscrow") and m["sender"]==arb, m
assert ruling["verdict"]==want and ruling["method"]=="check" and "checkAttestation" not in ruling, ruling
q=ruling["checkQuorum"]
assert q["need"]==2 and q["runners"]==pinned, q
assert len(q["verdicts"])>=int(nver) and len(q.get("dissent",[]))==int(ndis), (len(q["verdicts"]),len(q.get("dissent",[])))
def verify(s):
    v=json.loads(s["verdictJson"]); assert v==s["verdict"], "fields differ from the signed bytes"
    assert v["runner"] in pinned, "a verdict from a runner that isn't pinned"
    der=bytes.fromhex("302a300506032b6570032100"+v["runner"])
    open(S+"/v.der","wb").write(der); open(S+"/v.msg","w").write(s["verdictJson"]); open(S+"/v.sig","wb").write(bytes.fromhex(s["signature"]))
    out=subprocess.run(["openssl","pkeyutl","-verify","-pubin","-keyform","DER","-inkey",S+"/v.der","-rawin","-in",S+"/v.msg","-sigfile",S+"/v.sig"],capture_output=True,text=True)
    assert out.returncode==0, "openssl: "+out.stdout+out.stderr
    assert v["version"]=="jobcheck:v2" and v["jobId"]==job and v["deliveryHash"]==ruling["deliveryHash"] and len(v["nonce"])==32, v
    return v
vs=[verify(s) for s in q["verdicts"]]; ds=[verify(s) for s in q.get("dissent",[])]
assert all(v["passed"]==(want=="release") for v in vs) and all(v["passed"]!=(want=="release") for v in ds)
assert len({v["runner"] for v in vs+ds})==len(vs+ds) and len({v["nonce"] for v in vs+ds})==len(vs+ds), "a runner or a nonce counted twice"
assert len({v["checkHash"] for v in vs+ds})==1
print("   on chain: %s, memo %s…; %d matching signed verdicts%s, each verified with openssl; nonces %s"%(
    want,t["tx"]["body"]["memo"][:36],len(vs),", %d dissent"%len(ds) if ds else "",", ".join(v["nonce"][:8]+"…" for v in vs+ds)))
PYEOF
}

echo "== posting four checked jobs"
A=$(hired "job A" "answer: 42")
B_=$(hired "job B" "answer: 41")
C=$(hired "job C" "answer: 42")
D=$(hired "job D" "answer: 42")

echo "== 1: job A passes, three honest runners"
s0=$(bal $SELLER)
code=$(rule $A); [ "$code" = 200 ] || fail "job A: $code $(cat $S/rule-$A.json)"
quorum $A release 2 0
[ $(( $(bal $SELLER) - s0 )) = 1000000 ] || fail "the seller wasn't paid the hire"
code=$(rule $A); [ "$code" = 409 ] && grep -q already_ruled $S/rule-$A.json || fail "asked again: $code"
echo "   seller +1 AETH; asked again: 409 already_ruled"

echo "== 2: job B fails, runner 3 stopped"
stop_runner 3
b0=$(bal $BUYER)
code=$(rule $B_); [ "$code" = 200 ] || fail "job B: $code $(cat $S/rule-$B_.json)"
quorum $B_ refund 2 0
[ $(( $(bal $BUYER) - b0 )) = 1000000 ] || fail "the buyer wasn't refunded"
echo "   buyer +1 AETH: two runners agreed without the third"

echo "== 3: job C passes, runner 3 stopped, runner 2 lying: no quorum"
echo fail > $S/r2/mode
s0=$(bal $SELLER); b0=$(bal $BUYER)
code=$(rule $C); [ "$code" = 503 ] && grep -q check_quorum_failed $S/rule-$C.json || fail "one pass and one fail: $code $(cat $S/rule-$C.json)"
unruled $C $s0 $b0
echo "   one pass, one fail: 503 check_quorum_failed, no ruling stored, no money moved"
chk=$(curl -s -w ' %{http_code}' "localhost:8502/check?job=$C")
case "$chk" in *'"method":"check"'*' 200') ;; *) fail "/check with two runners up: $chk" ;; esac
stop_runner 2
chk=$(curl -s -w ' %{http_code}' "localhost:8502/check?job=$C")
case "$chk" in *check_quorum_failed*' 503') ;; *) fail "/check with one runner up: $chk" ;; esac
code=$(rule $C); [ "$code" = 503 ] && grep -q check_quorum_failed $S/rule-$C.json || fail "one runner up: $code $(cat $S/rule-$C.json)"
unruled $C $s0 $b0
echo "   one runner up: /check (free) and a ruling both say check_quorum_failed"

echo "== 4: job C again, all three up, runner 2 still lying"
start_runner 2; start_runner 3
code=$(rule $C); [ "$code" = 200 ] || fail "job C: $code $(cat $S/rule-$C.json)"
quorum $C release 2 1
[ $(( $(bal $SELLER) - s0 )) = 1000000 ] || fail "the seller wasn't paid the hire"
python3 -c "
import json;q=json.loads(json.load(open('$S/rule-$C.json'))['rulingJson'])['checkQuorum']
assert q['dissent'][0]['verdict']['runner']=='${PUB[2]}', 'the dissent is not runner 2'" || fail "job C's dissent"
echo "   seller +1 AETH: two honest runners outvoted the liar, whose signed verdict is kept as dissent"
echo real > $S/r2/mode

echo "== 5: job D, the arbiter pinning the wrong keys for runners 2 and 3"
stop_arbiter
start_arbiter $URLS $SECRETS "${PUB[1]},${PUB[3]},${PUB[2]}"
s0=$(bal $SELLER); b0=$(bal $BUYER)
code=$(rule $D); [ "$code" = 503 ] && grep -q check_quorum_failed $S/rule-$D.json || fail "wrong keys: $code $(cat $S/rule-$D.json)"
unruled $D $s0 $b0
echo "   two verdicts signed by keys that aren't pinned for their runners: 503 check_quorum_failed, nothing settled"

echo "== 6: job D, one runner by the one-runner flags"
stop_arbiter
start_arbiter http://127.0.0.1:8511 $S/r1/hmac.secret "${PUB[1]}"
code=$(rule $D); [ "$code" = 200 ] || fail "job D with one runner: $code $(cat $S/rule-$D.json)"
python3 -c "
import json;r=json.loads(json.load(open('$S/rule-$D.json'))['rulingJson'])
a=r['checkAttestation']['verdict']
assert r['verdict']=='release' and 'checkQuorum' not in r and a['runner']=='${PUB[1]}' and a['version']=='jobcheck:v2' and len(a['nonce'])==32, r" || fail "job D's ruling"
[ $(( $(bal $SELLER) - s0 )) = 1000000 ] || fail "the seller wasn't paid the hire"
echo "   released on runner 1's signed verdict (checkAttestation), bound to the request by its nonce"

echo "== 7: a restart"
stop_arbiter
start_arbiter $URLS $SECRETS "${PUB[1]},${PUB[2]},${PUB[3]}"
for j in $A $B_ $C $D; do
  curl -s "localhost:8502/ruling?job=$j" | python3 -c 'import hashlib,json,sys;r=json.load(sys.stdin);assert r["status"]=="settled" and hashlib.sha256(r["rulingJson"].encode()).hexdigest()==r["rulingSha256"],r' || fail "ruling $j after the restart"
done
echo "   4 rulings served, each hashing to its memo"
pkill -f "$S/bin/"
echo "PASS: check-runner quorum on $CID ($S)"
