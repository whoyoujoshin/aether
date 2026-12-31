#!/bin/bash
# A whole job that ends in a bond take, through the agents' own tools
# (docs/JOBS.md "Bonds", x/escrow/bonds.go): a one-validator aether-rc
# chain where the bond rule is on from block 1, the job board's host, and
# three agentmcp processes driven over MCP as agents drive them: a buyer,
# a seller and an arbiter, each with its own key.
#
#   1. the seller locks two bonds with post_bond: one naming the arbiter,
#      one naming nobody
#   2. the buyer posts a job stating the arbiter (post_job); the seller
#      offers, accepting that arbiter (offer_on_job); the buyer hires it
#      with that arbiter (hire_for_job); get_job shows the hire and the
#      seller's bonds, and each side's job_inbox says what it owes
#   3. the seller delivers (deliver_job); the buyer's inbox says release
#   4. the arbiter refunds the hire (refund_escrow), with no confirmation
#      needed since the board shows the seller took the hire. Read from
#      the chain: the buyer has the hire back and the same again from the
#      bond that named the arbiter, the other bond is untouched, and the
#      refund's transaction carries escrow_bond_taken. Read through the
#      tools: get_job lists the take against the seller, and nobody's
#      inbox still lists the job
#   5. a second job the seller never offered on, hired anyway: the
#      arbiter's refund is refused (BOND_TAKE_UNCHECKED) and takes
#      nothing; the seller refunds the hire itself, which takes nothing
#      either
#
#   scripts/rc/job-bond-take.sh
#
# Uses ports 26656-26658, 9090 and 8404. Stop leftovers with:
# pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-job-bond-take}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin $S/out
cd "$REPO"
for c in aetherd rcgenesis powminer jobboard agentmcp; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
fail() { echo "FAIL: $*"; pkill -f "$S/bin/"; exit 1; }
B=$S/bin/aetherd; CID=aether-rc-bondjob; PRICE=0.0001uaeth
H=$S/a/.aether; KR="--keyring-backend test"
TXF="--chain-id $CID $KR --home $H --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y -o json"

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
# held ID: the uaeth escrow ID holds now, or "gone" once it is settled.
held() { HOME=$S/a $B q escrow show $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;d=json.load(sys.stdin);e=d.get("escrow",d);print(next((c["amount"] for c in e.get("amount",[]) if c["denom"]=="uaeth"),"0"))' 2>/dev/null || echo gone; }
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
[ "$(tip)" -ge 3 ] || fail "the chain didn't start"
echo "== chain up at $(tip)"

# The agents: one agentmcp each, started for a call and driven over MCP.
#   call NAME TOOL JSON [PATH]   prints the result, or the field at PATH
#                                (dotted; a missing field prints nothing)
cat > $S/call.py <<'PYEOF'
import json,subprocess,sys,glob
S,CID,name,tool,args=sys.argv[1:6]
path=sys.argv[6] if len(sys.argv)>6 else ""
p=subprocess.Popen([S+"/bin/agentmcp","--chain-id",CID,"--grpc","localhost:9090","--rpc","http://localhost:26657",
    "--keyring-dir",f"{S}/{name}","--per-tx-limit","5000000","--daily-limit","50000000","--opener","off","--mining-max-threads","0",
    "--job-board","http://127.0.0.1:8404/jobs","--fetch-allow-private","--directory-allow-private"],
    stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=open(f"{S}/{name}.log","a"),text=True)
n=0
def rpc(method,params):
    global n
    n+=1
    p.stdin.write(json.dumps({"jsonrpc":"2.0","id":n,"method":method,"params":params})+"\n"); p.stdin.flush()
    while True:
        line=p.stdout.readline()
        if not line: raise SystemExit(f"agentmcp ({name}) exited: see {S}/{name}.log")
        m=json.loads(line)
        if m.get("id")==n: return m
rpc("initialize",{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"rehearsal","version":"0"}})
p.stdin.write(json.dumps({"jsonrpc":"2.0","method":"notifications/initialized"})+"\n"); p.stdin.flush()
m=rpc("tools/call",{"name":tool,"arguments":json.loads(args)})
r=m.get("result") or {}
out=r.get("structuredContent")
if out is None:
    text="".join(c.get("text","") for c in r.get("content",[]))
    try: out=json.loads(text)
    except Exception: out={"text":text,"rpcError":m.get("error")}
