"""clients/testdata/lightclient.json: every answer in it is what the chain's own
Go code gives (CometBFT's light verifier and client, the SDK store's proof
runtime), on a synthetic chain and on a recorded devnet."""

import base64
import json
import os
import pathlib
import unittest

from aether_client import (AetherClient, LightClient, LightClientError, account_store_key, balance_store_key,
                           decode_stored_account, decode_stored_balance, decode_stored_rotation, header_hash,
                           parse_light_block, parse_store_proof, rotation_store_key, validators_hash, verify_light_block,
                           verify_store_proof)
from aether_client.tendermint import parse_time, to_hex, total_power, vote_sign_bytes

FILE = json.loads((pathlib.Path(__file__).resolve().parents[2] / "testdata" / "lightclient.json").read_text())
CHAINS = {"synthetic": FILE["synthetic"], "solo": FILE["solo"], "devnet": FILE["devnet"]}
PROOFS = FILE["proofs"]


def light(b):
    return parse_light_block(b["commit"], b["validators"])


BLOCKS = {name: {b["height"]: light(b) for b in c["blocks"]} for name, c in CHAINS.items()}
HASHES = {name: {h["height"]: h for h in c["hashes"]} for name, c in CHAINS.items()}


def outcome(fn) -> str:
    """The code a call is refused with, or "ok"."""
    try:
        fn()
        return "ok"
    except LightClientError as e:
        return e.code


class VectorNode:
    """A node that serves the vectors' blocks and proofs, and whatever a test swaps in."""

    def __init__(self, blocks, proofs=None):
        self.blocks = dict(blocks)
        self.proofs = dict(proofs or {})
        self.latest = max(blocks)
        self.asked = []

    def latest_height(self):
        return self.latest

    def light_block(self, height):
        self.asked.append(height)
        return self.blocks[height]

    def store_proof(self, store, key, height):
        return self.proofs[(store, key.hex(), height)]


class Headers(unittest.TestCase):
    def test_hashes_and_signing_bytes_match_cometbft(self):
        for name, chain in CHAINS.items():
            self.assertEqual(len(chain["hashes"]), len(chain["blocks"]))
            signed = 0
            for h in chain["hashes"]:
                b = BLOCKS[name][h["height"]]
                self.assertEqual(to_hex(header_hash(b.header)), h["headerHash"], f"{name} header {h['height']}")
                self.assertEqual(to_hex(validators_hash(b.validators)), h["validatorsHash"])
                self.assertEqual(str(total_power(b.validators)), h["totalPower"])
                for i, want in enumerate(h.get("signBytes") or []):
                    if want:
                        self.assertEqual(to_hex(vote_sign_bytes(chain["chainId"], b.commit, i)), want.upper())
                        signed += 1
            self.assertGreater(signed, 0)

    def test_every_block_follows_from_the_one_before(self):
        for name, chain in CHAINS.items():
            blocks = BLOCKS[name]
            heights = sorted(blocks)
            now = blocks[heights[-1]].header.time // 10**9 + 60
            for a, b in zip(heights, heights[1:]):
                verify_light_block(chain["chainId"], blocks[a], blocks[b], 86400, now)
        # The recording crosses epoch boundaries where voting power moved.
        self.assertGreaterEqual(len({validators_hash(b.validators) for b in BLOCKS["devnet"].values()}), 3)

    def test_cases(self):
        seen = set()
        for name, chain in CHAINS.items():
            for c in chain["cases"]:
                with self.subTest(chain=name, case=c["name"]):
                    # A forged block may already be refused when it is read.
                    got = outcome(lambda: verify_light_block(
                        chain["chainId"], BLOCKS[name][c["trusted"]],
                        light(c["block"]) if c.get("block") else BLOCKS[name][c["height"]],
                        c["trustingPeriodSeconds"], c["now"], c["maxClockDriftSeconds"]))
                    self.assertEqual(got, c["expect"])
                    seen.add(got)
        for code in ("ok", "bad_signature", "insufficient_voting_power", "insufficient_trust", "trust_expired",
                     "header_hash_mismatch"):
            self.assertIn(code, seen)

    def test_client_scenarios(self):
        for name, chain in CHAINS.items():
            for s in chain["scenarios"]:
                with self.subTest(chain=name, scenario=s["name"]):
                    node = VectorNode(BLOCKS[name])

                    def run():
                        for h, case_name in (s.get("overrides") or {}).items():
                            forged = next(c for c in chain["cases"] if c["name"] == case_name)
                            node.blocks[int(h)] = light(forged["block"])
                        client = LightClient(s["trust"], HASHES[name][s["trust"]]["headerHash"], chain_id=chain["chainId"],
                                             provider=node, trusting_period_seconds=s["trustingPeriodSeconds"],
                                             now=lambda: s["now"])
                        header = client.verify_header(s["target"])
                        self.assertEqual(header.height, s["target"])
                        self.assertEqual(header.hash, HASHES[name][s["target"]]["headerHash"])
                        self.assertEqual(header.chain_id, chain["chainId"])
                        self.assertEqual(client.latest_trusted().height, max(s["trust"], s["target"]))
                        before = len(node.asked)  # a second time, nothing is fetched
                        client.verify_header(s["target"])
                        self.assertEqual(len(node.asked), before)

                    self.assertEqual(outcome(run), s["expect"])

    def test_the_client_skips_where_it_can_and_bisects_where_it_must(self):
        chain = CHAINS["synthetic"]
        node = VectorNode(BLOCKS["synthetic"])
        hash_at = lambda h: HASHES["synthetic"][h]["headerHash"]  # noqa: E731
        now = chain["scenarios"][0]["now"]
        client = LightClient(2, hash_at(2), chain_id=chain["chainId"], provider=node, now=lambda: now)
        client.verify_header(10)  # one validator set: one step
        self.assertEqual(node.asked, [2, 10])
        client.verify_header(40)  # every validator at 10 is gone by 40: blocks in between are needed
        self.assertTrue(4 < len(node.asked) < 20, node.asked)
        self.assertEqual(client.latest_trusted().height, 40)
        asked = len(node.asked)  # a height between two trusted ones is verified from the one below it
        self.assertEqual(client.verify_header(12).hash, hash_at(12))
        self.assertGreater(len(node.asked), asked)

    def test_times_parse_to_the_nanosecond(self):
        self.assertEqual(parse_time("1970-01-01T00:00:00Z"), 0)
        self.assertEqual(parse_time("2026-12-05T06:00:06.000000001Z"), 1796450406 * 10**9 + 1)
        self.assertEqual(parse_time("2026-12-25T14:38:13.1222Z"), 1798209493 * 10**9 + 122_200_000)
        self.assertEqual(parse_time("0001-01-01T00:00:00Z"), -62135596800 * 10**9)
        for bad in ("2026-12-05T06:00:06", "2026-12-05T06:00:06+01:00", "2026-13-05T06:00:06Z", "x", 5):
            with self.assertRaises(LightClientError):
                parse_time(bad)


