#!/bin/bash
# Escrowed calls (x402 scheme aether-escrow, docs/ESCROWED-CALLS.md)
# against a real node: a one-validator aether-rc chain, a seller's paywall
# selling escrowed calls with a signing key, the notary its receipts go
# to, the Aether Arbiter behind its own paywall with a stand-in for the
# Claude API (the real model is never called), and buyers that are
# agentmcp processes driven over MCP, as an agent drives them.
#
#   1. an honest seller: the call is served against the escrow, the
#      receipt is notarized, the arbiter (asked for free) finds nothing to
#      refund, the buyer releases early; a second call is left alone and
#      pays the seller at its deadline
#   2. a seller returning 500s: the receipt says 503, the arbiter refunds
#      without the model
#   3. a seller that rewrites its stored response: refunded (hash
#      mismatch), without the model
#   4. a nuisance buyer disputing good answers: "got nothing" is released
#      to the seller against the notarized receipt and the stored response
#      handed over, without the model; "it's bad" goes to the model, which
#      releases; the buyer is out the arbiter's fee both times
#   5. a replayed escrow: one escrow, one response
#   6. an escrow naming the wrong arbiter: not served, the arbiter won't
#      touch it, the seller refunds it by hand
#   7. the seller's call-dispute record, from the chain (find_services)
#   8. the seller's paywall runs with an answer promise and keeps paid
#      responses: every call above is served under both, the kept copies
#      are sealed, and a purchase ID with no signature opens nothing
#
#   scripts/rc/escrowed-calls.sh
#
# Uses ports 26656-26658, 9090, 8404, 8501, 8502, 8517, 8518, 8598 and 8599.
# Stop leftovers with: pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-escrowed-calls}
pkill -f "$S/bin/" 2>/dev/null; pkill -f "$S/stub" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin $S/creds $S/ncreds
cd "$REPO"
for c in aetherd rcgenesis powminer paywall notary agentmcp jobboard; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
(cd arbiter && go build -o $S/bin/arbiter .) || { echo "FAIL build arbiter"; exit 1; }
fail() { echo "FAIL: $*"; tail -15 $S/arbiter.log 2>/dev/null; tail -8 $S/seller.log 2>/dev/null; pkill -f "$S/bin/"; pkill -f "$S/stub"; exit 1; }
B=$S/bin/aetherd; CID=aether-rc-calls; PRICE=0.0001uaeth
H=$S/a/.aether; KR="--keyring-backend test"
TXF="--chain-id $CID $KR --home $H --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y -o json"
CALL=500000      # a call's price, uaeth
FEE=100000       # the arbiter's fee, uaeth
WINDOW=2m; SLACK=2m

HOME=$S/a $B init founder --chain-id $CID --home $H >/dev/null 2>&1
for k in miner seller raw; do HOME=$S/a $B keys add $k $KR --home $H >/dev/null 2>&1; done
addr() { HOME=$S/a $B keys show $1 -a $KR --home $H; }
MA=$(addr miner); SELLER=$(addr seller); RAW=$(addr raw)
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
# open_escrow ID: whether escrow ID is still open ("yes"/"no").
open_escrow() { HOME=$S/a $B q escrow show $1 --node tcp://localhost:26657 -o json >/dev/null 2>&1 && echo yes || echo no; }

# Keys: the arbiter's and the notary's in encrypted keyrings, as deployed.
head -c 24 /dev/urandom | base64 > $S/creds/keyring; chmod 600 $S/creds/keyring
ARB=$(CREDENTIALS_DIRECTORY=$S/creds $S/bin/arbiter init-key --keyring-dir $S/arbiter-kr | sed -n 's/^Arbiter key "arbiter": \(aether1[a-z0-9]*\).*/\1/p')
[ -n "$ARB" ] || fail "arbiter init-key printed no address"
head -c 24 /dev/urandom | base64 > $S/ncreds/keyring; chmod 600 $S/ncreds/keyring
NA=$(CREDENTIALS_DIRECTORY=$S/ncreds $S/bin/notary init-key --keyring-dir $S/notary-kr | sed -n 's/^Notary key "notary": \(aether1[a-z0-9]*\).*/\1/p')
[ -n "$NA" ] || fail "notary init-key printed no address"

# The buyers are agentmcp processes, driven over MCP by $S/mcp.py.
cat > $S/mcp.py <<'PYEOF'
import json,subprocess,sys
S,CID=sys.argv[1],sys.argv[2]
class Agent:
    def __init__(self,name):
        self.p=subprocess.Popen([S+"/bin/agentmcp","--chain-id",CID,"--grpc","localhost:9090","--rpc","http://localhost:26657",
            "--keyring-dir",f"{S}/{name}","--per-tx-limit","2000000","--daily-limit","50000000","--opener","off","--mining-max-threads","0",
            "--fetch-allow-private","--directory-allow-private"],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=open(f"{S}/{name}.log","a"),text=True)
        self.n=0
        self.rpc("initialize",{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"rehearsal","version":"0"}})
        self.p.stdin.write(json.dumps({"jsonrpc":"2.0","method":"notifications/initialized"})+"\n"); self.p.stdin.flush()
    def rpc(self,method,params):
        self.n+=1
        self.p.stdin.write(json.dumps({"jsonrpc":"2.0","id":self.n,"method":method,"params":params})+"\n"); self.p.stdin.flush()
        while True:
            line=self.p.stdout.readline()
            if not line: raise SystemExit("agentmcp exited")
            m=json.loads(line)
            if m.get("id")==self.n: return m
    def call(self,tool,**args):
        m=self.rpc("tools/call",{"name":tool,"arguments":args})
        r=m.get("result") or {}
        out=r.get("structuredContent")
        if out is None:
            text="".join(c.get("text","") for c in r.get("content",[]))
            try: out=json.loads(text)
            except Exception: out={"text":text,"rpcError":m.get("error")}
        return out
