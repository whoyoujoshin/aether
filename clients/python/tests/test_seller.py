"""The Python seller kit, against a fake chain and real HTTP (WSGI) plus a driven ASGI app."""

import asyncio
import base64
import hashlib
import json
import os
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.request
from wsgiref.simple_server import WSGIRequestHandler, make_server

from aether_client import (PUBKEY_TYPE_URL, WITHDRAW_PATH, AetherClient, FileLedger, Key, Paywall, PaymentError, build_send,
                           create_receipt_delegation, delegation_signing_message, deposit_memo, fetch_paid, memo_for, memo_payment_header, service_slug,
                           prepaid_payment_header, receipt_signing_message, signing_message, verify_receipt, withdraw_prepaid)
from aether_client.proto import Writer, first
from aether_client.rpc import RpcError

CHAIN = "aether-testnet-1"


class FakeChain:
    """A node that knows the transactions tests put in blocks, over the client's JSON-RPC."""

    def __init__(self):
        self.txs, self.broadcasts, self.seq = {}, [], 4
        self.stored = {}  # address -> pubkey stored on the account
        self.account_info_error = False
        self.on_broadcast = lambda tx: {"code": 0}

    def call(self, method, params=None):
        params = params or {}
        if method == "tx":
            h = base64.b64decode(params["hash"]).hex().upper()
            if h not in self.txs:
                raise RpcError(f"tx: tx ({h}) not found", -32603)
            return self.txs[h]
        if method == "abci_query":
            if params.get("path") == "/cosmos.auth.v1beta1.Query/AccountInfo" and self.account_info_error:
                raise RpcError("abci_query: node down", -32603)
            info = Writer()
            if params.get("path") == "/cosmos.auth.v1beta1.Query/AccountInfo":
                addr = first(bytes.fromhex(params.get("data") or ""), 1, b"")
                pub = self.stored.get(addr.decode() if isinstance(addr, bytes) else "")
                if pub:
                    info.message(2, Writer().string(1, PUBKEY_TYPE_URL).bytes(2, Writer().bytes(1, pub).finish()).finish())
            body = info.uint64(3, 9).uint64(4, self.seq).finish()
            return {"response": {"code": 0, "value": base64.b64encode(Writer().message(1, body).finish()).decode()}}
        if method == "broadcast_tx_sync":
            tx = base64.b64decode(params["tx"])
            self.broadcasts.append(tx)
            r = self.on_broadcast(tx)
            return {"code": r.get("code", 0), "codespace": r.get("codespace", ""), "log": r.get("log", ""), "hash": ""}
        raise AssertionError("unexpected " + method)

    def client(self):
        c = AetherClient("http://node", CHAIN)
        c.rpc.call = self.call
        return c

    def pay(self, to, uaeth, memo, code=0, sender=None, denom="uaeth"):
        sender = sender or Key.random()
        s = build_send(sender, chain_id=CHAIN, account_number=1, sequence=0, to=to, amount_uaeth=uaeth, memo=memo, denom=denom)
        self.include(s.tx_bytes, s.hash, code, [(sender.address, to, uaeth)], denom)
        return s.hash

    def include(self, tx_bytes, h, code=0, transfers=(), denom="uaeth"):
        events = [{"type": "transfer", "attributes": [{"key": "sender", "value": a}, {"key": "recipient", "value": b},
                                                      {"key": "amount", "value": f"{n}{denom}"}]} for a, b, n in transfers]
        self.txs[h] = {"hash": h, "height": "7", "tx": base64.b64encode(tx_bytes).decode(),
                       "tx_result": {"code": code, "log": "failed" if code else "", "events": events}}


class _Quiet(WSGIRequestHandler):
    def log_message(self, *args):
        pass


