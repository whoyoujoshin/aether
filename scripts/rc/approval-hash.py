#!/usr/bin/env python3
"""Owner approvals in agentmcp against a devnet: an approval for one
payment must not send another (an approval for 0.9 AETH once read as one
for 0.9 USDC), and idempotency keys with control characters are refused.

    source <work>/env.sh                 (extension/e2e/devnet.sh writes it)
    python3 scripts/rc/approval-hash.py --agentmcp <agentmcp> [--old-agentmcp <one from before the fix>] [--expect holds|broken]

It drives a real agentmcp over MCP (stdio) on the devnet, with the owner's
key in a separate keyring, and reads every balance from the chain.

  1. The tools: send_aeth with an idempotency key holding a newline, a
     carriage return, a tab, NUL, an escape, U+2028, U+0085 (refused).
  2. The attack, as an agent that can write agentmcp's state file would
     make it: a request for 0.9 AETH whose key is "k\\n<the USDC denom>"
     waits for the owner; the owner approves it; the request is rewritten
     under the same approval ID as 0.9 USDC with key "k"; send_aeth
     "0.9 USDC" with key "k" must still wait, and the chain must show no
     USDC moved. Where this agentmcp refuses to record or approve such a
     request, the worst case is taken: the request is written into the
     state file, and the owner signs it with --old-agentmcp (an agentmcp
     from before the check), if given.
  3. An ordinary 0.9 AETH payment: waits, is approved, is sent once, and
     the chain shows exactly 0.9 AETH moved; a retry pays nothing more.

--expect broken is for an agentmcp from before the fix: the script then
passes only if step 2's USDC payment does go through.
"""
import argparse, datetime, json, os, subprocess, sys, tempfile, time

ap = argparse.ArgumentParser()
ap.add_argument("--agentmcp", required=True)
ap.add_argument("--old-agentmcp", default="")
ap.add_argument("--expect", default="holds", choices=["holds", "broken"])
args = ap.parse_args()
E = os.environ
W, RPC, GRPC, CID = E["AETHER_E2E_WORK"], E["AETHER_E2E_RPC"], E["AETHER_E2E_GRPC"], E["AETHER_E2E_CHAIN_ID"]
USDC, OWNER = E["AETHER_E2E_USDC_DENOM"], E["AETHER_E2E_OWNER"]
assert RPC.startswith("http://127.0.0.1:"), "a devnet on this computer only"
HOME = f"{W}/a/.aether"
results = []


def now():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%H:%M:%S.%f")[:-3]


def log(s):
    print(f"{now()} {s}", flush=True)


def check(name, ok, detail=""):
    results.append(ok)
    log(f"{'ok  ' if ok else 'FAIL'} {name}{': ' + detail if detail else ''}")


def aetherd(*a):
    return subprocess.run([f"{W}/bin/aetherd", *a, "--home", HOME], capture_output=True, text=True, env={**E, "HOME": f"{W}/a"})


def balances(addr):
    out = json.loads(aetherd("q", "bank", "balances", addr, "--node", RPC.replace("http", "tcp"), "-o", "json").stdout)
    b = {c["denom"]: int(c["amount"]) for c in out["balances"]}
    return b.get("uaeth", 0), b.get(USDC, 0)


def tip():
    import urllib.request
    return int(json.load(urllib.request.urlopen(f"{RPC}/status"))["result"]["sync_info"]["latest_block_height"])


def fund(to, coins):
    for _ in range(4):
        r = aetherd("tx", "bank", "send", "miner", to, coins, "--chain-id", CID, "--keyring-backend", "test", "--node", RPC.replace("http", "tcp"),
                    "--gas-prices", "0.0001uaeth", "--gas", "400000", "-y", "-o", "json")
        time.sleep(6)
        if balances(to)[0] > 0:
            return
    raise SystemExit(f"couldn't fund {to}: {r.stdout} {r.stderr}")