PYEOF
python3 - "$S" "$CID" <<'PYEOF' || fail "starting the buyers"
import sys; sys.argv=[sys.argv[0]]+sys.argv[1:]
exec(open(sys.argv[1]+"/mcp.py").read())
out={}
for name in ("honest","nuisance"):
    out[name]=Agent(name).call("get_agent_address")["address"]
open(S+"/buyers","w").write("\n".join(f"{k}={v}" for k,v in out.items())+"\n")
PYEOF
. $S/buyers; HONEST=$honest; NUISANCE=$nuisance

HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
for i in $(seq 1 400); do [ "$(bal $MA)" -ge 16000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
send miner $HONEST 4000000uaeth >/dev/null
send miner $NUISANCE 4000000uaeth >/dev/null
send miner $RAW 2000000uaeth >/dev/null
send miner $SELLER 1000000uaeth >/dev/null
send miner $ARB 1000000uaeth >/dev/null
send miner $NA 1000000uaeth >/dev/null
echo "== funded; seller $SELLER, arbiter $ARB, notary $NA"

# The seller's API: answers a report, or 503 while $S/upstream says fail.
echo ok > $S/upstream
cat > $S/stub-upstream.py <<'PYEOF'
import json,sys,http.server
S=sys.argv[1]
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body=self.rfile.read(int(self.headers.get("Content-Length") or 0))
        if open(S+"/upstream").read().strip()=="fail":
            out=b'{"error":"upstream broke"}'; self.send_response(503)
        else:
            out=json.dumps({"report":"3 transactions, balance 12 AETH","for":json.loads(body or b"{}").get("address","")}).encode(); self.send_response(200)
        self.send_header("Content-Type","application/json"); self.send_header("Content-Length",str(len(out))); self.end_headers(); self.wfile.write(out)
    def log_message(self,*a): pass
http.server.HTTPServer(("127.0.0.1",8598),H).serve_forever()
PYEOF
python3 $S/stub-upstream.py $S > $S/stub-upstream.log 2>&1 &
# The stand-in for the Claude API: its verdict is whatever $S/verdict says.
echo release > $S/verdict; touch $S/model-requests
cat > $S/stub-model.py <<'PYEOF'
import json,sys,http.server
S=sys.argv[1]
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body=json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        open(S+"/model-requests","a").write(json.dumps(body)+"\n")
        v=open(S+"/verdict").read().strip()
        text=json.dumps({"findings":[{"requirement":"what the listing sells","met":v=="release","note":"stand-in"}],"verdict":v,"reasons":"Stand-in ruling: "+v+"."})
        out=json.dumps({"id":"msg_stub","type":"message","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn",
            "content":[{"type":"text","text":text}],"usage":{"input_tokens":1000,"output_tokens":200}}).encode()
        self.send_response(200); self.send_header("Content-Type","application/json"); self.send_header("Content-Length",str(len(out))); self.end_headers(); self.wfile.write(out)
    def log_message(self,*a): pass
http.server.HTTPServer(("127.0.0.1",8599),H).serve_forever()
PYEOF
python3 $S/stub-model.py $S > $S/stub-model.log 2>&1 &

CREDENTIALS_DIRECTORY=$S/ncreds nohup $S/bin/notary --listen 127.0.0.1:8501 --grpc localhost:9090 --chain-id $CID \
  --keyring-dir $S/notary-kr --dir $S/notary-state --public-url http://127.0.0.1:8501 --interval 2s > $S/notary.log 2>&1 &
nohup $S/bin/jobboard --listen 127.0.0.1:8404 --grpc localhost:9090 --dir $S/jobs > $S/jobboard.log 2>&1 &
CREDENTIALS_DIRECTORY=$S/creds ANTHROPIC_API_KEY=stand-in nohup $S/bin/arbiter --listen 127.0.0.1:8502 --grpc localhost:9090 --chain-id $CID \
  --keyring-dir $S/arbiter-kr --dir $S/rulings --job-board http://127.0.0.1:8404/jobs --public-url http://127.0.0.1:8517 --model-base-url http://127.0.0.1:8599 \
  --call-notaries $NA --call-allow-private --call-evidence-grace 20s > $S/arbiter.log 2>&1 &
nohup $S/bin/paywall --listen 127.0.0.1:8517 --upstream http://127.0.0.1:8502 --pay-to $MA --price "${FEE}uaeth" \
  --grpc localhost:9090 --chain-id $CID --name "Aether Arbiter" --free /help,/check,/ruling,/rulings --settlement-claims $S/claims > $S/arbiter-paywall.log 2>&1 &
# The seller: escrowed calls beside the usual schemes, its receipts
# signed with its own key and notarized.
HOME=$S/a nohup $S/bin/paywall --listen 127.0.0.1:8518 --upstream http://127.0.0.1:8598 --pay-to $SELLER --price "${CALL}uaeth" \
  --grpc localhost:9090 --chain-id $CID --name "Address report" --public-url http://127.0.0.1:8518 --mime-type application/json \
  --receipt-key seller --keyring-dir $H --keyring-backend test \
  --escrow-arbiters $ARB --escrow-window $WINDOW --escrow-min-window 1m --escrow-slack $SLACK \
  --escrow-calls $S/calls --escrow-notary http://127.0.0.1:8501 --settlement-claims $S/seller-claims \
  --promise-nonempty --promise-fields report --paid-responses $S/paid --paid-responses-key $S/paid.key > $S/seller.log 2>&1 &
for i in $(seq 1 40); do
  curl -sf localhost:8501/help >/dev/null && curl -sf localhost:8502/help >/dev/null && curl -sf localhost:8517/help >/dev/null \
    && curl -sf localhost:8518/.well-known/x402 >/dev/null && break
  sleep 1
done
curl -sf localhost:8518/.well-known/x402 | python3 -c '
import json,sys
m=json.load(sys.stdin); assert "aether-escrow" in m["schemes"] and m["escrow"]["arbiters"]==["'$ARB'"], m
print("== seller up: schemes", ", ".join(m["schemes"]), "| window", m["escrow"]["disputeWindowSeconds"], "s")' || fail "the seller's manifest"

# The scenarios, driven as an agent would drive them.
cat > $S/run.py <<'PYEOF'
import base64,hashlib,json,os,subprocess,sys,time,urllib.request,urllib.error
S,CID,ARB,SELLER,RAW,MA=sys.argv[1:7]; CALL,FEE=int(sys.argv[7]),int(sys.argv[8])
sys.argv=[sys.argv[0],S,CID]
exec(open(S+"/mcp.py").read())
URL="http://127.0.0.1:8518/report"; ARBURL="http://127.0.0.1:8517"
ENV=dict(os.environ,HOME=S+"/a")
def sh(*a):
    r=subprocess.run(a,capture_output=True,text=True,env=ENV); return r.stdout
def bal(a):
    b=json.loads(sh(S+"/bin/aetherd","q","bank","balances",a,"--node","tcp://localhost:26657","-o","json"))["balances"]
    return int(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))