class Seller:
    def __init__(self, payout=False, ledger="", fail_with=None, receipts=False, response=None,
                 price="0.01 AETH", min_deposit="0.03 AETH", usdc_channel=None):
        self.chain = FakeChain()
        self.client = self.chain.client()
        self.seller = Key.random()
        self.t = time.time()
        self.pw = Paywall(self.client, self.seller.address, price, name="Weather", description="forecasts",
                          prepaid_ledger=ledger, min_deposit=min_deposit, payout_key=Key.random() if payout else None,
                          receipt_key=self.seller if receipts else None, usdc_channel=usdc_channel, now=lambda: self.t)
        self.served = []

        def app(environ, start_response):
            p = environ.get("aether.payment")
            if p:
                self.served.append(p)
            body = environ["wsgi.input"].read(int(environ.get("CONTENT_LENGTH") or 0))
            start_response(f"{fail_with or 200} X", [("Content-Type", "application/json")])
            if response is not None:
                return response
            return [json.dumps({"path": environ["PATH_INFO"], "body": body.decode()}).encode()]

        self.httpd = make_server("127.0.0.1", 0, self.pw.wsgi(app, free=["/health"]), handler_class=_Quiet)
        self.url = f"http://127.0.0.1:{self.httpd.server_port}"
        threading.Thread(target=self.httpd.serve_forever, daemon=True).start()

    def close(self):
        self.httpd.shutdown()
        self.httpd.server_close()

    def request(self, path, headers=None, method="GET", body=None):
        req = urllib.request.Request(self.url + path, data=body, method=method, headers=headers or {})
        try:
            with urllib.request.urlopen(req) as r:
                return r.status, dict(r.headers), r.read()
        except urllib.error.HTTPError as e:
            return e.code, dict(e.headers), e.read()

    def error(self, *a, **k):
        return json.loads(self.request(*a, **k)[2])["error"]

    def signed(self, key, request_id, path="/forecast", body=b"", deposit="", max_price=10_000, host=None):
        return prepaid_payment_header(key, network=CHAIN, pay_to=self.seller.address, host=host or f"127.0.0.1:{self.httpd.server_port}",
                                      method="POST", path=path, body=body, max_price=max_price, timestamp=int(self.t),
                                      request_id=request_id, deposit_tx=deposit)

    def signed_for(self, key, account, request_id, body=b""):
        """A prepaid header signed by key for account, which may be another account the key was rotated onto."""
        host = f"127.0.0.1:{self.httpd.server_port}"
        fields = dict(network=CHAIN, pay_to=self.seller.address, host=host, method="POST", path="/forecast", body=body,
                      max_price=10_000, timestamp=int(self.t), request_id=request_id, deposit_tx="")
        payload = {"account": account, "pubKey": base64.b64encode(key.public_key).decode(), "timestamp": fields["timestamp"],
                   "requestId": request_id, "maxPrice": "10000",
                   "signature": base64.b64encode(key.sign(signing_message(**fields))).decode()}
        return base64.b64encode(json.dumps({"x402Version": 1, "scheme": "aether-prepaid", "network": CHAIN, "payload": payload},
                                           separators=(",", ":")).encode()).decode()