def key_for(p) -> bytes:
    if p["kind"] == "balance":
        return balance_store_key(p["address"], p["denom"])
    return account_store_key(p["address"]) if p["kind"] == "account" else rotation_store_key(p["address"])


class Proofs(unittest.TestCase):
    def check_result(self, p, value: bytes):
        want = p["result"]
        self.assertEqual(bool(value), want["exists"], p["name"])
        if p["kind"] == "balance":
            self.assertEqual(str(decode_stored_balance(value)), want["amount"])
        if p["kind"] == "account":
            acc = decode_stored_account(value)
            self.assertEqual(acc is not None, want["exists"])
            if acc:
                self.assertEqual(acc.type_url, want["typeUrl"])
                self.assertEqual((acc.pub_key or b"").hex(), want.get("pubKey", ""))
                self.assertEqual(str(acc.account_number), want["accountNumber"])
                self.assertEqual(str(acc.sequence), want["sequence"])
        if p["kind"] == "rotation":
            r = decode_stored_rotation(value)
            self.assertEqual(str(r.nonce), want["nonce"])
            self.assertEqual(str(r.recovery_nonce), want["recoveryNonce"])
            self.assertEqual(r.pending_rotation.new_pubkey.hex() if r.pending_rotation else "", want.get("pendingPubKey", ""))
            self.assertEqual(str(r.pending_rotation.apply_height) if r.pending_rotation else "", want.get("pendingHeight", ""))

    def test_every_proof(self):
        for p in PROOFS:
            with self.subTest(proof=p["name"]):
                def run():
                    proof = parse_store_proof(p["response"])
                    self.assertEqual(proof.height, p["height"])
                    verify_store_proof(bytes.fromhex(p["appHash"]), p["store"], bytes.fromhex(p["key"]), proof)
                    if p.get("result"):
                        self.check_result(p, proof.value)
                self.assertEqual(outcome(run), p["expect"])
                if p.get("recorded"):
                    self.assertEqual(key_for(p).hex(), p["key"], "the store key, as the chain builds it")

    def test_the_vectors_hold_every_kind_of_proof(self):
        ok = [p for p in PROOFS if p["expect"] == "ok" and p.get("result")]
        for kind in ("balance", "account", "rotation"):
            self.assertTrue(any(p["kind"] == kind and p["result"]["exists"] for p in ok))
            self.assertTrue(any(p["kind"] == kind and not p["result"]["exists"] for p in ok))
        self.assertGreaterEqual(len([p for p in PROOFS if p["expect"] == "invalid_proof"]), 60)
        # The hand-built tree: forgeries made from real hashes, and what the chain's verifier lets through.
        self.assertGreaterEqual(len([p for p in PROOFS if p["kind"] == "raw" and p["expect"] == "ok"]), 10)
        self.assertGreaterEqual(len([p for p in PROOFS if p["kind"] == "raw" and p["expect"] == "invalid_proof"]), 30)
        self.assertTrue(any(p["expect"] == "unprovable_absence" for p in PROOFS))


