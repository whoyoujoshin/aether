"""Answer promises and pay-once retrieval: the shared vectors Go's package paywall generates
(clients/testdata/promises.json, paidretrieval.json), then the Python buyer against a fake seller
over real HTTP."""

import base64
import json
import os
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer

from aether_client import (AetherClient, Key, PaymentError, check_answer, decode_escrow_offer, escrow_offer_matches,
                           escrow_offer_message, is_promise_broken, is_purchase_id, offer_promise, paid_auth_header,
                           paid_read_message, paid_record_url, present_again, present_payment, promise_hash, promise_problem,
                           purchase_id, read_escrow_offer, retrieve_paid, same_promise, verify_escrow_offer, NotKept)
from aether_client import promise, retrieve
from aether_client.paywall import HttpResponse, SCHEME_MEMO

_DATA = os.path.join(os.path.dirname(__file__), "..", "..", "testdata")
P = json.load(open(os.path.join(_DATA, "promises.json")))
R = json.load(open(os.path.join(_DATA, "paidretrieval.json")))
RKEYS = {k["name"]: Key(bytes.fromhex(k["seed"])) for k in R["keys"]}


class PromiseVectors(unittest.TestCase):
    def test_constants(self):
        self.assertEqual(promise.ERR_PROMISE_BROKEN, P["errPromiseBroken"])
        self.assertEqual([promise.BROKEN_EMPTY, promise.BROKEN_NOT_JSON, promise.BROKEN_MISSING_FIELD, promise.BROKEN_NO_TIMESTAMP,
                          promise.BROKEN_STALE], P["reasons"])
        self.assertEqual((promise.MAX_PROMISE_FIELDS, promise.MAX_PROMISE_FIELD, promise.OFFER_RECEIPT_EXTENSION, promise.OFFER_ALG),
                         (P["maxFields"], P["maxField"], P["offerExtension"], P["alg"]))

    def test_hashes(self):
        self.assertGreater(len(P["hashes"]), 3)
        for h in P["hashes"]:
            self.assertEqual(promise_hash(h["promise"]), h["hash"], h["promise"])
        self.assertEqual(promise_hash(None), "")
        self.assertEqual(len({h["hash"] for h in P["hashes"]}), len(P["hashes"]), "every promise hashes differently")
        self.assertTrue(same_promise(None, None))
        self.assertFalse(same_promise(None, {"nonEmpty": True}))

    def test_what_can_be_signed(self):
        self.assertEqual({v["ok"] for v in P["validate"]}, {True, False})
        for v in P["validate"]:
            self.assertEqual(promise_problem(v["promise"]) is None, v["ok"], v["name"])
        self.assertIsNone(promise_problem(None), "no promise is fine")

    def test_answers_are_held_to_promises_as_go_holds_them(self):
        self.assertEqual({c["broken"] for c in P["checks"]}, {True, False})
        for c in P["checks"]:
            for body in (c["body"], c["body"].encode()):
                got = check_answer(c["promise"], c["status"], body, c["at"])
                self.assertEqual(got is not None, c["broken"], c["name"])
                if got is not None:
                    self.assertEqual((got.reason, got.field), (c.get("reason"), c.get("field", "")), c["name"])

    def test_a_promise_broken_answer_is_told_from_any_other_502(self):
        self.assertEqual({r["ok"] for r in P["refusals"]}, {True, False})
        for r in P["refusals"]:
            got = is_promise_broken(r["status"], r["body"])
            self.assertEqual(got is not None, r["ok"], r["body"])
            if r["ok"]:
                self.assertEqual(got, r.get("reason", ""), r["body"])

    def test_signed_escrow_offers_carry_them(self):
        kinds = set()
        for o in P["escrowOffers"]:
            decoded = decode_escrow_offer(o["encoded"])
            self.assertEqual(decoded, o["offer"], o["name"])
            self.assertEqual(verify_escrow_offer(decoded) is None, o["valid"], o["name"])
            if o["valid"]:
                self.assertEqual(escrow_offer_message(decoded).decode(), o["message"], o["name"])
            try:
                plain = read_escrow_offer(o["requirements"])
            except ValueError:
                plain = None
            self.assertEqual(plain is not None, o["readable"], o["name"])
            if plain is not None:
                self.assertEqual(escrow_offer_matches(decoded, "aether-1", plain), o["matches"], o["name"])
            kinds.add((o["valid"], o["matches"]))
        self.assertTrue({(True, True), (True, False), (False, False)} <= kinds)
        none = next(o for o in P["escrowOffers"] if o["valid"] and not o["offer"].get("answer"))
        self.assertNotIn("answer:", none["message"], "an offer without a promise signs what it always did")
        with_one = next(o for o in P["escrowOffers"] if o["valid"] and o["offer"].get("answer"))
        self.assertTrue(with_one["message"].endswith("answer:" + promise_hash(with_one["offer"]["answer"]) + "\n"))

    def test_the_promise_in_a_signed_x402_offer(self):
        ok = [o for o in P["jwsOffers"] if o["ok"]]
        self.assertTrue(len(ok) > 3 and len(P["jwsOffers"]) - len(ok) > 5)
        offer_key = base64.b64decode(P["offerKey"])
        for o in P["jwsOffers"]:
            expected = base64.b64decode(o["pubKey"]) if o.get("pubKey") else None
            try:
                got = offer_promise(o["paymentRequired"], o["index"], expected)
            except ValueError:
                got = None
            self.assertEqual(got is not None, o["ok"], o["name"])
            if got is None:
                continue
            answer, offer = got
            self.assertEqual(promise_hash(answer), promise_hash(o["promise"]), o["name"])
            self.assertEqual(offer.kid if offer else "", o.get("kid", ""), o["name"])
            if offer:
                self.assertEqual(offer.public_key, offer_key, o["name"])
        for bad in (None, {}, {"accepts": "x"}):
            with self.assertRaises(ValueError):
                offer_promise(bad, 0)
        with self.assertRaises(ValueError):
            offer_promise(P["jwsOffers"][0]["paymentRequired"], -1)