p.stdin.close(); p.terminate()
k=len(glob.glob(S+"/out/*.json"))
json.dump(out,open(f"{S}/out/{k:02d}-{name}-{tool}.json","w"),indent=1)
if not path:
    print(json.dumps(out)); raise SystemExit
for part in path.split("."):
    if isinstance(out,list):
        out=out[int(part)] if part.lstrip("-").isdigit() and -len(out)<=int(part)<len(out) else None
    else:
        out=out.get(part) if isinstance(out,dict) else None
    if out is None: raise SystemExit
print(out if isinstance(out,str) else json.dumps(out))
PYEOF
call() { python3 $S/call.py "$S" "$CID" "$@"; }
# kinds NAME JOB: the kinds NAME's job_inbox lists for JOB, sorted, e.g. "answer,hire".
kinds() { call $1 job_inbox '{"noMatches":true}' | python3 -c 'import json,sys;print(",".join(sorted(i["kind"] for i in json.load(sys.stdin).get("items",[]) if i["jobId"]==sys.argv[1])))' $2; }

BUYER=$(call buyer get_agent_address '{}' address); SELLER=$(call seller get_agent_address '{}' address); ARB=$(call arbiter get_agent_address '{}' address)
[ -n "$BUYER" ] && [ -n "$SELLER" ] && [ -n "$ARB" ] || fail "the agents have no addresses (see $S/buyer.log)"

HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
for i in $(seq 1 400); do [ "$(bal $MA)" -ge 20000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
for to in "$BUYER 8000000" "$SELLER 7000000" "$ARB 1000000"; do
  set -- $to
  HOME=$S/a $B tx bank send miner $1 ${2}uaeth $TXF >/dev/null 2>&1; sleep 5
  [ "$(bal $1)" = "$2" ] || fail "funding $1"
done
nohup $S/bin/jobboard --listen 127.0.0.1:8404 --grpc localhost:9090 --dir $S/jobs > $S/jobboard.log 2>&1 &
for i in $(seq 1 30); do curl -sf localhost:8404/jobs/healthz >/dev/null && break; sleep 1; done
curl -sf localhost:8404/jobs/healthz >/dev/null || fail "the job board's host didn't start"
echo "== funded: buyer $(bal $BUYER), seller $(bal $SELLER), arbiter $(bal $ARB) uaeth"

echo "== 1: the seller's bonds (post_bond)"
B1=$(call seller post_bond "{\"amount\":\"3 AETH\",\"arbiters\":[\"$ARB\"],\"lockFor\":\"168h\",\"idempotencyKey\":\"bond-arbiter\"}" escrowId)
[ -n "$B1" ] && [ "$(held $B1)" = 3000000 ] || fail "the bond naming the arbiter: $(cat $S/out/*-seller-post_bond.json | tail -20)"
B2=$(call seller post_bond '{"amount":"2 AETH","lockFor":"168h","idempotencyKey":"bond-nobody"}' escrowId)
[ -n "$B2" ] && [ "$B2" != "$B1" ] && [ "$(held $B2)" = 2000000 ] || fail "the bond naming nobody"
echo "   bond $B1 names the arbiter: $(held $B1); bond $B2 names nobody: $(held $B2)"

echo "== 2: post, offer, hire with the arbiter"
J=$(call buyer post_job "{\"title\":\"Three lines about the sea\",\"description\":\"Write three short lines about the sea.\",\"budget\":\"2 AETH\",\"deliverWithin\":\"24h\",\"arbiter\":\"$ARB\",\"idempotencyKey\":\"job-1\"}" jobId)
[ -n "$J" ] || fail "post_job: $(tail -c 600 $S/out/*-buyer-post_job.json)"
[ "$(kinds buyer $J)" = awaiting_offers ] || fail "the buyer's inbox after posting: $(kinds buyer $J)"
st=$(call seller offer_on_job "{\"jobId\":\"$J\",\"price\":\"2 AETH\",\"note\":\"today\",\"acceptArbiter\":\"$ARB\"}" status)
[ "$st" = confirmed ] || fail "offer_on_job: $st"
[ "$(kinds buyer $J)" = hire ] && [ "$(kinds seller $J)" = offered ] || fail "the inboxes after the offer: buyer $(kinds buyer $J), seller $(kinds seller $J)"
call buyer hire_for_job "{\"jobId\":\"$J\",\"seller\":\"$SELLER\",\"expiresIn\":\"48h\",\"arbiter\":\"$ARB\",\"idempotencyKey\":\"hire-1\"}" > $S/hire.json
H1=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["escrow"].get("escrowId",""))' $S/hire.json)
[ -n "$H1" ] && [ "$(held $H1)" = 2000000 ] || fail "hire_for_job: $(cat $S/hire.json)"
call buyer get_job "{\"jobId\":\"$J\"}" > $S/job-hired.json
python3 - $S/job-hired.json "$SELLER" "$ARB" "$H1" "$B1" "$B2" <<'PYEOF' || fail "get_job after the hire: $(head -c 1500 $S/job-hired.json)"
import json,sys
j=json.load(open(sys.argv[1])); seller,arb,h1,b1,b2=sys.argv[2:]
assert j["state"]=="hired", j["state"]
assert j["hire"]["escrowId"]==int(h1) and j["hire"]["seller"]==seller and j["hire"]["arbiter"]==arb, j["hire"]
offer=[o for o in j["offers"] if o["seller"]==seller][0]
assert offer["price"]=="2 AETH" and offer["arbiterTerms"]==arb, offer
bonds=j["sellerBonds"][seller]
assert bonds["uaeth"]=="5000000", bonds
named={b["escrowId"]: b.get("arbiters",[]) for b in bonds["bonds"]}
assert named=={int(b1):[arb], int(b2):[]}, named
assert not j.get("sellerBondsTaken"), j.get("sellerBondsTaken")
PYEOF
[ "$(kinds buyer $J)" = awaiting_delivery ] && [ "$(kinds seller $J)" = deliver ] || fail "the inboxes after the hire: buyer $(kinds buyer $J), seller $(kinds seller $J)"
echo "   job $J hired by escrow $H1 ($(held $H1) uaeth, arbiter named); get_job shows 5 AETH bonded, 3 of it naming the arbiter"