DEVNET = CHAINS["devnet"]
FIRST, LAST = DEVNET["blocks"][0]["height"], DEVNET["blocks"][-1]["height"]
DEVNET_NOW = BLOCKS["devnet"][LAST].header.time // 10**9 + 60
RECORDED = [p for p in PROOFS if p.get("recorded")]


def devnet_node(swap=None) -> VectorNode:
    served = {(p["store"], p["key"], p["height"]): parse_store_proof(swap(p) if swap else p["response"]) for p in RECORDED}
    return VectorNode(BLOCKS["devnet"], served)


def devnet_client(node, **extra) -> LightClient:
    opts = dict(chain_id=DEVNET["chainId"], provider=node, now=lambda: DEVNET_NOW)
    opts.update(extra)
    return LightClient(FIRST, HASHES["devnet"][FIRST]["headerHash"], **opts)


class DevnetClient(unittest.TestCase):
    def refused(self, code, fn):
        with self.assertRaises(LightClientError) as e:
            fn()
        self.assertEqual(e.exception.code, code)

    def test_state_proven_from_one_trusted_header(self):
        client = devnet_client(devnet_node())
        checked = 0
        for p in RECORDED:
            if p["expect"] == "unprovable_absence":
                self.refused("unprovable_absence", lambda: client.verify_balance(p["address"], p["denom"]))
                continue
            want = p["result"]
            if p["kind"] == "balance":
                self.assertEqual(str(client.verify_balance(p["address"], p["denom"])), want["amount"], p["name"])
            if p["kind"] == "account":
                self.assertEqual((client.verify_account_key(p["address"]) or b"").hex(), want.get("pubKey", ""))
                acc = client.verify_account(p["address"])
                self.assertEqual(acc is not None, want["exists"])
                if acc:
                    self.assertEqual(str(acc.sequence), want["sequence"])
            if p["kind"] == "rotation":
                r = client.verify_rotation(p["address"])
                self.assertEqual(str(r.nonce), want["nonce"])
                self.assertEqual(r.pending_rotation.new_pubkey.hex() if r.pending_rotation else "", want.get("pendingPubKey", ""))
            checked += 1
        self.assertGreaterEqual(checked, 20)
        self.assertEqual(client.latest_trusted().height, LAST)
        self.assertEqual(client.latest_trusted().hash, HASHES["devnet"][LAST]["headerHash"])

    def test_forged_answers_are_refused(self):
        held = next(p for p in RECORDED if p["kind"] == "balance" and p["denom"] == "uaeth" and p["result"]["exists"])
        forged = lambda p: dict(p["response"], value=base64.b64encode(b"99999999999").decode()) if p is held else p["response"]  # noqa: E731
        self.refused("invalid_proof", lambda: devnet_client(devnet_node(forged)).verify_balance(held["address"]))
        # A proof from another height.
        node = devnet_node(lambda p: dict(p["response"], height=str(p["height"] - 1)))
        self.refused("wrong_height", lambda: devnet_client(node).verify_balance(held["address"]))
        # A block at another height than asked for.
        lying = devnet_node()
        lying.blocks[LAST] = BLOCKS["devnet"][LAST - 1]
        self.refused("wrong_height", lambda: devnet_client(lying).verify_header(LAST))

    def test_where_it_starts(self):
        self.refused("trusted_hash_mismatch", lambda: LightClient(FIRST, "00" * 32, chain_id=DEVNET["chainId"],
                                                                  provider=devnet_node(), now=lambda: DEVNET_NOW))
        self.refused("trust_expired", lambda: devnet_client(devnet_node(), now=lambda: DEVNET_NOW + 2 * 86400))
        self.refused("chain_id_mismatch", lambda: devnet_client(devnet_node(), chain_id="aether-1"))
        held = next(p for p in RECORDED if p["kind"] == "balance" and p["result"]["exists"])
        stale = devnet_client(devnet_node(), max_header_age_seconds=30)
        self.refused("stale_header", lambda: stale.verify_balance(held["address"], held["denom"]))
        fresh = devnet_client(devnet_node(), max_header_age_seconds=120)
        self.assertEqual(str(fresh.verify_balance(held["address"], held["denom"])), held["result"]["amount"])

    def test_aether_client_reads_through_a_light_client(self):
        lc = devnet_client(devnet_node())
        client = AetherClient("http://node.invalid", DEVNET["chainId"], light_client=lc)

        def no_network(*_a, **_k):
            raise AssertionError("the node's own answer must not be asked for")
        client.rpc.call = no_network
        held = next(p for p in RECORDED if p["kind"] == "balance" and p["denom"] == "uaeth" and p["result"]["exists"])
        self.assertEqual(str(client.balance(held["address"])), held["result"]["amount"])
        with_key = next(p for p in RECORDED if p["kind"] == "account" and p["result"].get("pubKey"))
        key = client.account_pub_key(with_key["address"])
        self.assertEqual(key.hex(), with_key["result"]["pubKey"])
        self.assertTrue(client.signs_for(with_key["address"], key))
        with self.assertRaisesRegex(ValueError, "light client follows chain"):
            AetherClient("http://node.invalid", "aether-rc-other", light_client=lc)


