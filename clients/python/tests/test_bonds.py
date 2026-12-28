"""Sellers' bonds against clients/testdata/bonds.json (Go's package jobs)."""

import json
import pathlib

from aether_client.bonds import (MAX_BOND_TAKES_LISTED, bond_take_record_of, BOND_MAX_ARBITERS, BOND_MAX_SECONDS, BOND_MIN_SECONDS, BOND_TERMS_PREFIX,
                                 bond_record_of, bonds_of, parse_bond_terms,
                                 is_bond)
from aether_client.escrow import bond_takes
from aether_client.job_tools import JobTools
from aether_client.rpc import TxResult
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


def test_bond_takes_as_go_reads_them():
    assert MAX_BOND_TAKES_LISTED == V["maxTakesListed"]
    for seller, want in V["takeRecords"].items():
        assert bond_take_record_of(V["takes"], seller) == want, seller


def test_bond_takes_reads_events_skipping_failed_transactions():
    def ev(i, hire):
        return {"type": "escrow_bond_taken", "attributes": [
            {"key": "id", "value": i}, {"key": "hire_id", "value": hire}, {"key": "seller", "value": "aether1s"},
            {"key": "buyer", "value": "aether1b"}, {"key": "arbiter", "value": "aether1a"},
            {"key": "amount", "value": "2000000uaeth"}]}
    asked = []

    class Rpc:
        def tx_search(self, q, page, per):
            asked.append(q)
            return [TxResult("T1", 9, 0, "", "", [{"type": "transfer", "attributes": []}, ev("3", "7"), ev("4", "7"), ev("x", "7")]),
                    TxResult("T2", 10, 5, "", "", [ev("5", "8")])], 2

    class Client:
        rpc = Rpc()

    got = bond_takes(Client(), 4)
    assert asked == ["escrow_bond_taken.seller CONTAINS 'aether1' AND tx.height>=4"]
    assert got == [{"bondId": b, "hireId": 7, "seller": "aether1s", "buyer": "aether1b", "arbiter": "aether1a",
                    "amount": "2000000uaeth", "txHash": "T1", "height": 9} for b in (3, 4)]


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


def test_check_hire_and_bond_take_on_match_go():
    from aether_client.bonds import BOND_TAKE_HEIGHT, BOND_TAKE_UNCHECKED, bond_take_on, check_arbiter_hire, check_hire
    t = V["bondTake"]
    assert (BOND_TAKE_UNCHECKED, BOND_TAKE_HEIGHT) == (t["errorCode"], t["mainnetHeight"])
    assert not bond_take_on(t["mainnetChainId"], t["mainnetHeight"] - 1)
    assert bond_take_on(t["mainnetChainId"], t["mainnetHeight"])
    assert bond_take_on(t["rehearsalPrefix"] + "x", 1)
    assert not bond_take_on("aether-testnet-1", 10_000_000) and not bond_take_on("", 10_000_000)
    for c in t["checks"]:
        if c.get("arbiter"):  # Go's jobs.CheckArbiterHire: the offer must accept the arbiter too
            got = check_arbiter_hire(t["board"], c["jobId"], c["escrowId"], c["seller"], int(c["hireUaeth"]), c["arbiter"])
        else:
            got = check_hire(t["board"], c["jobId"], c["escrowId"], c["seller"], int(c["hireUaeth"]))
        assert [p["code"] for p in got] == c["codes"], c["name"]
        assert all(p["message"] for p in got), c["name"]