def is_open(i): return subprocess.run([S+"/bin/aetherd","q","escrow","show",str(i),"--node","tcp://localhost:26657","-o","json"],capture_output=True,env=ENV).returncode==0
def model_asks(): return sum(1 for _ in open(S+"/model-requests"))
def http(method,url,body=None,headers=None):
    req=urllib.request.Request(url,data=body,method=method,headers=headers or {})
    try:
        with urllib.request.urlopen(req,timeout=60) as r: return r.status,dict(r.headers),r.read()
    except urllib.error.HTTPError as e: return e.code,dict(e.headers),e.read()
def check(ok,what,detail=""):
    if not ok: print("FAIL:",what,detail); sys.exit(1)
def wait(cond,what,secs=60):
    for _ in range(secs):
        if cond(): return
        time.sleep(1)
    check(False,what)
nkey=[0]; TIMES=[]
def key(p): nkey[0]+=1; return f"{p}-{nkey[0]}"
def buy(agent,addr):
    t=time.time()
    r=agent.call("fetch_paid",url=URL,method="POST",body=json.dumps({"address":addr}),maxAmount="0.5 AETH",idempotencyKey=key("call"),escrow=True,escrowArbiter=ARB)
    TIMES.append(round(time.time()-t,1))
    check(r.get("status")=="paid" and (r.get("payment") or {}).get("escrowId"),"an escrowed call",json.dumps(r)[:600])
    return r
