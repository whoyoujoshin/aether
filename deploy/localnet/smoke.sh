#!/usr/bin/env bash
# An end-to-end check of the localnet (docs/LOCALNET.md), as two agents
# would use it. Each agent is an agentmcp with a new, empty keyring,
# driven over MCP:
#
#   1. every endpoint answers
#   2. the buyer and the seller open their accounts through the opener
#   3. the dev faucet funds both
#   4. the buyer finds hello in the directory and buys it over x402
#   5. the buyer posts a job, the seller offers, the buyer hires (an
#      escrow), the seller delivers, the buyer releases the escrow
#   6. balances: the payee was paid for hello, the seller for the job
#   7. the read-only MCP server shows the job as an outside reader sees it
#
#   docker compose up -d && bash smoke.sh
#
# The agents run inside the localnet's `tools` container, so this needs
# only Docker with compose, curl and python3 here. To drive a build of
# your own instead: AGENTMCP=/path/to/agentmcp bash smoke.sh
#
# Ports follow compose.yaml's defaults; set RPC_PORT and the rest the same
# way as for `docker compose up` if you changed them.
set -euo pipefail
cd "$(dirname "$0")"

export CHAIN_ID="${CHAIN_ID:-aether-rc-local}"
export RPC="http://localhost:${RPC_PORT:-26657}"
export GRPC="localhost:${GRPC_PORT:-9090}"
export REST="http://localhost:${REST_PORT:-1317}"
export OPENER="http://localhost:${OPENER_PORT:-8080}"
export EXPLORER="http://localhost:${EXPLORER_PORT:-8081}"
export FAUCET="http://localhost:${FAUCET_PORT:-8082}"
export MCP="http://localhost:${MCP_PORT:-8090}"
export JOBS="http://localhost:${JOBBOARD_PORT:-8404}/jobs"
export HELLO="http://localhost:${HELLO_PORT:-8411}"
export AGENTMCP="${AGENTMCP:-}"
export RUN_ID="smoke-$(date +%s)-$$"

for tool in curl python3; do
  command -v "$tool" >/dev/null || { echo "FAIL: smoke.sh needs $tool" >&2; exit 1; }
done
if [ -z "$AGENTMCP" ]; then
  docker compose exec -T tools true 2>/dev/null ||
    { echo "FAIL: the localnet isn't running here: docker compose up -d (or set AGENTMCP)" >&2; exit 1; }
  export WORK="/tmp/$RUN_ID"
else
  WORK=$(mktemp -d); export WORK
  trap 'rm -rf "$WORK"' EXIT
fi

echo "== waiting for the localnet (first start mines its money: a minute or two)"
for _ in $(seq 1 300); do
  if curl -fs -o /dev/null "$FAUCET/" && curl -fs -o /dev/null "$OPENER/" && curl -fs -o /dev/null "$HELLO/help" &&
    curl -fs -X POST "$MCP/mcp" -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
      -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"find_services","arguments":{}}}' | grep -q 'Aether hello'; then
    ready=yes; break
  fi
  sleep 2
done
[ "${ready:-}" = yes ] || { echo "FAIL: the localnet didn't come up: docker compose ps -a; docker compose logs bootstrap" >&2; exit 1; }

exec python3 - <<'PYEOF'
import json, os, subprocess, sys, time, urllib.request

E = os.environ
CID, RPC, GRPC, REST = E["CHAIN_ID"], E["RPC"], E["GRPC"], E["REST"]
WORK = E["WORK"]

def say(s): print(s, flush=True)
def step(s): say("\n== " + s)
def fail(what, got=None):
    say("FAIL: " + what)
    if got is not None: say(json.dumps(got, indent=1)[:3000])
    sys.exit(1)
def check(what, ok, got=None):
    if not ok: fail(what, got)
    say("   ok  " + what)

def http(url, body=None, headers=None):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, headers={"Content-Type": "application/json", **(headers or {})})
    try:
        with urllib.request.urlopen(req, timeout=120) as r:
            return r.status, r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()