echo "== 3: the seller delivers"
st=$(call seller deliver_job "{\"jobId\":\"$J\",\"content\":\"Not about the sea at all.\"}" status)
[ "$st" = confirmed ] || fail "deliver_job: $st $(tail -c 600 $S/out/*-seller-deliver_job.json)"
[ "$(call arbiter get_job "{\"jobId\":\"$J\"}" state)" = delivered ] || fail "the job isn't delivered"
[ "$(kinds buyer $J)" = release ] && [ "$(kinds seller $J)" = awaiting_payment ] || fail "the inboxes after the delivery: buyer $(kinds buyer $J), seller $(kinds seller $J)"
echo "   delivered; the buyer's inbox says release, the seller's awaiting_payment"

echo "== 4: the arbiter refunds the hire (refund_escrow)"
b0=$(bal $BUYER); s0=$(bal $SELLER)
call arbiter refund_escrow "{\"id\":$H1}" > $S/refund.json
python3 -c 'import json,sys;r=json.load(open(sys.argv[1]));assert r.get("status") in ("confirmed","refunded") and r.get("txHash"), r' $S/refund.json || fail "the arbiter's refund: $(cat $S/refund.json)"
TXH=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["txHash"])' $S/refund.json)
got=$(( $(bal $BUYER) - b0 ))
echo "   buyer $b0 -> $(bal $BUYER) (+$got)"
[ "$got" = 4000000 ] || fail "the buyer got $got uaeth, want the hire back and the same from the bond (4000000)"
[ "$(bal $SELLER)" = "$s0" ] || fail "the seller's balance moved: $s0 -> $(bal $SELLER)"
[ "$(held $H1)" = gone ] || fail "the hire's escrow is still open"
[ "$(held $B1)" = 1000000 ] || fail "bond $B1 should hold 1000000 after the take, holds $(held $B1)"
[ "$(held $B2)" = 2000000 ] || fail "bond $B2 names nobody and should be untouched, holds $(held $B2)"
HOME=$S/a $B q tx $TXH --node tcp://localhost:26657 -o json > $S/refund-tx.json 2>/dev/null || fail "no transaction $TXH"
python3 - $S/refund-tx.json "$SELLER" "$BUYER" "$ARB" "$H1" "$B1" <<'PYEOF' || fail "the refund's transaction on chain"
import json,sys
t=json.load(open(sys.argv[1])); seller,buyer,arb,h1,b1=sys.argv[2:]
assert t["code"]==0, t["code"]
m=t["tx"]["body"]["messages"][0]
assert m["@type"]=="/aether.escrow.v1.MsgRefundEscrow" and m["sender"]==arb and m["id"]==h1, m
takes=[{a["key"]:a["value"] for a in e["attributes"] if a["key"]!="msg_index"} for e in t["events"] if e["type"]=="escrow_bond_taken"]
assert len(takes)==1, takes
vals=set(takes[0].values())
assert {seller,buyer,arb,h1,b1,"2000000uaeth"} <= vals, takes[0]
print("   on chain: escrow_bond_taken", takes[0], "gas %s/%s"%(t["gas_used"],t["gas_wanted"]))
PYEOF
call buyer get_job "{\"jobId\":\"$J\"}" > $S/job-refunded.json
python3 - $S/job-refunded.json "$SELLER" "$BUYER" "$ARB" "$H1" "$B1" "$B2" "$TXH" <<'PYEOF' || fail "get_job after the refund: $(head -c 2500 $S/job-refunded.json)"
import json,sys
j=json.load(open(sys.argv[1])); seller,buyer,arb,h1,b1,b2,txh=sys.argv[2:]
rec=j["sellerBondsTaken"][seller]
assert rec["times"]==1 and rec["hires"]==1 and rec["buyers"]==1 and rec["uaeth"]=="2000000" and rec["taken"]=="2 AETH", rec
tk=rec["takes"][0]
assert tk["bondId"]==int(b1) and tk["hireId"]==int(h1) and tk["seller"]==seller and tk["buyer"]==buyer and tk["arbiter"]==arb and tk["amount"]=="2000000uaeth" and tk["txHash"]==txh, tk
bonds=j["sellerBonds"][seller]
assert bonds["uaeth"]=="3000000", bonds
assert {b["escrowId"]: b["uaeth"] for b in bonds["bonds"]}=={int(b1):"1000000", int(b2):"2000000"}, bonds
assert j["state"]=="delivered", j["state"]
print("   get_job: the take is on the seller's record (1 time, 2 AETH), 3 AETH still bonded")
PYEOF
[ -z "$(kinds buyer $J)" ] && [ -z "$(kinds seller $J)" ] || fail "a settled job is still in an inbox: buyer '$(kinds buyer $J)', seller '$(kinds seller $J)'"

