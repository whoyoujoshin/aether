"""Sellers' bonds against clients/testdata/bonds.json (Go's package jobs)."""

import json
import pathlib

from aether_client.bonds import (BOND_MAX_ARBITERS, BOND_MAX_SECONDS, BOND_MIN_SECONDS, BOND_TERMS_PREFIX,
                                 bond_record_of, bonds_of, parse_bond_terms,
                                 is_bond)
from aether_client.job_tools import JobTools
from aether_client.jobs import JOB_BOARD_ADDRESS
from aether_client.keys import Key

V = json.loads((pathlib.Path(__file__).parent.parent.parent / "testdata" / "bonds.json").read_text())


def test_constants_are_gos():
    assert (JOB_BOARD_ADDRESS, BOND_TERMS_PREFIX, BOND_MIN_SECONDS, BOND_MAX_SECONDS) == (
        V["board"], V["termsPrefix"], V["minSeconds"], V["maxSeconds"])


def test_bonds_as_go_reads_them():
    escrows = [dict(e, arbiter=e.get("arbiter", "")) for e in V["escrows"]]
    for e in escrows:
        assert is_bond(e) == e["isBond"], e["id"]
    def uaeth(coins):
        return sum(int(c[:-5]) for c in coins.split(",") if c.endswith("uaeth") and c[:-5].isdigit())

    held = {e["id"]: (uaeth(e["held"]) if e["open"] else None) for e in escrows}
    for seller, want in V["records"].items():
        assert bond_record_of(bonds_of(escrows, seller, V["now"], lambda i: held[i])) == want, seller


class _Res:
    def __init__(self, status, h="", log=""):
        self.status, self.hash, self.log, self.signed = status, h, log, {}


class _Asset:
    def __init__(self, denom):
        self.denom, self.symbol, self.decimals = denom, "AETH" if denom == "uaeth" else "USDC", 6


def test_post_bond_locks_aeth_to_the_board():
    key = Key.random()
    sent = []

    class Assets:
        def parse(self, s):
            n, _, unit = s.partition(" ")
            if not unit:
                raise ValueError("no unit")
            return _Asset("uaeth" if unit == "AETH" else "ibc/USDC"), int(float(n) * 1_000_000)

    class Client:
        assets = Assets()

        def sign_and_broadcast(self, k, msgs):
            sent.append(msgs[0])
            return _Res("pending", "BOND1")

        def wait_for_transaction(self, h, timeout=90):
            return _Res("confirmed", h)

    class Board:
        def seller_bonds(self, sellers):
            return {key.address: {"bonded": "0.5 AETH"}} if sent else {}

    import aether_client.job_tools as jt
    jt.escrow_created_id = lambda client, h: 42
    tools = JobTools(Client(), key, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, _Asset("uaeth"),
                     clock=lambda: 1_800_000_000)

    assert tools.post_bond("0.5 AETH", "b", lock_for="24h")["error"]["code"] == "INVALID_ARGUMENT"
    assert tools.post_bond("0.5 AETH", "b", lock_for="9000h")["error"]["code"] == "INVALID_ARGUMENT"
    assert tools.post_bond("0.5", "b")["error"]["code"] == "INVALID_AMOUNT"
    assert tools.post_bond("2 USDC", "b")["error"]["code"] == "INVALID_ARGUMENT"
    assert tools.post_bond("0.5 AETH", "")["error"]["code"] == "INVALID_ARGUMENT"
    assert sent == []

    out = tools.post_bond("0.5 AETH", "first")
    assert out["status"] == "confirmed" and out["escrowId"] == 42 and out["bond"] == {"bonded": "0.5 AETH"}, out
    type_url, value = sent[0]
    assert type_url == "/aether.escrow.v1.MsgCreateEscrow"
    text = value.decode("latin1")
    assert key.address in text and JOB_BOARD_ADDRESS in text and "bond:" + key.address in text
    tools.post_bond("0.5 AETH", "first")
    assert len(sent) == 1, "the same key never locks twice"


def test_terms_parse_as_x_escrow_parses_them():
    assert BOND_MAX_ARBITERS == V["maxArbiters"]
    for c in V["termsCases"]:
        got = parse_bond_terms(c["terms"])
        assert (got is not None) == c["ok"], c["terms"]
        if got:
            assert got == (c["seller"], c.get("arbiters") or []), c["terms"]