class SellerTest(unittest.TestCase):
    def setUp(self):
        self.s = None

    def tearDown(self):
        if self.s:
            self.s.close()

    def test_quote_manifest_and_free_paths(self):
        s = self.s = Seller(payout=True)
        status, _, body = s.request("/forecast")
        self.assertEqual(status, 402)
        q = json.loads(body)
        self.assertEqual([a["scheme"] for a in q["accepts"]], ["aether-memo", "aether-prepaid"])
        self.assertTrue(q["accepts"][0]["extra"]["invoice"].startswith("x402-"))
        self.assertEqual(q["accepts"][1]["extra"]["withdrawPath"], WITHDRAW_PATH)
        self.assertEqual(s.request("/health")[0], 200)
        m = json.loads(s.request("/.well-known/x402")[2])
        self.assertEqual(m, {"x402Version": 1, "name": "Weather", "description": "forecasts", "network": CHAIN,
                             "payTo": s.seller.address, "price": "10000", "priceAeth": "0.01",
                             "asset": "uaeth", "symbol": "AETH", "priceAmount": "0.01",
                             "schemes": ["aether-memo", "aether-prepaid"], "minDeposit": "30000", "withdrawPath": WITHDRAW_PATH})
        self.assertEqual(q["accepts"][0]["extra"]["amountAeth"], "0.01")
        self.assertEqual(q["accepts"][0]["extra"]["symbol"], "AETH")

    def test_usdc_priced_paywall_charges_only_usdc(self):
        with self.assertRaisesRegex(ValueError, "min_deposit is in AETH but the price is in USDC"):
            Paywall(FakeChain().client(), Key.random().address, "0.05 USDC", usdc_channel="channel-3",
                    prepaid_ledger="", min_deposit="0.1 AETH")
        with self.assertRaisesRegex(ValueError, 'unknown unit "USDC"'):
            Paywall(FakeChain().client(), Key.random().address, "0.05 USDC")

        s = self.s = Seller(price="0.05 USDC", min_deposit="0.1 USDC", usdc_channel="channel-3", receipts=True)
        denom = s.pw.asset.denom
        self.assertRegex(denom, r"^ibc/[0-9A-F]{64}$")
        status, _, body = s.request("/forecast")
        self.assertEqual(status, 402)
        q = json.loads(body)
        a = q["accepts"][0]
        self.assertEqual(a["asset"], denom)
        self.assertEqual(a["maxAmountRequired"], "50000")
        self.assertEqual(a["extra"]["symbol"], "USDC")
        self.assertEqual(a["extra"]["amount"], "0.05")
        self.assertNotIn("amountAeth", a["extra"])
        self.assertNotIn(" uaeth", a["extra"]["instructions"])
        self.assertEqual(q["accepts"][1]["extra"]["minDeposit"], "100000")
        self.assertIn("50000uusdc (0.05 USDC)", q["message"])

        m = json.loads(s.request("/.well-known/x402")[2])
        self.assertEqual((m["asset"], m["symbol"], m["priceAmount"], m["price"]), (denom, "USDC", "0.05", "50000"))
        self.assertNotIn("priceAeth", m)

        invoice = a["extra"]["invoice"]

        def present(h):
            return s.request("/forecast", headers={"X-PAYMENT": memo_payment_header(CHAIN, invoice, h)})
        # The same number of uaeth is not a USDC payment.
        in_aeth = s.chain.pay(s.seller.address, 50_000, memo_for(invoice))
        self.assertEqual(json.loads(present(in_aeth)[2])["error"], "insufficient_payment")
        h = s.chain.pay(s.seller.address, 50_000, memo_for(invoice), denom=denom)
        status, headers, _ = present(h)
        self.assertEqual(status, 200)
        receipt = json.loads(base64.b64decode(headers["X-PAYMENT-RECEIPT"]))
        self.assertEqual(receipt["amount"], f"50000{denom}", "a USDC receipt can't be read as uaeth")

        # Prepaid deposits count USDC only.
        agent = Key.random()

        def post(header):
            return s.request("/forecast", headers={"X-PAYMENT": header}, method="POST", body=b"")
        aeth_deposit = s.chain.pay(s.seller.address, 200_000, deposit_memo("weather", agent.address))
        self.assertEqual(json.loads(post(s.signed(agent, "r1", deposit=aeth_deposit, max_price=50_000))[2])["error"], "insufficient_payment")
        deposit = s.chain.pay(s.seller.address, 200_000, deposit_memo("weather", agent.address), denom=denom)
        self.assertEqual(post(s.signed(agent, "r1", deposit=deposit, max_price=50_000))[0], 200)
        self.assertEqual(s.served[-1].balance_uaeth, 150_000, "balances are in uusdc")
        self.assertEqual(json.loads(post(s.signed(agent, "r2", max_price=49_999))[2])["error"], "price_above_signed_max")

    def test_deposit_memo_names_the_service(self):
        # slugged as Go's paywall.ServiceSlug and the TS serviceSlug
        self.assertEqual(deposit_memo("weather", "aether1x"), "prepaid:weather:aether1x")
        for name, want in [("Aether block clock", "aether-block-clock"), ("  Weather!! API ", "weather-api"),
                           ("v1.2_beta", "v1.2_beta"), ("!!!", "")]:
            self.assertEqual(service_slug(name), want)

    def test_memo_is_the_invoices_sha256(self):
        # the same value is pinned in the Go and TS tests
        self.assertEqual(memo_for("x402-AAAA"), "93966cdf82d25a9e7c939d63256d384c7cf1e3d082e497f66c524c8379373d8e")

    def test_memo_payment_served_once(self):
        s = self.s = Seller()
        inv = json.loads(s.request("/forecast")[2])["accepts"][0]["extra"]["invoice"]

        def present(h, invoice=inv, path="/forecast"):
            return s.request(path, {"X-PAYMENT": memo_payment_header(CHAIN, invoice, h)})
        unseen = s.chain.pay(s.seller.address, 10_000, memo_for(inv))
        del s.chain.txs[unseen]
        status, headers, body = present(unseen)
        self.assertEqual(json.loads(body)["error"], "payment_not_confirmed")
        self.assertEqual(json.loads(body)["accepts"][0]["extra"]["invoice"], inv)
        self.assertEqual(headers.get("Retry-After"), "10")

        h = s.chain.pay(s.seller.address, 10_000, memo_for(inv))
        status, headers, _ = present(h)
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(base64.b64decode(headers["X-PAYMENT-RESPONSE"]))["transaction"], h)
        self.assertEqual(s.served[0].scheme, "aether-memo")
        self.assertEqual(json.loads(present(h)[2])["error"], "invoice_already_redeemed")
        self.assertEqual(json.loads(present(h, path="/other")[2])["error"], "invoice_for_other_resource")

        inv2 = json.loads(s.request("/forecast")[2])["accepts"][0]["extra"]["invoice"]
        for h2, want in [(s.chain.pay(s.seller.address, 9_999, memo_for(inv2)), "insufficient_payment"),
                         (s.chain.pay(s.seller.address, 10_000, "other"), "memo_mismatch"),
                         # the invoice itself in the memo (old clients) is a bearer token on chain: refused
                         (s.chain.pay(s.seller.address, 10_000, inv2), "memo_mismatch"),
                         (s.chain.pay(s.seller.address, 10_000, memo_for(inv2), code=5), "payment_failed")]:
            self.assertEqual(json.loads(present(h2, inv2)[2])["error"], want)
        # change a middle character: the last one of a 61-byte invoice carries only
        # padding bits, so changing it can leave the same bytes (and a valid MAC)
        i = len(inv2) // 2
        forged = inv2[:i] + ("B" if inv2[i] == "A" else "A") + inv2[i + 1:]
        self.assertEqual(json.loads(present(h, forged)[2])["error"], "invalid_invoice")
        s.t += 25 * 3600
        self.assertEqual(json.loads(present(s.chain.pay(s.seller.address, 10_000, memo_for(inv2)), inv2)[2])["error"], "invoice_expired")

    def test_failed_response_frees_the_payment(self):
        s = self.s = Seller(fail_with=503)
        inv = json.loads(s.request("/forecast")[2])["accepts"][0]["extra"]["invoice"]
        h = {"X-PAYMENT": memo_payment_header(CHAIN, inv, s.chain.pay(s.seller.address, 10_000, memo_for(inv)))}
        self.assertEqual(s.request("/forecast", h)[0], 503)
        self.assertEqual(s.request("/forecast", h)[0], 503)

    def test_prepaid_sign_in_follows_the_stored_key(self):
        s = self.s = Seller()
        owner, nxt = Key.random(), Key.random()
        dep = s.chain.pay(s.seller.address, 50_000, deposit_memo("weather", owner.address))
        self.assertEqual(s.request("/forecast", {"X-PAYMENT": s.signed(owner, "r1", deposit=dep)}, "POST")[0], 200,
                         "nothing stored: its own key")

        s.chain.stored[owner.address] = nxt.public_key
        status, _, body = s.request("/forecast", {"X-PAYMENT": s.signed_for(owner, owner.address, "r2")}, "POST")
        refused = json.loads(body)
        self.assertEqual(refused["error"], "invalid_signature")
        self.assertIn("does not sign for account", refused["message"])

        status, _, _ = s.request("/forecast", {"X-PAYMENT": s.signed_for(nxt, owner.address, "r3")}, "POST")
        self.assertEqual(status, 200, "the new key signs for the account")
        self.assertEqual(s.served[-1].payer, owner.address)

        s.chain.account_info_error = True
        status, _, body = s.request("/forecast", {"X-PAYMENT": s.signed_for(nxt, owner.address, "r4")}, "POST")
        refused = json.loads(body)
        self.assertEqual(refused["error"], "payment_not_confirmed", "a node that can't answer refuses")
        self.assertIn("retry", refused["message"])

    def test_receipts_follow_the_payees_stored_key(self):
        chain = FakeChain()
        client = chain.client()
        payee, nxt = Key.random(), Key.random()

        class Stored:
            def account_pub_key(self, a):
                return nxt.public_key if a == payee.address else None

        with self.assertRaisesRegex(ValueError, "receipts wouldn't verify"):
            Paywall(client, payee.address, "0.01 AETH", receipt_key=payee, account_keys=Stored())
        Paywall(client, payee.address, "0.01 AETH", receipt_key=nxt, account_keys=Stored())

        # The default lookup is the client. A stored new key lets that key sign receipts.
        chain.stored[payee.address] = nxt.public_key
        Paywall(client, payee.address, "0.01 AETH", receipt_key=nxt)
        with self.assertRaisesRegex(ValueError, "receipts wouldn't verify"):
            Paywall(client, payee.address, "0.01 AETH", receipt_key=payee)

    def test_prepaid(self):
        s = self.s = Seller()
        agent = Key.random()
        body = b'{"q":1}'

        def post(header, b=body):
            return s.request("/forecast", {"X-PAYMENT": header, "Content-Type": "application/json"}, "POST", b)
        self.assertEqual(json.loads(post(s.signed(agent, "r0", body=body))[2])["error"], "insufficient_balance")
        dep = s.chain.pay(s.seller.address, 50_000, deposit_memo("weather", agent.address))
        status, _, out = post(s.signed(agent, "r1", body=body, deposit=dep))
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(out)["body"], '{"q":1}', "the app still reads the body")
        self.assertEqual(s.served[-1].balance_uaeth, 40_000)
        self.assertEqual(post(s.signed(agent, "r2", body=body, deposit=dep))[0], 200)
        self.assertEqual(s.served[-1].balance_uaeth, 30_000)
        self.assertEqual(json.loads(post(s.signed(agent, "r2", body=body))[2])["error"], "invoice_already_redeemed")
        for header, want in [(s.signed(agent, "r3", body=b'{"q":2}'), "invalid_signature"),
                             (s.signed(agent, "r3", body=body, path="/other"), "invalid_signature"),
                             (s.signed(agent, "r3", body=body, host="evil.example"), "invalid_signature"),
                             (s.signed(agent, "r3", body=body, max_price=9_999), "price_above_signed_max")]:
            self.assertEqual(json.loads(post(header)[2])["error"], want)
        other = Key.random()
        theirs = s.chain.pay(s.seller.address, 50_000, deposit_memo("weather", other.address))
        self.assertEqual(post(s.signed(agent, "r4", body=body, deposit=theirs))[0], 200)
        self.assertEqual(s.served[-1].balance_uaeth, 20_000, "charged from its own balance, not credited")
        self.assertEqual(post(s.signed(other, "o1", body=body))[0], 200)
        self.assertEqual(s.served[-1].balance_uaeth, 40_000)
        # a deposit for another service paying the same address, or naming none, credits nothing here (GHSA-xm9h-23fw-7c6c)
        for i, memo in enumerate([deposit_memo("pulse", other.address), "prepaid:" + other.address]):
            dep = s.chain.pay(s.seller.address, 50_000, memo)
            self.assertEqual(json.loads(post(s.signed(other, f"x{i}", body=body, deposit=dep))[2])["error"], "invalid_deposit")
        s.t += 600
        stale = s.signed(agent, "r5", body=body)
        s.t -= 600
        self.assertEqual(json.loads(post(stale)[2])["error"], "stale_request")

    def test_withdrawals(self):
        path = os.path.join(tempfile.mkdtemp(), "ledger.json")
        s = self.s = Seller(payout=True, ledger=path)
        agent = Key.random()
        dep = s.chain.pay(s.seller.address, 50_000, deposit_memo("weather", agent.address))
        self.assertEqual(s.request("/q", {"X-PAYMENT": s.signed(agent, "r1", path="/q", deposit=dep)}, "POST")[0], 200)

        s.chain.on_broadcast = lambda tx: {"code": 5, "codespace": "sdk", "log": "insufficient funds"}
        with self.assertRaises(PaymentError) as e:
            withdraw_prepaid(s.client, agent, s.url, withdrawal_id="w1", allow_private=True)
        self.assertEqual(e.exception.code, "WITHDRAWAL_FAILED")
        self.assertEqual(FileLedger(path).balance(agent.address), 40_000)

        def reset(tx):
            raise OSError("connection reset")
        s.chain.on_broadcast = reset
        first = withdraw_prepaid(s.client, agent, s.url + "/any", withdrawal_id="w1", allow_private=True)
        self.assertEqual((first.status, first.amount_uaeth, first.balance_uaeth), ("pending", 40_000, 0))
        s.chain.on_broadcast = lambda tx: {"code": 0}
        second = withdraw_prepaid(s.client, agent, s.url, withdrawal_id="w1", allow_private=True)
        self.assertEqual(second.tx_hash, first.tx_hash)
        self.assertEqual(s.chain.broadcasts[-1], s.chain.broadcasts[-2], "the same bytes, never a second payout")
        s.chain.include(s.chain.broadcasts[-1], first.tx_hash)
        self.assertEqual(withdraw_prepaid(s.client, agent, s.url, withdrawal_id="w1", allow_private=True).status, "confirmed")
        n = len(s.chain.broadcasts)
        self.assertEqual(withdraw_prepaid(s.client, agent, s.url, withdrawal_id="w1", allow_private=True).status, "confirmed")
        self.assertEqual(len(s.chain.broadcasts), n)
        with self.assertRaises(PaymentError) as e:
            withdraw_prepaid(s.client, agent, s.url, withdrawal_id="w2", allow_private=True)
        self.assertEqual(e.exception.code, "INSUFFICIENT_PREPAID_BALANCE")
        with self.assertRaises(PaymentError) as e:
            withdraw_prepaid(s.client, agent, s.url, amount="0.03 AETH", withdrawal_id="w1", allow_private=True)
        self.assertEqual(e.exception.code, "IDEMPOTENCY_CONFLICT")

    def test_python_buyer_pays_python_seller(self):
        s = self.s = Seller()
        buyer = Key.random()
        amount = {"n": 10_000}

        def include(tx):
            s.chain.include(tx, hashlib.sha256(tx).hexdigest().upper(), 0, [(buyer.address, s.seller.address, amount["n"])])
            return {"code": 0}
        s.chain.on_broadcast = include
        r = fetch_paid(s.client, buyer, s.url + "/forecast", max_amount="0.01 AETH", confirm_timeout=5, allow_private=True)
        self.assertEqual((r.status, r.response.status), ("paid", 200))
        amount["n"] = 50_000
        r = fetch_paid(s.client, buyer, s.url + "/forecast", max_amount="0.01 AETH", prepay="0.05 AETH", request_id="p1", confirm_timeout=5, allow_private=True)
        self.assertEqual(r.balance_uaeth, 40_000)
        r = fetch_paid(s.client, buyer, s.url + "/forecast", max_amount="0.01 AETH", prepay="0.05 AETH", request_id="p2", allow_private=True)
        self.assertEqual(r.balance_uaeth, 30_000)
        self.assertEqual([p.scheme for p in s.served], ["aether-memo", "aether-prepaid", "aether-prepaid"])

    def test_manifest_cant_redirect_the_withdrawal(self):
        s = self.s = Seller(payout=True)
        s.pw.manifest = lambda: {"x402Version": 1, "network": CHAIN, "payTo": s.seller.address, "withdrawPath": "@evil.example/w"}
        with self.assertRaises(PaymentError) as e:
            withdraw_prepaid(s.client, Key.random(), s.url, allow_private=True)
        self.assertEqual(e.exception.code, "PAYMENT_UNSUPPORTED")

    def _auto_include(self, s, buyer, amount):
        def include(tx):
            s.chain.include(tx, hashlib.sha256(tx).hexdigest().upper(), 0, [(buyer.address, s.seller.address, amount["n"])])
            return {"code": 0}
        s.chain.on_broadcast = include

    def test_receipts(self):
        s = self.s = Seller(receipts=True)
        buyer, amount = Key.random(), {"n": 10_000}
        self._auto_include(s, buyer, amount)
        r = fetch_paid(s.client, buyer, s.url + "/forecast/s%C3%A3o?x=1", method="POST", body=b'{"d":1}', max_amount="0.01 AETH", confirm_timeout=5, allow_private=True)
        self.assertTrue(r.receipt.verified, r.receipt.problem)
        self.assertEqual(r.receipt.receipt["path"], "/forecast/são")
        self.assertEqual(json.loads(r.response.body)["body"], '{"d":1}', "the app still reads the body")
        amount["n"] = 50_000
        p = fetch_paid(s.client, buyer, s.url + "/forecast", max_amount="0.01 AETH", prepay="0.05 AETH", request_id="p1", confirm_timeout=5, allow_private=True)
        self.assertTrue(p.receipt.verified, p.receipt.problem)
        self.assertEqual(p.receipt.receipt["payment"], "p1")

    def test_receipt_for_big_response_has_no_response_hash(self):
        big = [b"x" * (1 << 20) for _ in range(5)]
        s = self.s = Seller(receipts=True, response=big)
        buyer = Key.random()
        self._auto_include(s, buyer, {"n": 10_000})
        r = fetch_paid(s.client, buyer, s.url + "/big", max_amount="0.01 AETH", confirm_timeout=5, allow_private=True)
        self.assertEqual(len(r.response.body), 5 << 20)
        self.assertTrue(r.receipt.verified, r.receipt.problem)
        self.assertNotIn("responseHash", r.receipt.receipt)

    def test_receipt_key_must_be_the_payees(self):
        s = self.s = Seller()
        other = Key.random()
        with self.assertRaises(ValueError):
            Paywall(s.client, s.seller.address, "0.01 AETH", receipt_key=other)
        d = create_receipt_delegation(s.seller, other.address, int(time.time()) + 3600)
        Paywall(s.client, s.seller.address, "0.01 AETH", receipt_key=other, receipt_delegation=d)