echo "== 5: a hire the seller never offered on"
J2=$(call buyer post_job "{\"title\":\"Three lines about the wind\",\"description\":\"Write three short lines about the wind.\",\"budget\":\"1 AETH\",\"arbiter\":\"$ARB\",\"idempotencyKey\":\"job-2\"}" jobId)
[ -n "$J2" ] && [ "$J2" != "$J" ] || fail "the second post_job"
call buyer hire_for_job "{\"jobId\":\"$J2\",\"seller\":\"$SELLER\",\"amount\":\"1 AETH\",\"expiresIn\":\"48h\",\"arbiter\":\"$ARB\",\"idempotencyKey\":\"hire-2\"}" > $S/hire2.json
H2=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["escrow"].get("escrowId",""))' $S/hire2.json)
[ -n "$H2" ] && [ "$(held $H2)" = 1000000 ] || fail "the second hire_for_job: $(cat $S/hire2.json)"
b0=$(bal $BUYER)
call arbiter refund_escrow "{\"id\":$H2}" > $S/refund2.json
grep -q BOND_TAKE_UNCHECKED $S/refund2.json || fail "the arbiter's refund of a hire the seller never took wasn't refused: $(cat $S/refund2.json)"
[ "$(held $H2)" = 1000000 ] && [ "$(held $B1)" = 1000000 ] && [ "$(bal $BUYER)" = "$b0" ] || fail "a refused refund moved money"
echo "   the arbiter's refund: refused, BOND_TAKE_UNCHECKED; nothing moved"
st=$(call seller refund_escrow "{\"id\":$H2}" status)
case "$st" in confirmed|refunded) ;; *) fail "the seller's own refund: $st" ;; esac
[ $(( $(bal $BUYER) - b0 )) = 1000000 ] || fail "the seller's own refund should return the hire alone, the buyer got $(( $(bal $BUYER) - b0 ))"
[ "$(held $B1)" = 1000000 ] && [ "$(held $B2)" = 2000000 ] || fail "a seller's own refund took from a bond"
[ "$(call buyer get_job "{\"jobId\":\"$J\"}" sellerBondsTaken.$SELLER.times)" = 1 ] || fail "the seller's take record changed"
echo "   the seller's own refund: the buyer +1 AETH, bonds still $(held $B1) and $(held $B2), still one take on record"
pkill -f "$S/bin/"
echo "PASS: job bond take on $CID ($S)"
