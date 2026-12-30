"""Escrowed calls (x402 scheme aether-escrow): the shared vectors Go's package
paywall generates (clients/testdata/escrowcalls.json), then the Python buyer
against a fake seller over real HTTP, on a fake chain that applies the
x/escrow messages broadcast to it."""

import base64
import hashlib
import json
import os
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer

from aether_client import (AetherClient, Key, PaymentError, call_auth_header, call_claim_header, call_claim_message,
                           call_read_message, call_record_url, call_terms, check_call_receipt, decode_escrow_offer,
                           decode_receipt, dispute_call, dispute_request, escrow_offer_matches, escrow_offer_message,
                           escrow_payment_header, fetch_paid, get_escrowed_call, hash_hex, is_call_terms, pick_arbiter,
                           read_escrow_offer, receipt_header_hash, receipt_of, release_call_escrow, sign_receipt,
                           verify_escrow_offer)
from aether_client import escrow_call, jobs
from aether_client.agent_tools import AetherToolkit
from aether_client.escrow import (ESCROW_QUERY_PATH, MSG_CREATE_ESCROW_TYPE_URL, MSG_RELEASE_ESCROW_TYPE_URL)
from aether_client.proto import Writer, first, read_fields
from aether_client.receipt import encode_receipt
from aether_client.rpc import RpcError

V = json.load(open(os.path.join(os.path.dirname(__file__), "..", "..", "testdata", "escrowcalls.json")))
KEYS = {k["name"]: Key(bytes.fromhex(k["seed"])) for k in V["keys"]}


