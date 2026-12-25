"""Shared x402 v2 conformance fixtures (clients/testdata/x402v2.json), also run by the TypeScript client."""

import base64
import json
import os
import unittest
from unittest.mock import patch

from aether_client import (AetherClient, Key, discover_resources, discover_search, exact_accept, fetch_exact,
                           inspect_receipt, parse_payment_required, parse_receipt, verify_receipt, x402_network)
from aether_client.x402 import ExactAetherScheme

HERE = os.path.dirname(__file__)
with open(os.path.join(HERE, "..", "..", "testdata", "x402v2.json")) as f:
    V = json.load(f)
with open(os.path.join(HERE, "..", "..", "testdata", "vectors.json")) as f:
    VECTORS = json.load(f)


class X402V2ConformanceTest(unittest.TestCase):
    def test_payment_required_header(self):
        parsed = parse_payment_required({"PAYMENT-REQUIRED": V["paymentRequiredHeader"]}, b"{}")
        self.assertEqual(parsed["x402Version"], 2)
        self.assertEqual(parsed["accepts"][0]["scheme"], "exact")
        self.assertEqual(parsed["accepts"][0]["network"], "cosmos:aether-1")
        self.assertEqual(parsed["accepts"][0]["payTo"], V["filters"]["payTo"])
        self.assertEqual(parsed["accepts"][0]["amount"], "1")

    def test_discovery_payload_and_filters(self):
        seen = []

        def fake(url, allow_private=False):
            seen.append(url)
            if "/discovery/search" in url:
                return V["discoverySearch"]
            return V["discovery"]

        with patch("aether_client.discovery._get_json", fake):
            listed = discover_resources("https://explorer.test", network=V["filters"]["network"], pay_to=V["filters"]["payTo"])
            self.assertEqual(listed["x402Version"], 2)
            self.assertEqual(listed["items"][0]["resource"], V["discovery"]["items"][0]["resource"])
            self.assertEqual(exact_accept(listed["items"][0], V["filters"]["network"])["scheme"], "exact")
            self.assertIn("network=cosmos%3Aaether-1", seen[0])
            self.assertIn("payTo=", seen[0])
            found = discover_search("hello", "https://explorer.test")
            self.assertEqual(found["resources"][0]["serviceName"], "hello")

    def test_receipt_header_verifies_and_reports_status(self):
        receipt, problem = parse_receipt(V["receiptHeader"])
        self.assertIsNone(problem)
        self.assertEqual(receipt["payTo"], V["receipt"]["payTo"])
        self.assertIsNone(verify_receipt(V["receipt"]))
        ok = inspect_receipt(V["receiptHeader"])
        self.assertTrue(ok.verified)
        self.assertIsNone(ok.problem)
        bad = inspect_receipt(V["errors"]["unreadableReceipt"])
        self.assertFalse(bad.verified)
        self.assertIn("base64 JSON", bad.problem)
        tampered = inspect_receipt({**V["receipt"], "amount": "1"})
        self.assertFalse(tampered.verified)

    def test_from_node_reads_the_chain_id(self):
        with patch("aether_client.client.Rpc") as rpc_cls:
            rpc_cls.return_value.chain_id.return_value = "aether-rc-dev"
            client = AetherClient.from_node("http://node.test")
            self.assertEqual(client.chain_id, "aether-rc-dev")
            with self.assertRaisesRegex(ValueError, "chain aether-rc-dev"):
                AetherClient.from_node("http://node.test", chain_id="aether-1")

    def test_network_mismatch_names_the_devnet_fix(self):
        key = Key.from_mnemonic(VECTORS["key"]["mnemonic"])
        client = AetherClient("http://127.0.0.1:1", "aether-1")
        scheme = ExactAetherScheme(client, key)
        with self.assertRaisesRegex(ValueError, "from_node|chain_id"):
            scheme.create_payment_payload({
                "scheme": "exact", "network": "cosmos:aether-rc-dev", "asset": "uaeth", "amount": "1",
                "payTo": V["filters"]["payTo"], "maxTimeoutSeconds": 60,
            })
        self.assertEqual(x402_network("aether-1"), "cosmos:aether-1")

    def test_fetch_exact_pays_and_reads_settlement(self):
        key = Key.from_mnemonic(VECTORS["key"]["mnemonic"])
        client = AetherClient("http://127.0.0.1:1", "aether-1")
        client.account_info = lambda address: (7, 3)
        client.latest_height = lambda: 100
        client.fee = lambda gas, denom="uaeth": None
        paid = {"n": 0}

        def fake_http(method, url, body, headers, allow_private):
            from aether_client.paywall import HttpResponse
            if "PAYMENT-SIGNATURE" not in headers:
                return HttpResponse(402, {"PAYMENT-REQUIRED": V["paymentRequiredHeader"]}, b"{}")
            paid["n"] += 1
            settle = base64.b64encode(json.dumps({"success": True, "transaction": "ABC", "network": "cosmos:aether-1", "amount": "1"}).encode()).decode()
            return HttpResponse(200, {"PAYMENT-RESPONSE": settle}, b"hello")

        with patch("aether_client.x402._http", fake_http):
            result = fetch_exact(client, key, "https://explorer.aethchain.org/svc/hello/", max_amount="0.01 AETH")
        self.assertEqual(paid["n"], 1)
        self.assertEqual(result["status"], "paid")
        self.assertEqual(result["tx_hash"], "ABC")
        self.assertEqual(result["response"].status, 200)


if __name__ == "__main__":
    unittest.main()
