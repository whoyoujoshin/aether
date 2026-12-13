"""The Python client's job tools as a seller, against a devnet (scripts/agentsim/devnet.sh with JOBCLIENTS=yes):
find the TypeScript poster's job, offer, wait for the hire, check the escrow protects it, deliver, wait to be paid.

    python3 jobclients-seller.py <rpc> <chain id> <job board URL> <work dir>
"""
import json
import os
import pathlib
import sys
import time

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parents[2] / "clients" / "python"))
from aether_client import AetherClient, Key  # noqa: E402
from aether_client.agent_tools import AetherToolkit  # noqa: E402

rpc, chain_id, board, work = sys.argv[1:5]
client = AetherClient(rpc=rpc, chain_id=chain_id)
key = Key.random()
pathlib.Path(work, "seller.addr").write_text(key.address)
kit = AetherToolkit(client, key, max_per_payment="1 AETH", daily_budget="2 AETH", job_board=board, opener_url=None, mining=False)


def log(step, r):
    print(f"[py seller] {step}: {json.dumps(r)}", flush=True)


def fail(why):
    print(f"[py seller] FAIL {why}", flush=True)
    sys.exit(1)


for _ in range(120):
    if client.balance(key.address):
        break
    time.sleep(2)
log("funded", kit.call("aether_get_balance", {}))

job_file = pathlib.Path(work, "job.id")
for _ in range(120):
    if job_file.exists():
        break
    time.sleep(2)
job_id = job_file.read_text().strip()
found = kit.call("aether_find_jobs", {"query": "translate spanish"})
log("find", found)
mine = [j for j in found.get("jobs", []) if j["id"] == job_id]
if not mine or not mine[0]["specAvailable"] or mine[0]["title"] != "Translate <b>README</b> & café ✓":
    fail("the TypeScript client's spec didn't read back through the host")

offer = kit.call("aether_offer_on_job", {"job_id": job_id, "price": "1 AETH", "note": "within the hour"})
log("offer", offer)
if offer.get("status") != "confirmed":
    fail("offer")
early = kit.call("aether_deliver_job", {"job_id": job_id, "content": "too soon"})
if early.get("error", {}).get("code") != "JOB_NOT_ALLOWED":
    fail(f"a delivery before the hire wasn't refused: {early}")
print("[py seller] a delivery before the hire was refused", flush=True)

for _ in range(120):
    job = kit.call("aether_get_job", {"job_id": job_id})
    if job.get("state") == "hired":
        break
    time.sleep(2)
log("hired", {"hire": job.get("hire"), "sellerProtected": job.get("sellerProtected"), "next": job.get("next")})
if job.get("yourRole") != "hired_seller" or not job.get("sellerProtected"):
    fail("not hired, or unprotected")

work_text = "Traducir el README al español.\n```\ncode stays\n```\n"
delivered = kit.call("aether_deliver_job", {"job_id": job_id, "content": work_text})
log("deliver", delivered)
if delivered.get("status") != "confirmed":
    fail("deliver")
again = kit.call("aether_deliver_job", {"job_id": job_id, "content": work_text})
if again.get("txHash") != delivered["txHash"]:
    fail("the same delivery was sent twice")
print("[py seller] delivering the same work again sent nothing", flush=True)

for _ in range(120):
    job = kit.call("aether_get_job", {"job_id": job_id})
    if job.get("escrow", {}).get("status") == "released":
        break
    time.sleep(2)
log("paid", {"escrow": job.get("escrow"), "posterRecord": job.get("posterRecord"), "next": job.get("next")})
if job.get("escrow", {}).get("status") != "released" or job["posterRecord"]["released"] != 1:
    fail("not paid")
log("balance", kit.call("aether_get_balance", {}))
pathlib.Path(work, "seller.done").write_text("ok")
print("[py seller] PASS", flush=True)