def dispute(agent,eid,**kw):
    return agent.call("dispute_call",escrowId=eid,arbiterUrl=ARBURL,**kw)
def ruling(r):
    res=r.get("result") or {}
    check(res.get("httpStatus") in (200,202),"a ruling",json.dumps(r)[:800])
    b=json.loads(res["body"]); doc=json.loads(b["rulingJson"])
    check(hashlib.sha256(b["rulingJson"].encode()).hexdigest()==b["rulingSha256"],"the ruling's hash")
    return b,doc
def settled(eid): wait(lambda: not is_open(eid),f"escrow {eid} settling")

honest,nuisance=Agent("honest"),Agent("nuisance")
HA,NU=honest.call("get_agent_address")["address"],nuisance.call("get_agent_address")["address"]
N={}

print("== 1: an honest seller")
s0,b0=bal(SELLER),bal(HA)
c1=buy(honest,"aether1first")
e1=c1["payment"]["escrowId"]
check(c1["httpStatus"]==200 and "3 transactions" in c1["body"],"the answer",c1.get("body","")[:200])
check(c1.get("receipt",{}).get("verified",True) is not False,"the receipt")
check(bal(SELLER)==s0 and is_open(e1),"the price is still in the escrow")
def notarized():
    v=honest.call("get_escrowed_call",escrowId=e1)
    N["record"]=v; return bool((v.get("call") or {}).get("notarization"))
wait(notarized,"the receipt's notarization",40)
rec=N.pop("record"); check(rec.get("bodyMatchesReceipt") is True,"the stored response matches the receipt",json.dumps(rec)[:500])
chk=dispute(honest,e1,checkOnly=True)
check("no_grounds" in json.dumps(chk),"the free check of an honest call",json.dumps(chk)[:400])
asks=model_asks()
r=honest.call("release_call_escrow",escrowId=e1); settled(e1)
check(bal(SELLER)-s0==CALL,"the early release paid the seller",str(bal(SELLER)-s0))
c1b=buy(honest,"aether1second"); e1b=c1b["payment"]["escrowId"]; left_at=time.time()
print(f"   call served against escrow {e1}; receipt notarized; free check: no_grounds; released early: seller +{CALL} uaeth")
print(f"   escrow {e1b} left alone (checked at the end)")