class Ed25519(unittest.TestCase):
    def test_rfc_8032_and_zip_215(self):
        from aether_client import ed25519
        pub = bytes.fromhex("3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c")
        sig = bytes.fromhex("92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da"
                            "085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00")
        self.assertTrue(ed25519.verify(pub, b"\x72", sig))  # RFC 8032, test 2
        self.assertFalse(ed25519.verify(pub, b"\x73", sig))
        self.assertFalse(ed25519.verify(pub, b"\x72", sig[:63] + b"\x01"))
        # s at or above the group order is refused, even when it is the same s plus the order.
        order = 2**252 + 27742317777372353535851937790883648493
        s = int.from_bytes(sig[32:], "little") + order
        self.assertFalse(ed25519.verify(pub, b"\x72", sig[:32] + s.to_bytes(32, "little")))
        # ZIP-215: a small-order key and R with s = 0 verify, as in CometBFT.
        identity = (1).to_bytes(32, "little")
        self.assertTrue(ed25519.verify(identity, b"any message", identity + bytes(32)))
        self.assertFalse(ed25519.verify(pub[:31], b"\x72", sig))

    def test_every_signature_is_judged_as_cometbft_judges_it(self):
        from aether_client import ed25519
        sigs = FILE["ed25519"]
        self.assertGreaterEqual(len(sigs), 200)
        self.assertGreaterEqual(len([s for s in sigs if not s["valid"]]), 10)
        for s in sigs:
            with self.subTest(signature=s["name"]):
                got = ed25519.verify(bytes.fromhex(s["pubKey"]), bytes.fromhex(s["message"]), bytes.fromhex(s["signature"]))
                self.assertEqual(got, s["valid"])


if __name__ == "__main__":
    unittest.main()


@unittest.skipUnless(os.environ.get("LIGHTCLIENT_FUZZ"), "set LIGHTCLIENT_FUZZ to a file written by clients/vectors")
class Differential(unittest.TestCase):
    """A differential run against the Go code (clients/vectors/lightclient_fuzz_test.go)."""

    def test_random_forgeries_are_judged_as_the_go_code_judges_them(self):
        fuzz = json.loads(pathlib.Path(os.environ["LIGHTCLIENT_FUZZ"]).read_text())
        blocks = {b["height"]: light(b) for b in fuzz["blocks"]}
        wrong = []
        for i, c in enumerate(fuzz["cases"]):
            got = outcome(lambda: verify_light_block(fuzz["chainId"], blocks[c["trusted"]], light(c["block"]),
                                                     c["trustingPeriodSeconds"], c["now"], c["maxClockDriftSeconds"]))
            if (got if got in ("ok", "trust_expired", "insufficient_trust") else "refused") != c["class"]:
                wrong.append(f"block {i} ({c['name']}; {c['how']}): {got}, Go says {c['class']}")
        for i, p in enumerate(fuzz["proofs"]):
            got = outcome(lambda: verify_store_proof(bytes.fromhex(p["appHash"]), p["store"], bytes.fromhex(p["key"]),
                                                     parse_store_proof(p["response"])))
            if (got == "ok") != p["ok"]:
                wrong.append(f"proof {i} ({p['how']}): {got}, Go says {'ok' if p['ok'] else 'refused'}")
        self.assertTrue(fuzz["cases"] and fuzz["proofs"])
        self.assertEqual(wrong[:40], [], f"{len(wrong)} judged differently")