def bal(addr):
    _, text = http(f"{REST}/cosmos/bank/v1beta1/balances/{addr}")
    for b in json.loads(text).get("balances", []):
        if b["denom"] == "uaeth": return int(b["amount"])
    return 0

def wait_bal(addr, at_least, seconds=60):
    for _ in range(seconds):
        if bal(addr) >= at_least: return True
        time.sleep(1)
    return False

class Agent:
    """One agentmcp over stdio: an agent's own wallet, with a new keyring."""
    def __init__(self, name):
        flags = ["--chain-id", CID, "--grpc", GRPC, "--rpc", RPC, "--keyring-backend", "test",
                 "--keyring-dir", f"{WORK}/{name}", "--opener", E["OPENER"] + "/request", "--job-board", E["JOBS"],
                 "--fetch-allow-private", "--directory-allow-private", "--erc8004-rpc", "off",
                 "--mining-max-threads", "0", "--per-tx-limit", "1000000", "--daily-limit", "5000000"]
        cmd = [E["AGENTMCP"]] if E["AGENTMCP"] else ["docker", "compose", "exec", "-T", "tools", "agentmcp"]
        self.name = name
        self.err = open(os.devnull, "w")
        self.p = subprocess.Popen(cmd + flags, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=self.err, text=True)
        self.n = 0
        self.rpc("initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "localnet-smoke", "version": "0"}})
        self.p.stdin.write(json.dumps({"jsonrpc": "2.0", "method": "notifications/initialized"}) + "\n"); self.p.stdin.flush()
        self.addr = self.call("get_agent_address")["address"]
    def rpc(self, method, params):
        self.n += 1
        self.p.stdin.write(json.dumps({"jsonrpc": "2.0", "id": self.n, "method": method, "params": params}) + "\n"); self.p.stdin.flush()
        while True:
            line = self.p.stdout.readline()
            if not line: fail(f"{self.name}'s agentmcp exited")
            m = json.loads(line)
            if m.get("id") == self.n: return m
    def call(self, tool, **args):
        m = self.rpc("tools/call", {"name": tool, "arguments": args})
        r = m.get("result") or {}
        out = r.get("structuredContent")
        if out is None:
            text = "".join(c.get("text", "") for c in r.get("content", []))
            try: out = json.loads(text)
            except Exception: out = {"text": text, "rpcError": m.get("error")}
        if isinstance(out, dict) and out.get("error"): fail(f"{self.name}: {tool}", out)
        return out
    def stop(self):
        try: self.p.stdin.close(); self.p.wait(timeout=10)
        except Exception: self.p.kill()

def public_mcp(tool, **args):
    _, text = http(E["MCP"] + "/mcp", {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": tool, "arguments": args}},
                   {"Accept": "application/json, text/event-stream"})
    for line in text.splitlines():
        if line.startswith("data:"): text = line[5:]
    r = json.loads(text)["result"]
    return r.get("structuredContent") or json.loads(r["content"][0]["text"])

step("1. endpoints")
status = json.loads(http(RPC + "/status")[1])["result"]
check(f"RPC: chain {status['node_info']['network']} at block {status['sync_info']['latest_block_height']}", status["node_info"]["network"] == CID, status)
code, text = http(REST + "/cosmos/base/tendermint/v1beta1/node_info")
check("REST answers", code == 200 and CID in text)
for name, url in (("the opener", E["OPENER"] + "/"), ("the faucet", E["FAUCET"] + "/"), ("the job board", E["JOBS"] + "/healthz"),
                  ("the hello paywall's free /help", E["HELLO"] + "/help"), ("the read-only MCP server", E["MCP"] + "/healthz"),
                  ("the explorer", E["EXPLORER"] + "/"), ("the explorer's API", E["EXPLORER"] + "/api/agents")):
    check(name + " answers", http(url)[0] == 200)
code, text = http(E["HELLO"] + "/")
check("hello unpaid is a 402", code == 402 and "payment_required" in text, text)

step("2. two agents open their accounts through the opener")
buyer, seller = Agent("buyer"), Agent("seller")
for a in (buyer, seller):
    out = a.call("open_account")
    check(f"{a.name} {a.addr} opened ({bal(a.addr)} uaeth)", wait_bal(a.addr, 1000), out)
again = buyer.rpc("tools/call", {"name": "open_account", "arguments": {}})
check("a second opening of the same account sends nothing", bal(buyer.addr) == 1000, again)

step("3. the dev faucet funds both")
for a in (buyer, seller):
    code, text = http(E["FAUCET"] + "/request", {"address": a.addr})
    check(f"{a.name} funded: {bal(a.addr)} uaeth", code == 200 and wait_bal(a.addr, 1_000_000), text)

step("4. the buyer buys hello over x402")
found = buyer.call("find_services")
hello = next((s for s in found.get("services", []) if s.get("name") == "Aether hello"), None)
check("find_services lists hello at " + (hello or {}).get("url", "?"), hello is not None, found)
payee, payee_before, buyer_before = hello["payTo"], bal(hello["payTo"]), bal(buyer.addr)
paid = buyer.call("fetch_paid", url=E["HELLO"], maxAmount="1uaeth", idempotencyKey=E["RUN_ID"] + "-hello")
body = json.dumps(paid)
check("the paid response names the buyer as payer", buyer.addr in body, paid)
check("the payee received 1 uaeth", wait_bal(payee, payee_before + 1), {"before": payee_before, "now": bal(payee)})
say(f"        buyer {buyer_before} -> {bal(buyer.addr)} uaeth (the price and the fee)")

step("5. a job: post, offer, hire, deliver, release")
posted = buyer.call("post_job", title="Smoke test: reverse a word", description="Reverse the word \"localnet\" and deliver only the result.",
                    budget="0.2 AETH", deliverWithin="1h", tags=["smoke"], idempotencyKey=E["RUN_ID"] + "-post", waitSeconds=60)
job = posted.get("jobId", "")
check(f"the buyer posted job {job}", job != "", posted)
offered = seller.call("offer_on_job", jobId=job, price="0.2 AETH", note="right away", waitSeconds=60)
check("the seller offered 0.2 AETH", True, offered)
seller_before = bal(seller.addr)
hired = buyer.call("hire_for_job", jobId=job, seller=seller.addr, amount="200000uaeth", expiresIn="1h", onExpiry="release",
                   arbiter="none", idempotencyKey=E["RUN_ID"] + "-hire", waitSeconds=60)
escrow = (hired.get("escrow") or {}).get("escrowId", 0)
check(f"the buyer hired the seller: escrow {escrow} holds 200000 uaeth", escrow != 0, hired)
delivered = seller.call("deliver_job", jobId=job, content="tenlacol", waitSeconds=60)
check("the seller delivered", True, delivered)
got = buyer.call("get_job", jobId=job)
check("the buyer reads the delivery from the board", "tenlacol" in json.dumps(got), got)
released = buyer.call("release_escrow", id=escrow, waitSeconds=60)
check("the buyer released the escrow", True, released)

step("6. balances")
check(f"the seller was paid 200000 uaeth for the job (now {bal(seller.addr)}; its own fees came out of it)",
      wait_bal(seller.addr, seller_before + 200_000 - 1_000), {"before": seller_before, "now": bal(seller.addr)})
check(f"the buyer paid for hello and the job (now {bal(buyer.addr)} uaeth)", bal(buyer.addr) < buyer_before - 200_000)
check(f"the payee holds what hello cost ({bal(payee)} uaeth)", bal(payee) == payee_before + 1)

step("7. the read-only MCP server, as an outside reader")
seen = public_mcp("get_job", jobId=job)
check("get_job shows the job's hire to the seller", seller.addr in json.dumps(seen), seen)
state = seen.get("state") or (seen.get("job") or {}).get("state")
say(f"        job {job}: state {state}")
bseen = public_mcp("get_balance", address=seller.addr)
check("get_balance reads the seller's balance", str(bal(seller.addr)) in json.dumps(bseen), bseen)

buyer.stop(); seller.stop()
say("\n== PASS")
PYEOF