class VectorsTest(unittest.TestCase):
    def test_constants_and_keys(self):
        self.assertEqual((V["scheme"], V["termsPrefix"], V["callPath"], V["callAuthHeader"], V["maxClaimDetail"]),
                         (escrow_call.SCHEME_ESCROW, escrow_call.CALL_TERMS_PREFIX, escrow_call.CALL_PATH_PREFIX,
                          escrow_call.HEADER_CALL_AUTH, escrow_call.MAX_CLAIM_DETAIL))
        self.assertEqual(V["claims"], [escrow_call.CLAIM_NOTHING, escrow_call.CLAIM_BAD])
        for k in V["keys"]:
            self.assertEqual(KEYS[k["name"]].address, k["address"])

    def test_terms(self):
        self.assertTrue(V["terms"])
        for t in V["terms"]:
            self.assertEqual(hash_hex(t["body"].encode()), t["requestHash"])
            self.assertEqual(call_terms(t["invoice"], t["method"], t["requestHash"]), t["terms"])
            self.assertTrue(is_call_terms(t["terms"]))
        self.assertFalse(is_call_terms("job:0123456789abcdef"))
        self.assertFalse(is_call_terms("call:v1:xyz"))

    def test_offers(self):
        seen = set()
        for o in V["offers"]:
            try:
                got = read_escrow_offer(o["requirements"])
            except ValueError:
                got = None
            self.assertEqual(got is not None, o["ok"], o["name"])
            seen.add(o["ok"])
            if got is None:
                continue
            self.assertEqual((got.pay_to, got.denom, str(got.price), got.arbiters, got.window_seconds, got.max_seconds,
                              got.expires_in_seconds, got.refund_at_expiry),
                             (o["payTo"], o["denom"], o["price"], o["arbiters"], o["windowSeconds"], o["maxSeconds"],
                              o["expiresInSeconds"], o.get("refundAtExpiry", False)), o["name"])
            self.assertEqual(got.invoice, o["requirements"]["extra"]["invoice"])
            self.assertEqual(got.expires_at(1_800_000_000.9), 1_800_000_000 + o["expiresInSeconds"])
        self.assertEqual(seen, {True, False})

    def test_an_odd_room_rounds_the_escrow_up_as_go_does(self):
        req = json.loads(json.dumps(V["offers"][0]["requirements"]))
        req["extra"]["maxEscrowSeconds"] = req["extra"]["disputeWindowSeconds"] + 5
        self.assertEqual(read_escrow_offer(req).expires_in_seconds, req["extra"]["disputeWindowSeconds"] + 3)

    def test_signed_offers(self):
        plain = read_escrow_offer(V["offers"][0]["requirements"])
        seen = set()
        for s in V["signedOffers"]:
            o = decode_escrow_offer(s["encoded"])
            self.assertEqual(o, s["offer"], s["name"])
            # The message is what the signer signed: an offer changed afterwards no longer makes it.
            changed = "after signing" in s["name"]
            self.assertEqual(escrow_offer_message(o).decode() == s["message"], not changed, s["name"])
            self.assertEqual(verify_escrow_offer(o) is None, s["valid"], s["name"])
            seen.add(s["valid"])
        self.assertEqual(seen, {True, False})
        first_offer = V["signedOffers"][0]["offer"]
        self.assertTrue(escrow_offer_matches(first_offer, "aether-1", plain))
        self.assertFalse(escrow_offer_matches(first_offer, "aether-rc-test", plain))
        self.assertFalse(escrow_offer_matches(V["signedOffers"][1]["offer"], "aether-1", plain), "other arbiters, no callUrl")
        self.assertIsNone(decode_escrow_offer("not base64 json"))

    def test_a_delegated_offer_follows_the_receipt_rule(self):
        from aether_client import create_receipt_delegation
        seller, signer = KEYS["seller"], KEYS["stranger"]
        o = dict(V["signedOffers"][2]["offer"])  # signed by the stranger
        self.assertIsNotNone(verify_escrow_offer(o))
        o["delegation"] = create_receipt_delegation(seller, signer.address, o["at"] + 10)
        self.assertIsNone(verify_escrow_offer(o))
        o["delegation"] = create_receipt_delegation(seller, signer.address, o["at"] - 1)
        self.assertEqual(verify_escrow_offer(o), "escrow offer: signed after its delegation expired")
        o["delegation"] = create_receipt_delegation(signer, signer.address, o["at"] + 10)
        self.assertEqual(verify_escrow_offer(o), "escrow offer: the delegation is for another payee or key")

    def test_payment_headers(self):
        self.assertTrue(V["payments"])
        for p in V["payments"]:
            self.assertEqual(escrow_payment_header(p["network"], p["invoice"], p["escrowId"], p["txHash"]), p["header"])

    def test_signed_reads(self):
        self.assertTrue(V["reads"])
        for r in V["reads"]:
            self.assertEqual(call_read_message(r["network"], r["payTo"], r["escrowId"], r["account"], r["timestamp"]).decode(), r["message"])
            self.assertEqual(call_auth_header(KEYS[r["key"]], r["network"], r["payTo"], r["escrowId"], r["timestamp"]), r["header"])

    def test_signed_claims(self):
        self.assertTrue(V["claimsSigned"])
        for c in V["claimsSigned"]:
            args = (c["network"], c["arbiter"], c["escrowId"])
            detail = c.get("detail", "")
            self.assertEqual(call_claim_message(*args, c["account"], c["claim"], detail, c["timestamp"]).decode(), c["message"])
            self.assertEqual(call_claim_header(KEYS[c["key"]], *args, c["claim"], detail, c["timestamp"]), c["header"])
            body = dispute_request(KEYS[c["key"]], *args, claim=c["claim"], detail=detail, timestamp=c["timestamp"])
            self.assertEqual(body["auth"], c["header"])
            self.assertEqual(body.get("detail", ""), detail)
        with self.assertRaises(ValueError):
            call_claim_header(KEYS["buyer"], "aether-1", KEYS["arbiter"].address, 42, "slow", "", 1)
        with self.assertRaises(ValueError):
            call_claim_header(KEYS["buyer"], "aether-1", KEYS["arbiter"].address, 42, "bad", "x" * (V["maxClaimDetail"] + 1), 1)
        with self.assertRaises(ValueError):
            dispute_request(KEYS["buyer"], "aether-1", KEYS["arbiter"].address, 42, detail="words with no claim")
        self.assertEqual(dispute_request(KEYS["buyer"], "aether-1", KEYS["arbiter"].address, 42), {"escrowId": 42})

    def test_urls(self):
        seen = set()
        for u in V["urls"]:
            try:
                got = call_record_url(u["service"], u["callUrl"], u["id"])
            except ValueError:
                got = None
            self.assertEqual(got is not None, u["ok"], u)
            seen.add(u["ok"])
            if got is not None:
                self.assertEqual(got, u["url"])
        self.assertEqual(seen, {True, False})

    def test_receipts(self):
        seen = set()
        for r in V["receipts"]:
            self.assertEqual(receipt_header_hash(r["receipt"]), r["sha256"], r["name"])
            problem = check_call_receipt(decode_receipt(r["receipt"]), network="aether-1", escrow_id=r["escrowId"], payer=r["payer"],
                                         payee=r["payee"], terms=r["terms"], invoice=r["invoice"])
            self.assertEqual(problem is None, r["ok"], (r["name"], problem))
            seen.add(r["ok"])
        self.assertEqual(seen, {True, False})
        self.assertEqual(check_call_receipt(None, network="aether-1", escrow_id=1, payer="", payee=""), "receipt: none")


# --- the buyer, end to end ---

CHAIN = "aether-rc-test"


