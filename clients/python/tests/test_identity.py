"""Identity proofs against clients/testdata/identity.json (Go's package identity)."""

import json
import pathlib

import pytest

from aether_client.identity import (DOMAIN, MIN_NONCE, TOKEN_PREFIX, check_field, parse_proof, prove_identity,
                                    statement_text, verify_identity)
from aether_client.keys import Key

V = json.loads((pathlib.Path(__file__).parent.parent.parent / "testdata" / "identity.json").read_text())
KEYS = {k["name"]: Key(bytes.fromhex(k["seed"])) for k in V["keys"]}


def test_constants_statement_text_and_fields_are_gos():
    assert (DOMAIN, TOKEN_PREFIX, MIN_NONCE) == (V["domain"], V["prefix"], V["minNonce"])
    for k in V["keys"]:
        assert KEYS[k["name"]].address == k["address"]
    for s in V["statements"]:
        assert statement_text(s["statement"]) == s["bytes"]
    for f in V["badFields"]:
        assert check_field("nonce", f), f
    assert check_field("nonce", "n-0123456789") is None


def test_proofs_sign_byte_for_byte_as_gos():
    for s in V["signed"]:
        assert prove_identity(KEYS[s["key"]], s["audience"], s["nonce"], s["issued"]) == s["token"]
    for b in V["badTokens"]:
        with pytest.raises(ValueError):
            parse_proof(b)
    with pytest.raises(ValueError, match="nonce is required"):
        prove_identity(KEYS["agent"], "", "", 1)


def test_verification_agrees_with_go_case_by_case():
    for c in V["verify"]:
        stored = bytes.fromhex(c["storedKey"]) if c.get("storedKey") else None
        r = verify_identity(c["token"], lambda a: stored, audience=c.get("audience", ""), nonce=c.get("nonce", ""),
                            max_age=c.get("maxAgeSeconds", 0), now=c["now"])
        assert r["valid"] == c["valid"], c["name"]
        assert len(r.get("problems", [])) == c["problems"], (c["name"], r.get("problems"))
        if c.get("contains"):
            assert c["contains"] in " | ".join(r["problems"]), c["name"]


def test_toolkit_proves_with_its_key_and_verifies_against_the_chains():
    from aether_client.job_tools import JobTools

    s0 = V["signed"][0]

    class Client:
        def account_pub_key(self, a):
            return None

    class Board:
        def jobs(self):
            return []

        def board_payments(self):
            return []

        def states_for(self, board, keep):
            return lambda h: None

        def seller_bonds(self, sellers):
            return {}

        def seller_bonds_taken(self, sellers):
            return {}

    tools = JobTools(Client(), KEYS["agent"], Board(), None, None, None, clock=lambda: s0["issued"])
    assert tools.prove_identity("short")["error"]["code"] == "INVALID_ARGUMENT"
    p = tools.prove_identity(s0["nonce"], s0["audience"])
    assert p["proof"] == s0["token"]
    ok = tools.verify_identity(p["proof"], nonce=s0["nonce"])
    assert ok["valid"] and ok["account"] == KEYS["agent"].address
    bad = tools.verify_identity(p["proof"], nonce="n-other")
    assert not bad["valid"] and "summary" not in bad