class RetrievalVectors(unittest.TestCase):
    def test_constants_and_keys(self):
        self.assertEqual((retrieve.PAID_PATH_PREFIX, retrieve.HEADER_PURCHASE, retrieve.HEADER_PAID_AUTH, retrieve.HEADER_PAID_STATUS,
                          retrieve.PAID_RESPONSE_TTL_SECONDS),
                         (R["paidPath"], R["purchaseHeader"], R["authHeader"], R["statusHeader"], R["ttlSeconds"]))
        self.assertEqual([retrieve.ERR_PAID_AUTH_REQUIRED, retrieve.ERR_PAID_AUTH_REPLAYED, retrieve.ERR_NO_PURCHASE], R["errors"])
        for k in R["keys"]:
            self.assertEqual(RKEYS[k["name"]].address, k["address"])

    def test_purchase_ids(self):
        self.assertGreater(len(R["purchases"]), 3)
        for p in R["purchases"]:
            self.assertEqual(purchase_id(p["network"], p["payTo"], p["scheme"], p["payer"], p["payment"]), p["id"])
            self.assertTrue(is_purchase_id(p["id"]))
        self.assertEqual(len({p["id"] for p in R["purchases"]}), len(R["purchases"]))
        self.assertFalse(is_purchase_id("42") or is_purchase_id(R["purchases"][0]["id"].upper()) or is_purchase_id(None))

    def test_a_transaction_hashs_spelling_does_not_change_the_purchase(self):
        """A transaction hash is read as the paywall reads it: a buyer holding it in lower case, or
        with space around it, names the same purchase; only a to z change case; a request ID or an
        escrow id is taken as it is."""
        self.assertEqual({bool(p.get("same")) for p in R["spellings"]}, {True, False})
        self.assertTrue(any(p.get("same") and p["payment"].upper() != p["as"] for p in R["spellings"]))
        for p in R["spellings"]:
            got = purchase_id(p["network"], p["payTo"], p["scheme"], p["payer"], p["payment"])
            self.assertEqual(got, p["id"], p)
            self.assertEqual(got == purchase_id(p["network"], p["payTo"], p["scheme"], p["payer"], p["as"]), bool(p.get("same")), p)

    def test_a_byte_order_mark_is_not_space(self):
        doc = b'{"price":1}'
        self.assertIsNone(check_answer({"fields": ["price"]}, 200, doc, 0))
        self.assertEqual(check_answer({"fields": ["price"]}, 200, b"\xef\xbb\xbf" + doc, 0).reason, "not_json")
        self.assertIsNone(check_answer({"nonEmpty": True}, 200, b"\xef\xbb\xbf", 0))

    def test_signed_reads_are_byte_for_byte_gos(self):
        self.assertTrue(R["reads"])
        for r in R["reads"]:
            self.assertEqual(paid_read_message(r["network"], r["payTo"], r["id"], r["account"], r["timestamp"]).decode(), r["message"])
            self.assertEqual(paid_auth_header(RKEYS[r["key"]], r["network"], r["payTo"], r["id"], r["timestamp"]), r["header"])

    def test_a_signed_request_goes_only_to_the_services_own_host(self):
        self.assertEqual({u["ok"] for u in R["urls"]}, {True, False})
        for u in R["urls"]:
            try:
                got = paid_record_url(u["service"], u["retrieveUrl"], u["id"])
            except ValueError:
                got = None
            self.assertEqual(got is not None, u["ok"], u)
            if u["ok"]:
                self.assertEqual(got, u["url"])