class EscrowChain:
    """MsgCreateEscrow opens an escrow, MsgReleaseEscrow settles it; every accepted transaction goes
    straight into a block."""

    def __init__(self):
        self.txs, self.escrows, self.seq, self.broadcasts, self.next_id = {}, {}, {}, [], 7

    def call(self, method, params=None):
        params = params or {}
        if method == "tx":
            h = base64.b64decode(params["hash"]).hex().upper()
            if h not in self.txs:
                raise RpcError(f"tx: tx ({h}) not found", -32603)
            return self.txs[h]
        if method == "abci_query":
            data = bytes.fromhex(params["data"])
            if params["path"] == "/cosmos.auth.v1beta1.Query/AccountInfo":
                info = Writer().uint64(3, 9).uint64(4, self.seq.get(first(data, 1).decode(), 0)).finish()
                return {"response": {"code": 0, "value": base64.b64encode(Writer().message(1, info).finish()).decode()}}
            if params["path"] == ESCROW_QUERY_PATH:
                e = self.escrows.get(first(data, 1, 0))
                if not e:
                    return {"response": {"code": 22, "log": "escrow is not open", "value": None}}
                w = Writer().uint64(1, e["id"]).string(2, e["payer"]).string(3, e["payee"]).string(4, e["arbiter"])
                w.message(5, Writer().string(1, e["denom"]).string(2, str(e["amount"])).finish())
                w.uint64(6, e["expires_at"]).uint64(7, e["on_expiry"]).string(8, e["terms"]).uint64(9, 9)
                return {"response": {"code": 0, "value": base64.b64encode(Writer().message(1, w.finish()).finish()).decode()}}
            raise AssertionError("unexpected query " + params["path"])
        if method == "broadcast_tx_sync":
            return self.apply(base64.b64decode(params["tx"]))
        if method == "tx_search":
            return {"txs": [], "total_count": "0"}
        raise AssertionError("unexpected " + method)

    def apply(self, tx):
        h = hashlib.sha256(tx).hexdigest().upper()
        events = []
        for f, _, m in read_fields(first(tx, 1)):
            if f != 1:
                continue
            type_url, v = first(m, 1).decode(), first(m, 2, b"")
            self.broadcasts.append(type_url)
            if type_url == MSG_CREATE_ESCROW_TYPE_URL:
                coin = first(v, 4)
                e = {"id": self.next_id, "payer": first(v, 1).decode(), "payee": first(v, 2).decode(),
                     "arbiter": (first(v, 3) or b"").decode(), "denom": first(coin, 1).decode(), "amount": int(first(coin, 2).decode()),
                     "expires_at": first(v, 5, 0), "on_expiry": first(v, 6, 0), "terms": (first(v, 7) or b"").decode()}
                self.next_id += 1
                self.escrows[e["id"]] = e
                self.seq[e["payer"]] = self.seq.get(e["payer"], 0) + 1
                events.append({"type": "escrow_created", "attributes": [{"key": "id", "value": str(e["id"])}]})
            elif type_url == MSG_RELEASE_ESCROW_TYPE_URL:
                sender = first(v, 1).decode()
                del self.escrows[first(v, 2, 0)]
                self.seq[sender] = self.seq.get(sender, 0) + 1
        self.txs[h] = {"hash": h, "height": "9", "tx": base64.b64encode(tx).decode(), "tx_result": {"code": 0, "log": "", "events": events}}
        return {"code": 0, "codespace": "", "log": "", "hash": h}

    def client(self):
        c = AetherClient("http://node", CHAIN)
        c.rpc.call = self.call
        return c