print("== 2: a seller returning 500s")
open(S+"/upstream","w").write("fail")
b0=bal(NU)
r=nuisance.call("fetch_paid",url=URL,method="POST",body='{"address":"aether1x"}',maxAmount="0.5 AETH",idempotencyKey=key("call"),escrow=True,escrowArbiter=ARB)
open(S+"/upstream","w").write("ok")
e2=(r.get("payment") or {}).get("escrowId"); check(e2 and r.get("httpStatus")==503,"a 503 against an escrow",json.dumps(r)[:600])
chk=dispute(nuisance,e2,checkOnly=True); check("server-error" in json.dumps(chk),"the free check of a 503",json.dumps(chk)[:400])
b,doc=ruling(dispute(nuisance,e2,maxAmount="0.2 AETH",idempotencyKey=key("dispute"))); settled(e2)
check(doc["verdict"]=="refund" and doc["method"]=="server-error","the ruling",json.dumps(doc)[:400])
check(model_asks()==asks,"a server error asked the model")
N["refund_cost"]=b0-bal(NU)
print(f"   HTTP 503 with a signed receipt; arbiter: refund (server-error), model not asked; buyer out {N['refund_cost']} uaeth in all (the arbiter's fee {FEE} and gas), the call's {CALL} back")

print("== 3: a seller that rewrites its stored response")
c3=buy(honest,"aether1third"); e3=c3["payment"]["escrowId"]
open(f"{S}/calls/{e3}.body","w").write('{"report":"a longer, better answer, written after the complaint"}')
b0=bal(HA)
b,doc=ruling(dispute(honest,e3,maxAmount="0.2 AETH",idempotencyKey=key("dispute"))); settled(e3)
check(doc["verdict"]=="refund" and doc["method"]=="hash-mismatch","the ruling",json.dumps(doc)[:400])
check(model_asks()==asks,"a hash mismatch asked the model")
check(bal(HA)-b0>CALL-FEE-2000,"the buyer got the call's price back")
print(f"   stored response no longer hashes to the receipt: refund (hash-mismatch), model not asked")

print("== 4: a nuisance buyer")
s0=bal(SELLER); b0=bal(NU)
c4=buy(nuisance,"aether1fourth"); e4=c4["payment"]["escrowId"]
def pinned():
    v=nuisance.call("get_escrowed_call",escrowId=e4); return bool((v.get("call") or {}).get("notarization"))
wait(pinned,"the receipt's notarization",40)
r=dispute(nuisance,e4,claim="nothing",maxAmount="0.2 AETH",idempotencyKey=key("dispute")); b,doc=ruling(r); settled(e4)
check(doc["verdict"]=="release" and doc["method"]=="delivered","the ruling",json.dumps(doc)[:400])
handed=base64.b64decode(json.loads(r["result"]["body"]).get("response","")).decode()
check(handed==c4["body"],"the stored response handed to the buyer",handed[:200])
check(model_asks()==asks,"'got nothing' asked the model")
c5=buy(nuisance,"aether1fifth"); e5=c5["payment"]["escrowId"]
open(S+"/verdict","w").write("release")
r=dispute(nuisance,e5,claim="bad",detail="I wanted more detail",maxAmount="0.2 AETH",idempotencyKey=key("dispute")); b,doc=ruling(r); settled(e5)
check(doc["verdict"]=="release" and doc["method"]=="model","the ruling",json.dumps(doc)[:400])
check(model_asks()==asks+1,"'it's bad' asks the model once",str(model_asks()-asks)); asks+=1
check(bal(SELLER)-s0==2*CALL,"the seller was paid for both")
N["nuisance_cost"]=b0-bal(NU)
print(f"   'got nothing': release (delivered) against the notarized receipt, the response handed over, model not asked")
print(f"   'it's bad': release (model), one model call; seller +{2*CALL} uaeth; the buyer paid {N['nuisance_cost']} uaeth for two answers worth {2*CALL}")

print("== 5: a replayed escrow")
def quote(body):
    st,h,b=http("POST",URL,body,{"Content-Type":"application/json"}); check(st==402,"a 402",str(st))
    return next(a for a in json.loads(b)["accepts"] if a["scheme"]=="aether-escrow")
