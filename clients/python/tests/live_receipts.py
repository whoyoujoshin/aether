"""Verified receipts against a running node (scripts/rc/verified-receipts.sh
runs it against a devnet; not part of the test suite, which stays offline):

    RECEIPTS_EVIDENCE=/path/evidence.json python3 tests/live_receipts.py

The evidence file names the node, a trusted height and what happened on the
chain (a payment, a failed payment, a notary receipt, hires and a bond). The
trusted hash is read from the node here; in real use it comes from a source
you trust. Everything else is proven or refused."""

import datetime
import json
import os
import pathlib
import sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parents[1]))

from aether_client import LightClient, LightClientError, ReceiptError, RpcLightProvider, header_hash  # noqa: E402

ev = json.loads(pathlib.Path(os.environ["RECEIPTS_EVIDENCE"]).read_text())
provider = RpcLightProvider(ev["rpc"])
trust_hash = header_hash(provider.light_block(ev["trustHeight"]).header)
light = LightClient(ev["trustHeight"], trust_hash, chain_id=ev["chainId"], provider=provider)
checks = 0


def same(got, want, what):
    global checks
    if str(got) != str(want):
        raise SystemExit(f"{what}: got {got}, want {want}")
    checks += 1


def refused(fn, code, what):
    global checks
    try:
        fn()
    except (LightClientError, ReceiptError) as e:
        if e.code != code:
            raise
        checks += 1
        return
    raise SystemExit(f"{what}: not refused ({code} expected)")


def when(t):
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


# A payment, as a seller checks it before serving.
pay = ev["payment"]
paid = light.verify_payment(pay["tx"], pay["to"], int(pay["amount"]), memo=pay["memo"], sender=pay["from"])
same(paid.amount, pay["amount"], "the payment's amount")
same(paid.sender, pay["from"], "the payment's sender")
print(f"payment {pay['tx'][:12]}…: {paid.amount} uaeth to {paid.to[:14]}… at {paid.height}, memo {paid.memo}")
refused(lambda: light.verify_payment(pay["tx"], pay["to"], int(pay["amount"]) + 1), "underpaid", "one uaeth more than was paid")
refused(lambda: light.verify_payment(pay["tx"], pay["to"], 1, memo="another invoice"), "memo_mismatch", "another memo")
refused(lambda: light.verify_payment(pay["tx"], pay["from"], 1), "no_payment", "another payee")
refused(lambda: light.verify_payment(ev["failed"]["tx"], ev["failed"]["to"], 1), "tx_failed", "a payment that failed in its block")
failed = light.verify_tx(ev["failed"]["tx"])
print(f"failed payment {ev['failed']['tx'][:12]}…: in block {failed.height} with code {failed.code}, refused")
refused(lambda: light.verify_tx("00" * 32), "tx_not_found", "a transaction that doesn't exist")


class Lying:
    """The same node, lying: the failed payment's result passed off as a success."""
    latest_height = staticmethod(provider.latest_height)
    light_block = staticmethod(provider.light_block)
    store_proof = staticmethod(provider.store_proof)
    tx_proof = staticmethod(provider.tx_proof)

    @staticmethod
    def block_results(height):
        r = provider.block_results(height)
        if height == failed.height:
            r["txs_results"][failed.index] = {**r["txs_results"][failed.index], "code": 0, "log": ""}
        return r


fooled = LightClient(ev["trustHeight"], trust_hash, chain_id=ev["chainId"], provider=Lying())
refused(lambda: fooled.verify_payment(ev["failed"]["tx"], ev["failed"]["to"], 1), "results_hash_mismatch",
        "a node passing a failed payment off as paid")
print("a node passing the failed payment off as a success: refused (results_hash_mismatch)")

# A notary receipt.
n = light.verify_notarization(ev["receipt"], hash=ev["dataHash"], trusted=[ev["notary"]])
if not n.valid:
    raise SystemExit("the notary receipt: " + "; ".join(n.problems))
checks += 1
print(f"notarization: valid, anchored at {n.height} ({when(n.time)}) by {n.notary[:14]}…")
forged = light.verify_notarization({**ev["receipt"], "hash": "00" * 32}, trusted=[ev["notary"]])
same(forged.valid or forged.proof, False, "a receipt for another hash")
stranger = light.verify_notarization(ev["receipt"], trusted=[])
same(stranger.valid, False, "a notary nobody trusts")
same(stranger.anchored, True, "an untrusted notary's anchor")

# Hires on the job board and how they ended.
for j in ev["jobs"]:
    o = light.verify_job_outcome(j["hireTx"], post_tx=j.get("postTx"), settle_tx=j.get("settleTx"))
    same(o.outcome, j["outcome"], f"job {j['jobId']}")
    same(o.job_id, j["jobId"], "the job's id")
    same(o.escrow_id, j["escrowId"], "the hire's escrow")
    same(o.buyer, ev["buyer"], "the buyer")
    same(o.seller, ev["seller"], "the seller")
    if j.get("postTx"):
        same(o.poster, ev["buyer"], "the poster")
    print(f"job {o.job_id}: escrow {o.escrow_id}, {' + '.join(f'{a} {d}' for d, a in o.amount)}, {o.outcome}"
          + (f" at {o.settled_height}" if o.settled_height else ""))
    if j.get("settleTx"):
        s = light.verify_escrow_settlement(j["settleTx"], int(j["escrowId"]))
        same(f"{s.outcome}-by-{s.by}", f"{j['outcome'].split('-')[0]}-by-{j['settledBy']}", "the settlement")
settled = next(j for j in ev["jobs"] if j.get("settleTx"))
refused(lambda: light.verify_job_outcome(ev["jobs"][0]["hireTx"], settle_tx=pay["tx"]), "no_settlement",
        "a payment passed off as a settlement")
refused(lambda: light.verify_job_outcome(pay["tx"]), "no_escrow_created", "a payment passed off as a hire")

# Escrows as the chain's state holds them.
opened = light.verify_escrow(int(ev["openEscrow"]))
same(opened.open, True, "the open hire")
same(opened.escrow.payee, ev["seller"], "the open hire's payee")
gone = light.verify_escrow(int(settled["escrowId"]))
same((gone.existed, gone.open), (True, False), "a settled escrow")
never = light.verify_escrow(1_000_000)
same(never.existed, False, "an id never given out")
print(f"escrow {ev['openEscrow']}: open at {opened.height}; escrow {settled['escrowId']}: gone; escrow 1000000: never existed")

# The seller's bond, after the arbiter's refund took from it.
bond = light.verify_bond(int(ev["bond"]["id"]), ev["seller"])
same(bond.uaeth, ev["bond"]["uaeth"], "what the bond holds")
same(",".join(bond.arbiters), ev["arbiter"], "the bond's arbiters")
print(f"bond {bond.escrow_id}: {bond.uaeth} uaeth of {bond.seller[:14]}…, takeable by {len(bond.arbiters)} arbiter(s), "
      f"unlocks {when(bond.unlocks_at)}")
refused(lambda: light.verify_bond(int(ev["openEscrow"])), "not_a_bond", "a hire passed off as a bond")
refused(lambda: light.verify_bond(int(ev["bond"]["id"]), ev["buyer"]), "not_the_seller", "another seller's bond")

print(f"Python verified receipts: ok, {checks} checks at {light.latest_trusted().height}")
