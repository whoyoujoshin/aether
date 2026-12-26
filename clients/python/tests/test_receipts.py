"""clients/testdata/receipts.json: a synthetic chain whose every answer is what
CometBFT's, the SDK's, the notary's and the job board's own Go code gives
(clients/vectors/receipts_vectors_test.go), with a node that tells the truth
and, per case, one that lies in one way."""

import json
import pathlib
import unittest

from aether_client import (LightClient, LightClientError, ReceiptError, encode_result, parse_block_results,
                           parse_light_block, parse_store_proof, results_hash)
from aether_client.tendermint import merkle_root

FILE = json.loads((pathlib.Path(__file__).resolve().parents[2] / "testdata" / "receipts.json").read_text())
BLOCKS = {b["height"]: b for b in FILE["blocks"]}
_MISSING = object()


class VectorNode:
    """A node serving the vectors' honest answers, with a case's lies laid over them."""

    def __init__(self, serve=None):
        self.serve = serve or {}

    def latest_height(self):
        return FILE["latest"]

    def light_block(self, height):
        b = self.serve.get("blocks", {}).get(str(height)) or BLOCKS[height]
        return parse_light_block(b["commit"], b["validators"])

    def store_proof(self, store, key, height):
        name = f"{store}/{key.hex().upper()}/{height}"
        return parse_store_proof(self.serve.get("proofs", {}).get(name) or FILE["node"]["proofs"][name])

    def tx_proof(self, tx_hash):
        swapped = self.serve.get("txs", {}).get(tx_hash, _MISSING)
        return FILE["node"]["txs"].get(tx_hash) if swapped is _MISSING else swapped

    def block_results(self, height):
        return self.serve.get("blockResults", {}).get(str(height)) or FILE["node"]["blockResults"][str(height)]


def client(case) -> LightClient:
    return LightClient(FILE["trust"], FILE["trustHash"], chain_id=FILE["chainId"], provider=VectorNode(case.get("serve")),
                       trusting_period_seconds=FILE["trustingPeriodSeconds"], now=lambda: FILE["now"])


def coins(amount):
    return [{"denom": d, "amount": str(a)} for d, a in amount]


def escrow(e):
    return {"id": str(e.id), "payer": e.payer, "payee": e.payee, "arbiter": e.arbiter, "amount": coins(e.amount),
            "expiresAt": e.expires_at, "onExpiry": e.on_expiry, "terms": e.terms, "createdHeight": e.created_height}


def drop_none(d):
    return {k: v for k, v in d.items() if v is not None}