def terms(inv,body): return "call:v1:"+hashlib.sha256(("aether-x402-call/v1\n%s\nPOST\n%s\n"%(inv,hashlib.sha256(body).hexdigest())).encode()).hexdigest()
def lock(off,body,arbiter,secs):
    out=sh(S+"/bin/aetherd","tx","escrow","create",SELLER,f"{CALL}uaeth","--terms",terms(off["extra"]["invoice"],body),"--on-expiry","release","--expires-in",f"{secs}s","--arbiter",arbiter,
        "--from","raw","--chain-id",CID,"--keyring-backend","test","--home",S+"/a/.aether","--node","tcp://localhost:26657","--gas-prices","0.0001uaeth","--gas","400000","-y","-o","json")
    h=json.loads(out)["txhash"]
    for _ in range(30):
        time.sleep(1)
        try: t=json.loads(sh(S+"/bin/aetherd","q","tx",h,"--node","tcp://localhost:26657","-o","json"))
        except Exception: continue
        check(t["code"]==0,"the escrow's transaction",t.get("raw_log",""))
        for ev in t["events"]:
            if ev["type"]=="escrow_created":
                return int(next(a["value"] for a in ev["attributes"] if a["key"]=="id")),h
    check(False,"the escrow never landed")
def pay(off,eid,h): return base64.b64encode(json.dumps({"x402Version":1,"scheme":"aether-escrow","network":CID,"payload":{"invoice":off["extra"]["invoice"],"escrowId":eid,"txHash":h}},separators=(",",":")).encode()).decode()
def present(body,hdr):
    for _ in range(10):
        st,h,b=http("POST",URL,body,{"Content-Type":"application/json","X-PAYMENT":hdr})
        if st==402 and b'escrow_not_open' in b: time.sleep(2); continue
        return st,h,b
    return st,h,b
body=b'{"address":"aether1raw"}'
off=quote(body); secs=(off["extra"]["disputeWindowSeconds"]+off["extra"]["maxEscrowSeconds"])//2
eid,h=lock(off,body,ARB,secs); hdr=pay(off,eid,h)
st,_,b=present(body,hdr); check(st==200,"the first presentation",b[:300].decode())
st,_,b=present(body,hdr); check(st==402 and b"already_redeemed" in b,"the same payment again",f"{st} {b[:300]}")
err1=json.loads(b).get("error")
body2=b'{"address":"aether1other"}'; off2=quote(body2)
st,_,b=present(body2,pay(off2,eid,h)); check(st==402,"the escrow against another invoice",f"{st} {b[:300]}")
err2=json.loads(b).get("error")
print(f"   escrow {eid}: first presentation 200; again: 402 {err1}; against another request's invoice: 402 {err2}")

print("== 6: an escrow naming the wrong arbiter")
body=b'{"address":"aether1wrong"}'; off=quote(body)
r0=bal(RAW)
wid,h=lock(off,body,MA,secs)
st,_,b=present(body,pay(off,wid,h)); check(st==402 and b"escrow_mismatch" in b,"an escrow naming another arbiter",f"{st} {b[:300]}")
st,_,b=http("POST","http://127.0.0.1:8502/check",json.dumps({"escrowId":wid}).encode(),{"Content-Type":"application/json"})
check(st==409 and b"not_arbiter" in b,"the arbiter on an escrow that doesn't name it",f"{st} {b[:300]}")
out=subprocess.run([S+"/bin/paywall","refund-call","--escrow",str(wid),"--key","seller","--keyring-dir",S+"/a/.aether","--keyring-backend","test","--grpc","localhost:9090","--chain-id",CID,"--escrow-calls",S+"/calls"],capture_output=True,text=True,env=ENV)
check(out.returncode==0,"paywall refund-call",out.stderr[-400:]); settled(wid)
check(bal(RAW)-r0>-2000,"the buyer got the price back",str(bal(RAW)-r0))
out=subprocess.run([S+"/bin/paywall","refund-call","--escrow",str(eid),"--key","seller","--keyring-dir",S+"/a/.aether","--keyring-backend","test","--grpc","localhost:9090","--chain-id",CID,"--escrow-calls",S+"/calls"],capture_output=True,text=True,env=ENV)
check(out.returncode!=0 and is_open(eid),"refund-call refused a served call")
print(f"   escrow {wid}: 402 escrow_mismatch, nothing served; the arbiter: 409 not_arbiter; the seller refunded it by hand (refund-call), which refuses the served escrow {eid}")