def test_arbiter_refund_of_a_hire_whose_offer_does_not_accept_it_is_refused_until_confirmed(monkeypatch):
    """A seller's offer may name the arbiters it accepts (or none). A buyer can still hire it naming another arbiter
    that the seller's bond, posted for other jobs, trusts; the seller never took that hire on. That arbiter's refund
    is refused like any hire the board doesn't show the seller agreed to (Go's jobs.CheckArbiterHire). The board is
    the vectors', with this arbiter in aether1arbiter2's place: job 1's offer accepts any arbiter, job 7's names
    only aether1arbiter, job 8's names aether1arbiter and this one, job 9's accepts none."""
    import copy
    import aether_client.job_tools as jt
    from aether_client.escrow import Escrow
    t = V["bondTake"]
    key = Key.random()
    me, seller = key.address, "aether1seller"
    board = copy.deepcopy(t["board"])
    for j in board:
        for o in j["offers"]:
            if "arbiterTerms" in o:
                o["arbiterTerms"] = ",".join(me if a == "aether1arbiter2" else a for a in o["arbiterTerms"].split(","))
    terms_of = {j["id"]: next((o.get("arbiterTerms", "") for o in j["offers"] if o["seller"] == seller), None) for j in board}
    assert [terms_of["aaaaaaaaaaaaaaa%d" % n] for n in (1, 7, 8, 9)] == ["", "aether1arbiter", "aether1arbiter," + me, "none"]

    escrows = {i: Escrow(i, "aether1buyer", seller, me, [("uaeth", 1_000_000)], 1_900_000_000, "release",
                         f"job:aaaaaaaaaaaaaaa{i - 40}", 5) for i in (41, 47, 48, 49)}
    monkeypatch.setattr(jt, "get_escrow", lambda client, i: escrows.get(i))
    sent = []

    class Client:
        chain_id = t["mainnetChainId"]

        def latest_height(self):
            return t["mainnetHeight"]

        def sign_and_broadcast(self, k, msgs, gas_limit=None):
            sent.append(gas_limit)
            return _Res("pending", f"R{len(sent)}")

        def wait_for_transaction(self, h, timeout=90):
            return _Res("confirmed", h)

    class Board:
        def jobs(self):
            return board

        def seller_bonds(self, sellers):
            return {seller: {"bonds": [{"escrowId": 1, "uaeth": "5000000", "arbiters": [me]}]}}

    tools = JobTools(Client(), key, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, _Asset("uaeth"),
                     clock=lambda: 1_800_000_000)

    no = tools.refund_escrow("47")
    assert no.get("error", {}).get("code") == t["errorCode"], no
    assert f"accepts only the arbiter(s) aether1arbiter, not this arbiter ({me})" in no["error"]["message"], no
    no = tools.refund_escrow("49")
    assert no.get("error", {}).get("code") == t["errorCode"], no
    assert f"accepts no arbiter, not this arbiter ({me})" in no["error"]["message"], no
    assert sent == [], "a refused refund signs nothing"
    # Another spelling of this arbiter's address in the offer doesn't accept it.
    assert board[7]["id"] == "aaaaaaaaaaaaaaa8"
    offer8 = next(o for o in board[7]["offers"] if o["seller"] == seller)
    offer8["arbiterTerms"] = me.upper()
    no = tools.refund_escrow("48")
    assert no.get("error", {}).get("code") == t["errorCode"], no
    assert sent == []
    # Job 8's offer names this arbiter, job 1's accepts any: refunded.
    offer8["arbiterTerms"] = "aether1arbiter," + me
    for i in ("48", "41"):
        ok = tools.refund_escrow(i)
        assert ok.get("status") == "confirmed", (i, ok)
    assert len(sent) == 2
    # Confirmed: sent.
    yes = tools.refund_escrow("47", confirm_bond_take=True)
    assert yes.get("status") == "confirmed", yes
    assert len(sent) == 3


def test_arbiter_refund_of_an_unshown_hire_is_refused_until_confirmed(monkeypatch):
    import aether_client.job_tools as jt
    from aether_client.escrow import Escrow
    t = V["bondTake"]
    key = Key.random()
    me, seller = key.address, "aether1seller"

    def esc(i, uaeth, terms):
        return Escrow(i, "aether1buyer", seller, me, [("uaeth", uaeth)], 1_900_000_000, "release", terms, 5)

    escrows = {41: esc(41, 2_000_000, "job:aaaaaaaaaaaaaaa1"), 77: esc(77, 3_000_000, "job:aaaaaaaaaaaaaaa1"),
               78: esc(78, 3_000_000, "job:ffffffffffffffff")}
    monkeypatch.setattr(jt, "get_escrow", lambda client, i: escrows.get(i))
    sent = []
    tip = [t["mainnetHeight"]]

    class Client:
        chain_id = t["mainnetChainId"]

        def latest_height(self):
            return tip[0]

        def sign_and_broadcast(self, k, msgs, gas_limit=None):
            sent.append(gas_limit)
            return _Res("pending", f"R{len(sent)}")

        def wait_for_transaction(self, h, timeout=90):
            return _Res("confirmed", h)

    class Board:
        def jobs(self):
            return t["board"]

        def seller_bonds(self, sellers):
            return {seller: {"bonds": [{"escrowId": 1, "uaeth": "1000000", "arbiters": [me]},
                                       {"escrowId": 2, "uaeth": "500000", "arbiters": ["aether1someoneelse"]},
                                       {"escrowId": 3, "uaeth": "250000", "arbiters": [me, "aether1someoneelse"]}]}}

    tools = JobTools(Client(), key, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, _Asset("uaeth"),
                     clock=lambda: 1_800_000_000)

    no = tools.refund_escrow("77")
    assert no["error"]["code"] == t["errorCode"] and "up to 1.25 AETH" in no["error"]["message"], no
    assert sent == []
    yes = tools.refund_escrow("77", confirm_bond_take=True)
    assert yes["status"] == "confirmed" and "up to 1.25 AETH" in yes["bondNote"], yes
    assert sent == [480_000]
    ok = tools.refund_escrow("41")
    assert ok["status"] == "confirmed", ok
    tip[0] = t["mainnetHeight"] - 2  # before the rule: nothing taken, nothing checked
    early = tools.refund_escrow("78")
    assert early["status"] == "confirmed" and "bondNote" not in early, early
    assert sent[-1] == 400_000


def test_what_a_listing_says_about_its_payees_bonds_as_go_sums_them():
    from aether_client.bonds import seller_bonds_of, seller_bonds_unknown
    for seller, want in V["sellerBonds"].items():
        assert seller_bonds_of(V["records"].get(seller), V["takeRecords"].get(seller)) == want, seller
    assert V["sellerBonds"]["aether1nobody"]["status"] == "no bond"  # said, not omitted
    assert seller_bonds_unknown() == V["sellerBondsUnknown"]