class Seller:
    """A paywall offering escrowed calls for POST /report, as package paywall does: a 402 with a
    signed offer, one response per open escrow with the right terms, a signed receipt, and the call's
    record under /x402/call/."""

    PRICE = 20_000

    def __init__(self, chain, key, arbiters):
        self.chain, self.key, self.arbiters = chain, key, arbiters
        self.calls, self.requests, self.blind = {}, [], 0  # blind: how many times its node can't see the escrow yet
        self.tamper = None  # changes the 402's escrow offer before it goes out
        self.answer = b'{"report":"all good"}'
        self.arbiter_seen = []  # bodies POSTed under /arbiter
        seller = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def reply(self, status, body, headers=None):
                self.send_response(status)
                for k, v in (headers or {}).items():
                    self.send_header(k, v)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def do_GET(self):
                seller.get(self)

            def do_POST(self):
                seller.post(self, self.rfile.read(int(self.headers.get("Content-Length") or 0)))

        self.httpd = HTTPServer(("127.0.0.1", 0), Handler)
        self.base = f"http://127.0.0.1:{self.httpd.server_port}"
        self.url = self.base + "/report"
        threading.Thread(target=self.httpd.serve_forever, daemon=True).start()

    def close(self):
        self.httpd.shutdown()
        self.httpd.server_close()

    def offer(self):
        invoice = "inv-" + os.urandom(6).hex()
        extra = {"invoice": invoice, "arbiters": self.arbiters, "disputeWindowSeconds": 3600, "maxEscrowSeconds": 4200,
                 "onExpiry": "release", "callPath": "/x402/call/", "callUrl": self.base + "/x402/call/"}
        signed = {"network": CHAIN, "payTo": self.key.address, "invoice": invoice, "arbiters": self.arbiters,
                  "disputeWindowSeconds": 3600, "maxEscrowSeconds": 4200, "callUrl": extra["callUrl"], "at": int(time.time())}
        signed["signer"] = base64.b64encode(self.key.public_key).decode()
        signed["signature"] = base64.b64encode(self.key.sign(escrow_offer_message(signed))).decode()
        extra["signedOffer"] = base64.b64encode(json.dumps(signed).encode()).decode()
        req = {"scheme": "aether-escrow", "network": CHAIN, "maxAmountRequired": str(self.PRICE), "asset": "uaeth",
               "payTo": self.key.address, "resource": self.url, "extra": extra}
        if self.tamper:
            self.tamper(req)
        return req

    def refuse(self, h, error, message=""):
        memo = {"scheme": "aether-memo", "network": CHAIN, "maxAmountRequired": str(self.PRICE), "asset": "uaeth",
                "payTo": self.key.address, "extra": {"invoice": "inv-memo"}}
        h.reply(402, json.dumps({"x402Version": 1, "error": error, "message": message, "accepts": [memo, self.offer()]}).encode(),
                {"Content-Type": "application/json"})

    def post(self, h, body):
        if h.path.startswith("/arbiter"):
            self.arbiter_seen.append((h.path, json.loads(body)))
            return h.reply(200, b'{"wouldRule":"refund"}', {"Content-Type": "application/json"})
        self.requests.append(h.headers.get("X-PAYMENT"))
        if not h.headers.get("X-PAYMENT"):
            return self.refuse(h, "payment_required")
        p = json.loads(base64.b64decode(h.headers["X-PAYMENT"]))
        pay = p["payload"]
        if p["scheme"] != "aether-escrow" or p["network"] != CHAIN:
            return self.refuse(h, "invalid_payment")
        if self.blind:
            self.blind -= 1
            return self.refuse(h, "escrow_not_open", "not in a block this node has yet")
        e = self.chain.escrows.get(pay["escrowId"])
        if not e:
            return self.refuse(h, "escrow_not_open", "no open escrow has that id")
        want = call_terms(pay["invoice"], "POST", hash_hex(body))
        if (e["payee"], e["denom"], e["amount"], e["on_expiry"], e["terms"]) != (self.key.address, "uaeth", self.PRICE, 2, want) \
                or e["arbiter"] not in self.arbiters or not 3600 <= e["expires_at"] - time.time() <= 4200:
            return self.refuse(h, "escrow_mismatch", "it isn't the escrow this offer asks for")
        if pay["escrowId"] in self.calls:
            return self.refuse(h, "invoice_already_redeemed", "this escrow has already been used for a response")
        receipt = encode_receipt(sign_receipt(self.key, {
            "network": CHAIN, "payTo": self.key.address, "payer": e["payer"], "scheme": "aether-escrow", "payment": str(e["id"]),
            "amount": str(self.PRICE), "method": "POST", "host": h.headers["Host"], "path": "/report",
            "requestHash": hash_hex(body), "status": 200, "responseHash": hash_hex(self.answer), "at": int(time.time())}))
        self.calls[e["id"]] = {"escrowId": e["id"], "network": CHAIN, "payTo": self.key.address, "payer": e["payer"],
                               "arbiter": e["arbiter"], "terms": e["terms"], "invoice": pay["invoice"], "method": "POST",
                               "requestHash": hash_hex(body), "status": 200, "responseHash": hash_hex(self.answer),
                               "responseStored": True, "receipt": receipt}
        h.reply(200, self.answer, {"Content-Type": "application/json", "X-PAYMENT-RECEIPT": receipt})

    def get(self, h):
        raw = h.path[len("/x402/call/"):] if h.path.startswith("/x402/call/") else ""
        rec = self.calls.get(int(raw)) if raw.isdigit() else None
        if rec is None:
            return h.reply(404, b'{"error":"no_call"}')
        view = dict(rec)
        auth = h.headers.get("X-AETHER-CALL-AUTH")
        if auth:
            a = json.loads(base64.b64decode(auth))
            msg = call_read_message(CHAIN, self.key.address, rec["escrowId"], a["account"], a["timestamp"])
            if a["account"] in (rec["payer"], rec["arbiter"]) and Key.verify(base64.b64decode(a["pubKey"]), msg, base64.b64decode(a["signature"])):
                view["response"] = base64.b64encode(self.answer).decode()
        h.reply(200, json.dumps(view).encode(), {"Content-Type": "application/json"})