class Receipts(unittest.TestCase):
    def run_cases(self, cases, fn):
        self.assertTrue(cases)
        for c in cases:
            with self.subTest(c["name"]):
                got, code = None, "ok"
                try:
                    got = fn(client(c), c)
                except (LightClientError, ReceiptError) as e:
                    code = e.code
                self.assertEqual(code, c["expect"])
                if c["expect"] == "ok":
                    self.assertEqual(got, c["result"])

    def test_merkle_roots_match_cometbft(self):
        self.assertTrue(FILE["merkle"])
        for m in FILE["merkle"]:
            self.assertEqual(merkle_root([bytes.fromhex(x) for x in m["leaves"]]).hex(), m["root"].lower())

    def test_result_bytes_match_cometbft(self):
        self.assertTrue(FILE["results"])
        for r in FILE["results"]:
            _, parsed = parse_block_results({"height": "1", "txs_results": [r["result"]]})
            self.assertEqual(encode_result(parsed[0]).hex(), r["encoded"].lower())
            self.assertEqual(len(results_hash(parsed)), 32)

    def test_inclusion(self):
        def fn(l, c):
            t = l.verify_tx(c["hash"])
            return {"hash": t.hash, "height": t.height, "index": t.index, "time": t.time, "code": t.code,
                    "data": t.data.hex(), "gasWanted": str(t.gas_wanted), "gasUsed": str(t.gas_used), "memo": t.memo,
                    "messages": [m.type_url for m in t.messages]}
        self.run_cases(FILE["inclusion"], fn)

    def test_payments(self):
        def fn(l, c):
            w = c["want"]
            p = l.verify_payment(c["hash"], w["to"], int(w["amount"]), w.get("denom", "uaeth"), w.get("memo"), w.get("from"))
            return {"txHash": p.tx_hash, "height": p.height, "time": p.time, "from": p.sender, "to": p.to,
                    "amount": str(p.amount), "denom": p.denom, "memo": p.memo}
        self.run_cases(FILE["payments"], fn)

    def test_notarizations(self):
        def fn(l, c):
            r = l.verify_notarization(c["receipt"], c.get("hash"), c.get("trusted"))
            self.assertEqual(not r.problems, r.valid)
            return {"valid": r.valid, "proof": r.proof, "anchored": r.anchored, "trustedNotary": r.trusted_notary,
                    "dataMatches": r.data_matches, "height": r.height, "time": r.time, "notary": r.notary}
        self.run_cases(FILE["notarizations"], fn)
        # The receipt as JSON text checks the same.
        c = FILE["notarizations"][0]
        self.assertTrue(client(c).verify_notarization(json.dumps(c["receipt"]), trusted=c.get("trusted")).valid)

    def test_escrows(self):
        def fn(l, c):
            s = l.verify_escrow(int(c["id"]))
            return drop_none({"existed": s.existed, "open": s.open, "escrow": escrow(s.escrow) if s.escrow else None,
                              "height": s.height})
        self.run_cases(FILE["escrows"], fn)

    def test_created(self):
        self.run_cases(FILE["created"], lambda l, c: [escrow(e.escrow) for e in l.verify_escrow_created(c["hash"])])

    def test_settlements(self):
        def fn(l, c):
            s = l.verify_escrow_settlement(c["hash"], int(c["id"]))
            return {"id": str(s.id), "outcome": s.outcome, "by": s.by, "txHash": s.tx_hash, "height": s.height, "time": s.time}
        self.run_cases(FILE["settlements"], fn)

    def test_jobs(self):
        def fn(l, c):
            j = l.verify_job_outcome(c["hireTx"], c.get("jobId"), c.get("postTx"), c.get("settleTx"))
            return drop_none({"jobId": j.job_id, "escrowId": str(j.escrow_id), "buyer": j.buyer, "seller": j.seller,
                              "arbiter": j.arbiter, "poster": j.poster, "specHash": j.spec_hash, "amount": coins(j.amount),
                              "onExpiry": j.on_expiry, "outcome": j.outcome, "hiredHeight": j.hired_height,
                              "hiredTime": j.hired_time, "settledHeight": j.settled_height, "settledTime": j.settled_time,
                              "settledBy": j.settled_by})
        self.run_cases(FILE["jobs"], fn)

    def test_bonds(self):
        def fn(l, c):
            b = l.verify_bond(int(c["id"]), c.get("seller"))
            return {"escrowId": str(b.escrow_id), "seller": b.seller, "uaeth": str(b.uaeth), "unlocksAt": b.unlocks_at,
                    "arbiters": b.arbiters, "createdHeight": b.created_height, "height": b.height}
        self.run_cases(FILE["bonds"], fn)

    def test_a_provider_without_tx_proofs_is_refused_plainly(self):
        node = VectorNode()

        class Bare:
            latest_height = staticmethod(node.latest_height)
            light_block = staticmethod(node.light_block)
            store_proof = staticmethod(node.store_proof)

        l = LightClient(FILE["trust"], FILE["trustHash"], chain_id=FILE["chainId"], provider=Bare(), now=lambda: FILE["now"])
        with self.assertRaisesRegex(ValueError, "can't fetch transaction proofs"):
            l.verify_tx(FILE["inclusion"][0]["hash"])


if __name__ == "__main__":
    unittest.main()