CHAIN = "aether-rc-test"
TX = "9F86D081884C7D659A2FEAA0C55AD015A3BF4F1B2B0B822CD15D6C15B0F00A08"


class RedeemedSeller:
    """A paywall for GET /quote that has already answered the payment: it refuses the proof as
    redeemed and (if keep) gives the kept answer to a request signed by the payer. With broken set,
    it instead withholds that many answers as promise_broken, then answers."""

    def __init__(self, key, payer, keep=True, elsewhere=None, broken=None):
        self.key, self.payer, self.keep, self.elsewhere, self.broken = key, payer, keep, elsewhere, broken
        self.invoice, self.reads, self.used, self.presented = "x402-test-invoice-1", [], set(), 0
        self.left = broken or 0
        self.id = purchase_id(CHAIN, key.address, SCHEME_MEMO, payer, TX)
        outer = self

        class H(BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def reply(self, status, v, headers=None):
                data = json.dumps(v).encode()
                self.send_response(status)
                for k, val in {"Content-Type": "application/json", "Content-Length": str(len(data)), **(headers or {})}.items():
                    self.send_header(k, val)
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                path = self.path.split("?")[0]
                if path.startswith(retrieve.PAID_PATH_PREFIX):
                    auth = self.headers.get(retrieve.HEADER_PAID_AUTH)
                    outer.reads.append(path)
                    if not auth:
                        return self.reply(401, {"error": retrieve.ERR_PAID_AUTH_REQUIRED})
                    a = json.loads(base64.b64decode(auth))
                    want = path[len(retrieve.PAID_PATH_PREFIX):]
                    msg = paid_read_message(CHAIN, outer.key.address, want, a["account"], a["timestamp"])
                    if not Key.verify(base64.b64decode(a["pubKey"]), msg, base64.b64decode(a["signature"])) or abs(time.time() - a["timestamp"]) > 300:
                        return self.reply(401, {"error": retrieve.ERR_PAID_AUTH_REQUIRED})
                    if a["signature"] in outer.used:
                        return self.reply(401, {"error": retrieve.ERR_PAID_AUTH_REPLAYED})
                    outer.used.add(a["signature"])
                    if not outer.keep or want != outer.id or a["account"] != outer.payer:
                        return self.reply(404, {"error": retrieve.ERR_NO_PURCHASE})
                    return self.reply(200, {"quote": "42.00"}, {retrieve.HEADER_PURCHASE: outer.id, retrieve.HEADER_PAID_STATUS: "200",
                                                                "X-PAYMENT-RECEIPT": "kept-receipt"})
                extra = {"invoice": outer.invoice}
                if outer.keep:
                    extra.update(retrievePath=retrieve.PAID_PATH_PREFIX, retrieveUrl=(outer.elsewhere or outer.base) + retrieve.PAID_PATH_PREFIX)
                accepts = [{"scheme": SCHEME_MEMO, "network": CHAIN, "maxAmountRequired": "2000", "asset": "uaeth",
                            "payTo": outer.key.address, "resource": outer.url, "extra": extra}]
                if not self.headers.get("X-PAYMENT"):
                    return self.reply(402, {"x402Version": 1, "accepts": accepts})
                outer.presented += 1
                if outer.left > 0:
                    outer.left -= 1
                    return self.reply(502, {"error": promise.ERR_PROMISE_BROKEN, "reason": promise.BROKEN_STALE, "field": "asOf"})
                if outer.broken is not None:
                    return self.reply(200, {"quote": "43.00"})
                self.reply(402, {"x402Version": 1, "error": "invoice_already_redeemed", "message": "already used", "accepts": accepts})

        self.srv = HTTPServer(("127.0.0.1", 0), H)
        self.base = f"http://127.0.0.1:{self.srv.server_address[1]}"
        self.url = self.base + "/quote"
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()


class BuyerTest(unittest.TestCase):
    def setUp(self):
        self.client = AetherClient("http://node.invalid", chain_id=CHAIN)
        self.buyer, self.seller_key, self.stranger = RKEYS["buyer"], RKEYS["seller"], RKEYS["stranger"]
        self.sellers = []

    def tearDown(self):
        for s in self.sellers:
            s.close()

    def seller(self, **kw):
        s = RedeemedSeller(self.seller_key, self.buyer.address, **kw)
        self.sellers.append(s)
        return s

    def present(self, s, **kw):
        return present_payment(self.client, s.url, s.invoice, TX, allow_private=True, **kw)

    def test_a_payment_the_seller_already_answered_is_collected_not_paid_again(self):
        s = self.seller()
        got = self.present(s, key=self.buyer, pay_to=self.seller_key.address)
        self.assertEqual((got.status, got.retrieved, got.response.status), ("paid", True, 200))
        self.assertEqual(json.loads(got.response.body), {"quote": "42.00"})
        self.assertEqual(got.response.headers["X-PAYMENT-RECEIPT"], "kept-receipt")
        self.assertEqual(s.reads, [retrieve.PAID_PATH_PREFIX + s.id])

        # Without the payer's key nothing is signed, and the refusal stands.
        with self.assertRaises(PaymentError) as e:
            self.present(s)
        self.assertEqual((e.exception.code, e.exception.tx_hash), ("PAYMENT_ALREADY_REDEEMED", TX))
        self.assertEqual(len(s.reads), 1)

        # Another account's signature opens nothing: the same 404 as for no purchase.
        target = s.base + retrieve.PAID_PATH_PREFIX + s.id
        with self.assertRaises(NotKept):
            retrieve_paid(target, self.stranger, CHAIN, self.seller_key.address, s.id, allow_private=True)
        # The buyer's own does, and the kept status and receipt come with it.
        kept = retrieve_paid(target, self.buyer, CHAIN, self.seller_key.address, s.id, allow_private=True, now=time.time() - 2)
        self.assertEqual((kept.status, kept.content_type, kept.receipt), (200, "application/json", "kept-receipt"))

    def test_a_seller_that_keeps_nothing_or_points_elsewhere_gets_no_signed_request(self):
        decoy = self.seller()
        for kw in ({"keep": False}, {"elsewhere": decoy.base}):
            s = self.seller(**kw)
            with self.assertRaises(PaymentError) as e:
                self.present(s, key=self.buyer, pay_to=self.seller_key.address)
            self.assertEqual((e.exception.code, e.exception.tx_hash), ("PAYMENT_ALREADY_REDEEMED", TX))
            self.assertEqual((s.reads, decoy.reads), ([], []), "a signed request never goes to another host than the service's")

    def test_a_withheld_answer_is_asked_for_once_more_free(self):
        s = self.seller(keep=False, broken=1)
        got = self.present(s, promise_retry=0.01)
        self.assertEqual((got.response.status, json.loads(got.response.body), s.presented), (200, {"quote": "43.00"}, 2))
        self.assertIsNone(got.promise_broken)
        # Broken twice: one retry only, and the 502 is what comes back, named.
        s = self.seller(keep=False, broken=5)
        got = self.present(s, promise_retry=0.01)
        self.assertEqual((got.response.status, got.promise_broken, s.presented), (502, promise.BROKEN_STALE, 2))
        # Any other 502 is not retried.
        calls = []
        plain = HttpResponse(502, {}, b'{"error":"bad_gateway"}')
        self.assertIs(present_again(plain, lambda: calls.append(1), 0.01), plain)
        self.assertEqual(calls, [])


if __name__ == "__main__":
    unittest.main()