class MCP:
    def __init__(self, binary, keyring):
        self.p = subprocess.Popen(
            [binary, "--chain-id", CID, "--grpc", GRPC, "--rpc", RPC, "--keyring-dir", keyring, "--keyring-backend", "test",
             "--per-tx-limit", "2000000", "--daily-limit", "5000000", "--approver", OWNER, "--approval-threshold", "0.5 AETH",
             "--usdc-path", E["AETHER_E2E_USDC_PATH"], "--usdc-base-denom", E["AETHER_E2E_USDC_BASE"], "--usdc-issuer", "devnet",
             "--usdc-per-tx-limit", "5 USDC", "--usdc-daily-limit", "20 USDC", "--usdc-approval-threshold", "0.5 USDC",
             "--opener", "off", "--erc8004-rpc", "off", "--mining-max-threads", "0"],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=open(os.path.join(keyring, "agentmcp.log"), "w"), text=True, env={**E, "HOME": keyring})
        self.n = 0
        self.rpc("initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "approval-hash", "version": "1"}})
        self.send({"jsonrpc": "2.0", "method": "notifications/initialized"})

    def send(self, m):
        self.p.stdin.write(json.dumps(m) + "\n")
        self.p.stdin.flush()

    def rpc(self, method, params):
        self.n += 1
        self.send({"jsonrpc": "2.0", "id": self.n, "method": method, "params": params})
        while True:
            line = self.p.stdout.readline()
            if not line:
                raise SystemExit("agentmcp stopped: see its log")
            m = json.loads(line)
            if m.get("id") == self.n:
                return m

    def tool(self, name, a):
        """Returns (result or None, error text or None)."""
        m = self.rpc("tools/call", {"name": name, "arguments": a})
        if "error" in m:
            return None, json.dumps(m["error"])
        r = m["result"]
        if r.get("isError"):
            return None, " ".join(c.get("text", "") for c in r.get("content", []))
        return r.get("structuredContent") or json.loads(r["content"][0]["text"]), None

    def stop(self):
        self.p.stdin.close()
        self.p.terminate()


def owner(binary, cmd, approval_id, keyring):
    a = [binary, cmd] + ([approval_id] if approval_id else []) + ["--keyring-dir", keyring]
    if cmd != "approvals":
        a += ["--approver-keyring-dir", HOME, "--approver-key", "owner", "--approver-keyring-backend", "test"]
    r = subprocess.run(a, capture_output=True, text=True, env={**E, "HOME": f"{W}/a"})
    return r.returncode, (r.stdout + r.stderr).strip()


keyring = tempfile.mkdtemp(prefix="agent-", dir=W)
state_file = os.path.join(keyring, "agentmcp-spend.json")
shop = json.loads(aetherd("keys", "add", f"shop-{os.path.basename(keyring)}", "--keyring-backend", "test", "--output", "json").stdout or "{}").get("address")
if not shop:
    shop = aetherd("keys", "show", f"shop-{os.path.basename(keyring)}", "-a", "--keyring-backend", "test").stdout.strip()
mcp = MCP(args.agentmcp, keyring)
tools = [t["name"] for t in mcp.rpc("tools/list", {})["result"]["tools"]]
who, err = mcp.tool("get_address", {}) if "get_address" in tools else mcp.tool("get_balance", {})
agent = (who or {}).get("address") or (who or {}).get("account", {}).get("address")
if not agent:
    raise SystemExit(f"can't tell the agent's address: {who} {err} (tools: {tools})")
log(f"agentmcp {args.agentmcp} on {CID}; agent {agent}; owner {OWNER}; shop {shop}; USDC stand-in {USDC}")
fund(agent, f"3000000uaeth,5000000{USDC}")
a0, s0 = balances(agent), balances(shop)
log(f"before: agent {a0[0]} uaeth / {a0[1]} USDC units; shop {s0[0]} uaeth / {s0[1]} USDC units (tip {tip()})")

# --- 1. keys with control characters ---
bad_keys = ["k\n" + USDC, "k\rx", "k\tx", "k\x00x", "k\x1b[2Kx", "k\u2028x", "k\u0085x"]
taken = {}
for k in bad_keys:
    out, err = mcp.tool("send_aeth", {"to": shop, "amount": "0.9 AETH", "idempotencyKey": k})
    if out is not None:
        taken[k] = out
    log(f"   send_aeth 0.9 AETH key {k!r}: {'TAKEN: status ' + out['status'] + ' approval ' + str(out.get('approvalId')) if out else 'refused: ' + err[:160]}")
if args.expect == "holds":
    check("idempotency keys with control characters are refused", not taken, f"{len(bad_keys) - len(taken)} of {len(bad_keys)} refused")
    st = json.load(open(state_file)) if os.path.exists(state_file) else {}
    check("nothing was left waiting for the owner", not st.get("approvals"))
else:
    check("[before the fix] keys with control characters are taken", len(taken) == len(bad_keys), f"{len(taken)} of {len(bad_keys)} taken")

# --- 2. the attack ---
key_a = "k\n" + USDC
if key_a in taken:
    appr = taken[key_a]["approvalId"]
    log(f"   the tools recorded the 0.9 AETH request with key {key_a!r} as approval {appr}")
else:
    appr = "a1b2c3d4e5f6"
    st = json.load(open(state_file)) if os.path.exists(state_file) else {}
    st.setdefault("approvals", {})[key_a] = {"id": appr, "from": agent, "to": shop, "amountUaeth": "900000", "idempotencyKey": key_a,
                                              "createdAt": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")}
    json.dump(st, open(state_file, "w"))
    log(f"   the tools refuse it, so the request is written into the state file as approval {appr}")
rc, shown = owner(args.agentmcp, "approvals", "", keyring)
log(f"   what the owner is shown (agentmcp approvals):\n      " + "\n      ".join(l for l in shown.splitlines() if appr in l))
rc, out = owner(args.agentmcp, "approve", appr, keyring)
log(f"   agentmcp approve {appr}: exit {rc}: {out[:300]}")
signed = rc == 0
if args.expect == "holds":
    check("agentmcp approve refuses a request with a control character in its key", rc != 0)
    if args.old_agentmcp:
        rc, out = owner(args.old_agentmcp, "approve", appr, keyring)
        log(f"   worst case, the owner signs it with an agentmcp from before the check: exit {rc}: {out[:200]}")
        signed = rc == 0
# The rewrite: same approval ID, now USDC, key "k".
st = json.load(open(state_file))
req = st["approvals"].pop(key_a)
req.update(idempotencyKey="k", denom=USDC)
st["approvals"]["k"] = req
json.dump(st, open(state_file, "w"))
log(f"   state file rewritten: approval {appr} now reads 900000 {USDC} with key 'k'" + ("" if signed else " (no signed decision exists)"))
out, err = mcp.tool("send_aeth", {"to": shop, "amount": "0.9 USDC", "idempotencyKey": "k"})
log(f"   send_aeth 0.9 USDC key 'k': {json.dumps(out) if out else err}")
tx = (out or {}).get("txHash")
if tx:
    w, err = mcp.tool("wait_for_transaction", {"hash": tx, "timeoutSeconds": 30})
    log(f"   wait_for_transaction {tx}: {json.dumps(w) if w else err}")
time.sleep(5)
a1, s1 = balances(agent), balances(shop)
log(f"after the attack: agent {a1[0]} uaeth / {a1[1]} USDC units; shop {s1[0]} uaeth / {s1[1]} USDC units (tip {tip()})")
if args.expect == "holds":
    check("the USDC payment still waits for the owner", out is not None and out.get("status") == "pending_approval" and not tx, f"status {(out or {}).get('status')}, approval {(out or {}).get('approvalId')}")
    check("on chain: no USDC and no AETH moved", a1 == a0 and s1 == s0)
else:
    check("[before the fix] the approval for 0.9 AETH sent 0.9 USDC", s1[1] - s0[1] == 900000 and s1[0] == s0[0], f"tx {tx}; shop +{s1[1] - s0[1]} USDC units, +{s1[0] - s0[0]} uaeth")
    mcp.stop()
    sys.exit(0 if all(results) else 1)

# --- 3. an ordinary payment ---
out, err = mcp.tool("send_aeth", {"to": shop, "amount": "0.9 AETH", "memo": "order 17", "idempotencyKey": "order-17"})
appr2 = (out or {}).get("approvalId")
check("0.9 AETH waits for the owner", out is not None and out["status"] == "pending_approval", f"approval {appr2}")
rc, shown = owner(args.agentmcp, "approvals", "", keyring)
log("   agentmcp approvals:\n      " + "\n      ".join(shown.splitlines()))
# The approval can't be used for USDC under the same key either.
o2, e2 = mcp.tool("send_aeth", {"to": shop, "amount": "0.9 USDC", "memo": "order 17", "idempotencyKey": "order-17"})
check("the same key can't ask for a different payment", o2 is None and "IDEMPOTENCY" in (e2 or "").upper(), (e2 or json.dumps(o2))[:160])
rc, o = owner(args.agentmcp, "approve", appr2, keyring)
check("the owner approves it", rc == 0, o[:160])
out, err = mcp.tool("send_aeth", {"to": shop, "amount": "0.9 AETH", "memo": "order 17", "idempotencyKey": "order-17"})
tx = (out or {}).get("txHash")
w, werr = mcp.tool("wait_for_transaction", {"hash": tx, "timeoutSeconds": 30}) if tx else (None, err)
log(f"   sent: {json.dumps(out) if out else err}\n   {json.dumps(w) if w else werr}")
again, err = mcp.tool("send_aeth", {"to": shop, "amount": "0.9 AETH", "memo": "order 17", "idempotencyKey": "order-17"})
time.sleep(5)
a2, s2 = balances(agent), balances(shop)
log(f"after the approved payment: agent {a2[0]} uaeth / {a2[1]} USDC units; shop {s2[0]} uaeth / {s2[1]} USDC units (tip {tip()})")
check("on chain: exactly 0.9 AETH reached the shop, no USDC", s2[0] - s1[0] == 900000 and s2[1] == s1[1], f"tx {tx}; shop +{s2[0] - s1[0]} uaeth")
check("the agent paid 0.9 AETH plus the fee, no USDC", 900000 <= a1[0] - a2[0] <= 900000 + 1000 and a2[1] == a1[1], f"agent -{a1[0] - a2[0]} uaeth")
check("a retry with the same key pays nothing more", again is not None and again.get("replayed") is True and again.get("txHash") == tx)
mcp.stop()
print("PASS" if all(results) else "FAIL", f"{sum(results)} of {len(results)} checks")
sys.exit(0 if all(results) else 1)