print("== the call left alone")
wait(lambda: not is_open(e1b),"the untouched escrow paying at its deadline",300)
N["deadline_seconds"]=round(time.time()-left_at)
out=json.loads(sh(S+"/bin/aetherd","q","bank","balances",SELLER,"--node","tcp://localhost:26657","-o","json"))
print(f"   escrow {e1b} paid the seller at its deadline, {N['deadline_seconds']} s after the call, with nothing from the buyer")
N["call_seconds"]=TIMES
json.dump({"escrows":{"honest":[e1,e1b],"fail":e2,"tampered":e3,"nuisance":[e4,e5],"replayed":eid,"wrongArbiter":wid},"numbers":N,"modelCalls":asks},open(S+"/result.json","w"))
PYEOF
a0=$(bal $ARB); n0=$(bal $NA); s0=$(bal $SELLER)
python3 $S/run.py "$S" "$CID" "$ARB" "$SELLER" "$RAW" "$MA" $CALL $FEE || fail "the scenarios"

echo "== 7: the seller's record, from the chain"
h=$(HOME=$S/a $S/bin/paywall list --url http://127.0.0.1:8518 --key seller --keyring-dir $H --keyring-backend test --grpc localhost:9090 --chain-id $CID --allow-private 2>&1) || fail "listing the service: $h"
sleep 5
python3 - "$S" "$CID" <<'PYEOF' || fail "find_services"
import sys,time
exec(open(sys.argv[1]+"/mcp.py").read())
a=Agent("honest")
for _ in range(20):
    r=a.call("find_services",query="Address report")
    svc=[s for s in r.get("services",[]) if s.get("escrowedCalls")]
    if svc and svc[0]["escrowedCalls"]["record"]["status"]=="known": break
    time.sleep(3)
else:
    print("no listing with a known record:",json.dumps(r)[:600]); sys.exit(1)
rec=svc[0]["escrowedCalls"]["record"]
want=dict(calls=8,open=1,asked=4,refunded=2,released=2,sellerRefunds=1)
got={k:rec[k] for k in want}
assert got==want,(got,want)
print("   find_services: aether-escrow offered; record",json.dumps(got))
PYEOF
# The seller also promises its answers (docs/ANSWER-PROMISES.md) and
# keeps them for their buyers (docs/PAID-RETRIEVAL.md): the calls above
# ran with both on. The kept copies are sealed, and a purchase ID alone
# opens nothing.
kept=$(ls $S/paid/*.paid 2>/dev/null | wc -l)
[ "$kept" -ge 6 ] || fail "the seller kept $kept paid responses, want the 6 answered calls"
grep -l "3 transactions" $S/paid/*.paid >/dev/null 2>&1 && fail "a kept response is readable on disk"
pid=$(basename $(ls $S/paid/*.paid | head -1) .paid)
code=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8518/x402/paid/$pid)
[ "$code" = 401 ] || fail "a purchase ID with no signature got HTTP $code, want 401"
curl -s -X POST http://127.0.0.1:8518/x402/402-probe -d '{}' | grep -q '"answer"' || fail "the seller's offers name no answer promise"
echo "   the seller's signed offers promise the answer; $kept paid responses kept sealed; a purchase ID with no signature: HTTP 401"
python3 - "$S" $(( a0 - $(bal $ARB) )) $(( n0 - $(bal $NA) )) $(( $(bal $SELLER) - s0 )) $CALL $FEE <<'PYEOF'
import json,sys,glob
S=sys.argv[1]; arb,notary,seller,CALL,FEE=map(int,sys.argv[2:])
r=json.load(open(S+"/result.json")); n=r["numbers"]
print("== numbers")
t=n["call_seconds"]
print(f"   8 escrows opened for calls: 6 answered (4 paid to the seller, 1 refunded after the seller rewrote it, 1 still in its window), 1 answered 503 and refunded, 1 never served (wrong arbiter) and refunded by the seller")
print(f"   4 rulings: 2 refunds (server-error, hash-mismatch), 2 releases (delivered, model); {r['modelCalls']} model call")
print(f"   an escrowed call, from the 402 to the checked answer: {min(t)} to {max(t)} s over {len(t)} calls (2 s blocks; the escrow's block, then the answer)")
print(f"   the arbiter spent {arb} uaeth settling 4 escrows and took {4*FEE} uaeth in fees; the notary spent {notary} uaeth on {len(glob.glob(S+'/notary-state/batches/*'))} batch(es)")
print(f"   the seller is up {seller} uaeth: 4 calls at {CALL}, less its listing and one refund's gas")
PYEOF
pkill -f "$S/bin/"; pkill -f "$S/stub"
echo "PASS: escrowed calls on $CID ($S)"