class EscrowedCallTest(unittest.TestCase):
    BODY = b'{"address":"aether1example"}'

    def setUp(self):
        self.chain = EscrowChain()
        self.client = self.chain.client()
        self.buyer, self.arbiter, self.other = Key.random(), Key.random(), Key.random()
        self.seller = Seller(self.chain, Key.random(), [self.other.address, self.arbiter.address])
        # The network's operators run self.arbiter, at the fake seller's /arbiter.
        self.known = jobs.KNOWN_ARBITERS.setdefault(CHAIN, [])
        self.known.append({"address": self.arbiter.address, "name": "test arbiter", "url": self.seller.base + "/arbiter"})
        self.retry = escrow_call._PROOF_RETRY_SECONDS
        escrow_call._PROOF_RETRY_SECONDS = 0.01

    def tearDown(self):
        self.seller.close()
        jobs.KNOWN_ARBITERS.pop(CHAIN, None)
        escrow_call._PROOF_RETRY_SECONDS = self.retry

    def buy(self, **kw):
        kw.setdefault("max_amount", "0.05 AETH")
        return fetch_paid(self.client, self.buyer, self.seller.url, method="post", body=self.BODY, escrow=True,
                          confirm_timeout=5, allow_private=True, **kw)

    def test_locks_an_escrow_presents_it_and_keeps_what_a_dispute_needs(self):
        before = int(time.time())
        r = self.buy()
        self.assertEqual((r.status, r.scheme, r.response.status, r.response.body), ("paid", "aether-escrow", 200, self.seller.answer))
        self.assertEqual(self.chain.broadcasts, [MSG_CREATE_ESCROW_TYPE_URL], "one transaction: the escrow")
        e = self.chain.escrows[r.escrow_id]
        self.assertEqual((e["payer"], e["payee"], e["amount"], e["denom"], e["on_expiry"]),
                         (self.buyer.address, self.seller.key.address, 20_000, "uaeth", 2))
        self.assertEqual(e["arbiter"], self.arbiter.address, "the network's arbiter, not the seller's first")
        self.assertEqual(r.arbiter, self.arbiter.address)
        self.assertEqual(e["terms"], call_terms(r.invoice, "POST", hash_hex(self.BODY)))
        self.assertTrue(before + 3900 <= e["expires_at"] <= int(time.time()) + 3900, "the window plus half the room")
        self.assertEqual(r.dispute_until, e["expires_at"])
        self.assertEqual((r.amount, r.amount_uaeth, r.asset.denom), (20_000, 20_000, "uaeth"))
        self.assertEqual(r.call_url, f"{self.seller.base}/x402/call/{r.escrow_id}")
        self.assertIsNone(verify_escrow_offer(decode_escrow_offer(r.signed_offer)))
        self.assertTrue(r.receipt.verified, r.receipt.problem)
        self.assertEqual(r.receipt.receipt["payment"], str(r.escrow_id))
        # The proof names the invoice, the escrow and its transaction.
        proof = json.loads(base64.b64decode(self.seller.requests[-1]))
        self.assertEqual(proof, {"x402Version": 1, "scheme": "aether-escrow", "network": CHAIN,
                                 "payload": {"invoice": r.invoice, "escrowId": r.escrow_id, "txHash": r.tx_hash}})
        self.assertEqual(len(self.seller.requests), 2)

    def test_the_arbiter_asked_for_is_named_if_the_seller_accepts_it(self):
        r = self.buy(escrow_arbiter=self.other.address)
        self.assertEqual(self.chain.escrows[r.escrow_id]["arbiter"], self.other.address)
        with self.assertRaises(PaymentError) as e:
            self.buy(escrow_arbiter=Key.random().address)
        self.assertEqual(e.exception.code, "PAYMENT_UNSUPPORTED")
        self.assertEqual(len(self.chain.escrows), 1)

    def test_presents_again_while_the_sellers_node_lags(self):
        self.seller.blind = 2
        r = self.buy()
        self.assertEqual(r.status, "paid")
        self.assertEqual(len(self.seller.requests), 4)
        self.seller.blind = 99
        with self.assertRaises(PaymentError) as e:
            self.buy()
        self.assertEqual(e.exception.code, "PAYMENT_PENDING")
        self.assertTrue(e.exception.tx_hash, "the escrow is locked")
        self.assertIn(e.exception.escrow_id, self.chain.escrows)
        # The same escrow, presented once the seller's node has caught up.
        self.seller.blind = 0
        eid = e.exception.escrow_id
        invoice = json.loads(base64.b64decode(self.seller.requests[-1]))["payload"]["invoice"]
        again = escrow_call.present_escrow_payment(self.client, self.seller.url, invoice, eid, e.exception.tx_hash,
                                                   method="POST", body=self.BODY, allow_private=True)
        self.assertEqual((again.status, again.response.status, again.escrow_id), ("paid", 200, eid))
        with self.assertRaises(PaymentError) as e:
            escrow_call.present_escrow_payment(self.client, self.seller.url, invoice, eid, method="POST", body=self.BODY, allow_private=True)
        self.assertEqual(e.exception.code, "PAYMENT_ALREADY_REDEEMED")

    def refused(self, code, **kw):
        with self.assertRaises(PaymentError) as e:
            self.buy(**kw)
        self.assertEqual(e.exception.code, code, str(e.exception))
        self.assertIsNone(e.exception.tx_hash)
        self.assertEqual((self.chain.broadcasts, self.chain.escrows), ([], {}), "nothing was locked")
        self.assertIn("Nothing was paid", str(e.exception))

    def test_refuses_a_price_over_the_maximum(self):
        self.refused("PRICE_EXCEEDS_MAX", max_amount="0.01 AETH")

    def test_refuses_arbiters_only_the_seller_vouches_for(self):
        self.known.clear()
        self.refused("ARBITER_NOT_KNOWN")

    def test_refuses_a_signed_offer_that_doesnt_check_out(self):
        stranger = Key.random()

        def by_a_stranger(req):
            o = json.loads(base64.b64decode(req["extra"]["signedOffer"]))
            o["signer"] = base64.b64encode(stranger.public_key).decode()
            o["signature"] = base64.b64encode(stranger.sign(escrow_offer_message(o))).decode()
            req["extra"]["signedOffer"] = base64.b64encode(json.dumps(o).encode()).decode()

        def another_arbiter(req):  # signed for one arbiter list, offered with another
            req["extra"]["arbiters"] = [self.arbiter.address]

        def garbage(req):
            req["extra"]["signedOffer"] = "bm90IGpzb24="

        for tamper in (by_a_stranger, another_arbiter, garbage):
            self.seller.tamper = tamper
            self.refused("PAYMENT_UNSUPPORTED")

    def test_refuses_an_unusable_or_missing_offer(self):
        self.seller.tamper = lambda req: req["extra"].update(arbiters=[self.seller.key.address])
        self.refused("PAYMENT_UNSUPPORTED")
        self.seller.tamper = lambda req: req.update(scheme="aether-other")
        self.refused("PAYMENT_UNSUPPORTED")
        with self.assertRaises(PaymentError) as e:
            self.buy(prepay="1 AETH")
        self.assertEqual(e.exception.code, "INVALID_ARGUMENT")

    def test_an_unsigned_offer_is_refused_unless_the_caller_allows_it(self):
        self.seller.tamper = lambda req: req["extra"].pop("signedOffer")
        self.refused("ESCROW_OFFER_UNSIGNED")
        self.assertEqual(self.chain.escrows, {}, "nothing is locked for an offer the seller didn't sign")
        # The toolkit: refused by default, with the code; taken with allow_unsigned_escrow.
        kit = AetherToolkit(self.client, self.buyer, max_per_payment="0.5 AETH", daily_budget="1 AETH", allow_private=True,
                            opener_url=None, job_board=None, erc8004_rpc=None)
        args = {"url": self.seller.url, "max_amount": "0.05 AETH", "method": "POST", "body": self.BODY.decode(), "escrow": True}
        out = kit.call("aether_call_paid_api", args)
        self.assertEqual(out["error"]["code"], "ESCROW_OFFER_UNSIGNED")
        self.assertIn("Nothing was paid", out["error"]["message"])
        self.assertEqual((self.chain.escrows, kit.spending_status()["spentLast24h"]), ({}, "0 AETH"))
        out = kit.call("aether_call_paid_api", {**args, "allow_unsigned_escrow": True})
        self.assertEqual((out["status"], out["httpStatus"]), ("paid", 200))
        self.assertEqual(len(self.chain.escrows), 1)
        # Allowing unsigned offers doesn't let through a signed one that doesn't check out.
        self.seller.tamper = lambda req: req["extra"].update(signedOffer="bm90IGpzb24=")
        with self.assertRaises(PaymentError) as e:
            self.buy(allow_unsigned_escrow=True)
        self.assertEqual(e.exception.code, "PAYMENT_UNSUPPORTED")

    def test_an_unsigned_offer_is_taken_and_the_stored_response_is_read_back(self):
        self.seller.tamper = lambda req: req["extra"].pop("signedOffer")
        r = self.buy(allow_unsigned_escrow=True)
        self.assertIsNone(r.signed_offer)
        # The buyer's signed read gets the response, and it matches the receipt.
        c = get_escrowed_call(self.client, self.buyer, self.seller.url, r.escrow_id, call_url=self.seller.base + "/x402/call/",
                              allow_private=True)
        self.assertEqual((c.url, c.body, c.body_matches_receipt), (r.call_url, self.seller.answer, True))
        self.assertTrue(c.receipt.verified, c.receipt.problem)
        self.assertEqual(c.call["payer"], self.buyer.address)
        self.assertNotIn("response", c.call)
        self.assertEqual(c.call["receipt"], receipt_of(r))
        # A response that isn't the one the receipt was signed for.
        self.seller.answer = b"something else"
        self.assertIs(get_escrowed_call(self.client, self.buyer, r.call_url, r.escrow_id, allow_private=True).body_matches_receipt, False)
        # Anyone else gets the record alone.
        c = get_escrowed_call(self.client, Key.random(), r.call_url, r.escrow_id, allow_private=True)
        self.assertIsNone(c.body)
        self.assertIn("only to the call's payer or arbiter", c.message)
        c = get_escrowed_call(self.client, None, self.seller.url, r.escrow_id + 100, allow_private=True)
        self.assertIsNone(c.call)
        self.assertIn("no record", c.message)
        with self.assertRaises(ValueError):
            get_escrowed_call(self.client, self.buyer, self.seller.url, r.escrow_id, call_url="http://elsewhere.example/x402/call/",
                              allow_private=True)

    def test_release_pays_now_and_only_a_calls_escrow(self):
        r = self.buy()
        with self.assertRaises(PaymentError) as e:
            release_call_escrow(self.client, Key.random(), r.escrow_id, confirm_timeout=5)
        self.assertEqual(e.exception.code, "ESCROW_NOT_ALLOWED")
        done = release_call_escrow(self.client, self.buyer, r.escrow_id, confirm_timeout=5)
        self.assertEqual((done.status, done.escrow_id), ("confirmed", r.escrow_id))
        self.assertEqual(self.chain.broadcasts[-1], MSG_RELEASE_ESCROW_TYPE_URL)
        self.assertNotIn(r.escrow_id, self.chain.escrows)
        with self.assertRaises(PaymentError) as e:
            release_call_escrow(self.client, self.buyer, r.escrow_id, confirm_timeout=5)
        self.assertEqual(e.exception.code, "ESCROW_NOT_FOUND")
        # A hire's escrow isn't a call's.
        self.chain.escrows[99] = {"id": 99, "payer": self.buyer.address, "payee": self.seller.key.address, "arbiter": "",
                                  "denom": "uaeth", "amount": 5, "expires_at": 1, "on_expiry": 2, "terms": "job:0123456789abcdef"}
        with self.assertRaises(PaymentError) as e:
            release_call_escrow(self.client, self.buyer, 99, confirm_timeout=5)
        self.assertEqual(e.exception.code, "ESCROW_NOT_ALLOWED")
        self.assertIn(99, self.chain.escrows)

    def test_dispute_check_only_sends_the_arbiter_what_the_buyer_kept(self):
        r = self.buy()
        d = dispute_call(self.client, self.buyer, r.escrow_id, claim="bad", detail="filler, not a report", receipt=receipt_of(r),
                         offer=r.signed_offer, method="POST", request_hash=hash_hex(self.BODY), check_only=True, allow_private=True)
        self.assertEqual((d.status, d.body, d.arbiter, d.paid), (200, b'{"wouldRule":"refund"}', self.arbiter.address, None))
        path, body = self.seller.arbiter_seen[-1]
        self.assertEqual(path, "/arbiter/check")
        self.assertEqual({k: v for k, v in body.items() if k != "auth"},
                         {"escrowId": r.escrow_id, "claim": "bad", "detail": "filler, not a report", "receipt": receipt_of(r),
                          "offer": r.signed_offer, "method": "POST", "requestHash": hash_hex(self.BODY)})
        # The claim is the payer's, made to this arbiter, about this escrow.
        a = json.loads(base64.b64decode(body["auth"]))
        self.assertEqual(a["account"], self.buyer.address)
        msg = call_claim_message(CHAIN, self.arbiter.address, r.escrow_id, self.buyer.address, "bad", "filler, not a report", a["timestamp"])
        self.assertTrue(Key.verify(base64.b64decode(a["pubKey"]), msg, base64.b64decode(a["signature"])))
        # The paid request goes to the arbiter's own URL (free here: it answers 200 at once).
        d = dispute_call(self.client, self.buyer, r.escrow_id, max_amount="1 AETH", allow_private=True)
        self.assertEqual((d.status, d.paid.status), (200, "ok"))
        self.assertEqual(self.seller.arbiter_seen[-1], ("/arbiter", {"escrowId": r.escrow_id}))
        with self.assertRaises(PaymentError) as e:
            dispute_call(self.client, Key.random(), r.escrow_id, check_only=True, allow_private=True)
        self.assertEqual(e.exception.code, "ESCROW_NOT_ALLOWED")
        with self.assertRaises(ValueError):
            dispute_call(self.client, self.buyer, r.escrow_id, allow_private=True)  # no max_amount
        # An arbiter the operators don't run needs its URL.
        other = self.buy(escrow_arbiter=self.other.address)
        with self.assertRaises(ValueError):
            dispute_call(self.client, self.buyer, other.escrow_id, check_only=True, allow_private=True)
        d = dispute_call(self.client, self.buyer, other.escrow_id, arbiter_url=self.seller.base + "/arbiter/", check_only=True, allow_private=True)
        self.assertEqual(d.arbiter, self.other.address)

    def test_the_toolkit_buys_reads_disputes_and_releases(self):
        kit = AetherToolkit(self.client, self.buyer, max_per_payment="0.5 AETH", daily_budget="1 AETH", allow_private=True,
                            opener_url=None, job_board=None, erc8004_rpc=None)
        out = kit.call("aether_call_paid_api", {"url": self.seller.url, "max_amount": "0.05 AETH", "method": "POST",
                                                "body": self.BODY.decode(), "escrow": True})
        self.assertEqual((out["status"], out["httpStatus"], out["scheme"], out["arbiter"]), ("paid", 200, "aether-escrow", self.arbiter.address))
        eid = out["escrowId"]
        self.assertTrue(out["receiptVerified"])
        self.assertEqual(out["paid"], "0.02 AETH")
        self.assertRegex(out["disputeUntil"], r"^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$")
        self.assertIn(f"aether_dispute_call {eid}", out["message"])
        self.assertEqual(kit.spending_status()["spentLast24h"], "0.02 AETH")
        call = kit.call("aether_get_escrowed_call", {"url": self.seller.url, "escrow_id": str(eid)})
        self.assertEqual((call["body"], call["bodyMatchesReceipt"], call["receipt"]), (self.seller.answer.decode(), True, {"verified": True}))
        check = kit.call("aether_dispute_call", {"escrow_id": str(eid), "claim": "nothing", "check_only": True})
        self.assertEqual((check["httpStatus"], check["arbiter"]), (200, self.arbiter.address))
        _, body = self.seller.arbiter_seen[-1]
        self.assertEqual((body["receipt"], body["method"], body["requestHash"], body["claim"]),
                         (self.seller.calls[eid]["receipt"], "POST", hash_hex(self.BODY), "nothing"))
        self.assertTrue(body["offer"])
        self.assertEqual(kit.spending_status()["spentLast24h"], "0.02 AETH", "a free check spends nothing")
        self.assertEqual(kit.call("aether_dispute_call", {"escrow_id": str(eid), "claim": "slow", "check_only": True})["error"]["code"],
                         "INVALID_ARGUMENT")
        done = kit.call("aether_release_call_escrow", {"escrow_id": eid})
        self.assertEqual((done["status"], done["escrowId"]), ("confirmed", eid))
        self.assertEqual(kit.call("aether_release_call_escrow", {"escrow_id": eid})["error"]["code"], "ESCROW_NOT_FOUND")
        self.assertEqual(kit.call("aether_release_call_escrow", {"escrow_id": "x"})["error"]["code"], "INVALID_ARGUMENT")
        # A refusal locks nothing and spends nothing.
        self.known.clear()
        out = kit.call("aether_call_paid_api", {"url": self.seller.url, "max_amount": "0.05 AETH", "method": "POST", "escrow": True})
        self.assertEqual(out["error"]["code"], "ARBITER_NOT_KNOWN")
        self.assertEqual(kit.spending_status()["spentLast24h"], "0.02 AETH")


class PickArbiterTest(unittest.TestCase):
    def test_mainnets_arbiter_is_known(self):
        req = json.loads(json.dumps(V["offers"][0]["requirements"]))
        known = jobs.KNOWN_ARBITERS["aether-1"][0]["address"]
        with self.assertRaises(PaymentError) as e:
            pick_arbiter(read_escrow_offer(req), "aether-1")
        self.assertEqual(e.exception.code, "ARBITER_NOT_KNOWN")
        req["extra"]["arbiters"].append(known)
        self.assertEqual(pick_arbiter(read_escrow_offer(req), "aether-1"), known)
        self.assertEqual(pick_arbiter(read_escrow_offer(req), "aether-1", req["extra"]["arbiters"][0]), req["extra"]["arbiters"][0])


if __name__ == "__main__":
    unittest.main()