class ReceiptVectors(unittest.TestCase):
    def test_same_bytes_as_go(self):
        v = json.loads((__import__("pathlib").Path(__file__).resolve().parents[2] / "testdata" / "vectors.json").read_text())["receipts"]
        self.assertEqual(receipt_signing_message(v["direct"]).hex(), v["directMessage"])
        self.assertEqual(receipt_signing_message(v["delegated"]).hex(), v["delegatedMessage"])
        d = v["delegated"]["delegation"]
        self.assertEqual(delegation_signing_message(d["payTo"], d["signer"], d["expires"]).hex(), v["delegationMessage"])
        self.assertIsNone(verify_receipt(v["direct"]))
        self.assertIsNone(verify_receipt(v["delegated"]))
        self.assertIsNotNone(verify_receipt({**v["direct"], "amount": "1"}))
        self.assertIn("line break", verify_receipt({**v["direct"], "path": v["direct"]["path"] + "\n" + v["direct"]["requestHash"]}))
        self.assertIn("hex", verify_receipt({**v["direct"], "requestHash": v["direct"]["requestHash"].upper()}))
        self.assertIsNotNone(verify_receipt({**v["delegated"], "at": d["expires"] + 1}))
        self.assertIsNotNone(verify_receipt({k: x for k, x in v["delegated"].items() if k != "delegation"}))


