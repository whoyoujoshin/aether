"""The job board against clients/testdata/jobs.json (Go's package jobs)."""

import json
import pathlib

import pytest

from aether_client.escrow import EscrowCreated, create_escrow_msg, refund_escrow_msg, release_escrow_msg
from aether_client.jobs import (JOB_BOARD_ADDRESS, arbiter_record_of, buyer_record_of, close_memo, decode_spec, deliver_memo,
                                derive_board, encode_spec, job_terms, offer_memo, post_memo, seller_protected,
                                seller_record_of, spec_error)

V = json.loads((pathlib.Path(__file__).parents[2] / "testdata" / "jobs.json").read_text())


def test_address():
    assert JOB_BOARD_ADDRESS == V["address"]


@pytest.mark.parametrize("s", V["specs"], ids=lambda s: s["name"])
def test_spec_bytes_and_hash_are_gos(s):
    if s.get("error"):
        assert spec_error(s["spec"])
        with pytest.raises(ValueError):
            encode_spec(s["spec"])
        return
    b, h = encode_spec(s["spec"])
    assert b.decode() == s["bytes"]
    assert h == s["hash"]
    assert encode_spec(decode_spec(b))[1] == s["hash"]


def test_memos():
    for o in V["offerMemos"]:
        if o.get("error"):
            with pytest.raises(ValueError):
                offer_memo(o["id"], o["price"], o.get("note", ""))
        else:
            assert offer_memo(o["id"], o["price"], o.get("note", "")) == o["memo"]
    for h, m in V["memos"]["post"].items():
        assert post_memo(h) == m
    for k, m in V["memos"]["deliver"].items():
        assert deliver_memo(*k.split("|")) == m
    for i, m in V["memos"]["close"].items():
        assert close_memo(i) == m
    for i, m in V["memos"]["terms"].items():
        assert job_terms(i) == m


def _board():
    pays = [{"hash": p["hash"], "height": p["height"], "code": p.get("code", 0), "from": p["from"],
             "amountUaeth": int(p["amountUaeth"]), "memo": p["memo"]} for p in V["payments"]]
    escs = [EscrowCreated(e["id"], e["payer"], e["payee"], e.get("arbiter", ""), e["amount"], e["expiresAt"], e["onExpiry"],
                          e["terms"], e["txHash"], e["height"]) for e in V["escrows"]]
    return derive_board(pays, escs)


def test_board_is_gos():
    assert _board() == V["board"]


def test_records_and_protection_are_gos():
    board = _board()

    def state(h):
        return V["states"].get(str(h["escrowId"]), {"status": "unknown"})

    for a, want in V["sellerRecords"].items():
        assert seller_record_of(board, a, state) == want, a
    for a, want in V["buyerRecords"].items():
        assert buyer_record_of(board, a, state) == want, a
    for a, want in V["arbiterRecords"].items():
        assert arbiter_record_of(board, a, state) == want, a
    for jid, by_trusted in V["sellerProtected"].items():
        j = next(x for x in board if x["id"] == jid)
        for trusted, want in by_trusted.items():
            assert seller_protected(j["hire"], trusted) == want, (jid, trusted)


def test_escrow_messages_are_gos():
    for m in V["escrowMsgs"]:
        f = m["fields"]
        if m["typeUrl"].endswith("MsgCreateEscrow"):
            amt = f["amount"][0]
            got = create_escrow_msg(f["payer"], f["payee"], int(amt["amount"]), amt["denom"], f["expires_at"],
                                    "release" if f["on_expiry"] == 2 else "refund", f["terms"], f.get("arbiter", ""))
        elif m["typeUrl"].endswith("MsgReleaseEscrow"):
            got = release_escrow_msg(f["sender"], f["id"])
        else:
            got = refund_escrow_msg(f["sender"], f["id"])
        assert got[0] == m["typeUrl"], m["name"]
        assert got[1].hex() == m["bytes"], m["name"]