class AsgiTest(unittest.TestCase):
    def test_asgi_serves_prepaid_and_replays_the_body(self):
        chain = FakeChain()
        client = chain.client()
        seller, agent = Key.random(), Key.random()
        pw = Paywall(client, seller.address, "0.01 AETH", prepaid_ledger="", prepaid_service="weather")
        seen = {}

        async def app(scope, receive, send):
            msg = await receive()
            seen.update(body=msg["body"], payment=scope.get("aether"))
            await send({"type": "http.response.start", "status": 200, "headers": [(b"content-type", b"text/plain")]})
            await send({"type": "http.response.body", "body": b"ok"})
        mw = pw.asgi(app)
        dep = chain.pay(seller.address, 50_000, deposit_memo("weather", agent.address))
        body = b'{"q":1}'
        header = prepaid_payment_header(agent, network=CHAIN, pay_to=seller.address, host="svc.example", method="POST",
                                        path="/forecast", body=body, max_price=10_000, timestamp=int(time.time()),
                                        request_id="r1", deposit_tx=dep)

        async def run(h):
            sent, chunks = [], [{"type": "http.request", "body": body[:3], "more_body": True},
                                {"type": "http.request", "body": body[3:], "more_body": False}]

            async def receive():
                return chunks.pop(0) if chunks else {"type": "http.disconnect"}

            async def send(m):
                sent.append(m)
            scope = {"type": "http", "method": "POST", "path": "/forecast", "scheme": "http",
                     "headers": [(b"host", b"svc.example"), (b"x-payment", h.encode())]}
            await mw(scope, receive, send)
            return sent
        sent = asyncio.run(run(header))
        self.assertEqual(sent[0]["status"], 200)
        self.assertIn(b"x-payment-response", [k for k, _ in sent[0]["headers"]])
        self.assertEqual(seen["body"], body)
        self.assertEqual(seen["payment"].payer, agent.address)
        self.assertEqual(seen["payment"].balance_uaeth, 40_000)
        again = asyncio.run(run(header))
        self.assertEqual(again[0]["status"], 402)
        self.assertEqual(json.loads(again[1]["body"])["error"], "invoice_already_redeemed")

    def test_asgi_receipts(self):
        chain = FakeChain()
        client = chain.client()
        seller, agent = Key.random(), Key.random()
        pw = Paywall(client, seller.address, "0.01 AETH", prepaid_ledger="", prepaid_service="weather", receipt_key=seller)

        async def app(scope, receive, send):
            await receive()
            await send({"type": "http.response.start", "status": 200, "headers": [(b"content-type", b"text/plain")]})
            await send({"type": "http.response.body", "body": b"part1 ", "more_body": True})
            await send({"type": "http.response.body", "body": b"part2"})
        mw = pw.asgi(app)
        dep = chain.pay(seller.address, 50_000, deposit_memo("weather", agent.address))
        header = prepaid_payment_header(agent, network=CHAIN, pay_to=seller.address, host="svc.example", method="GET",
                                        path="/f", body=b"", max_price=10_000, timestamp=int(time.time()), request_id="r1", deposit_tx=dep)
        sent = []

        async def run():
            async def receive():
                return {"type": "http.request", "body": b"", "more_body": False}

            async def send(m):
                sent.append(m)
            await mw({"type": "http", "method": "GET", "path": "/f", "scheme": "http",
                      "headers": [(b"host", b"svc.example"), (b"x-payment", header.encode())]}, receive, send)
        asyncio.run(run())
        hdrs = dict(sent[0]["headers"])
        from aether_client import check_receipt, decode_receipt
        r = decode_receipt(hdrs[b"x-payment-receipt"].decode())
        self.assertIsNone(check_receipt(r, network=CHAIN, pay_to=seller.address, payer=agent.address, scheme="aether-prepaid",
                                        payment="r1", amount=10_000, method="GET", host="svc.example", path="/f",
                                        request_body=b"", status=200, response_body=b"part1 part2"))
        self.assertEqual(b"".join(m.get("body", b"") for m in sent[1:]), b"part1 part2")


if __name__ == "__main__":
    unittest.main()
