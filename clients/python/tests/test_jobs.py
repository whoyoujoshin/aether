"""The job board against clients/testdata/jobs.json (Go's package jobs)."""

import json
import pathlib

import pytest

from aether_client.escrow import EscrowCreated, create_escrow_msg, refund_escrow_msg, release_escrow_msg
from aether_client import jobs
from aether_client.jobs import (JOB_BOARD_ADDRESS, arbiter_record_of, buyer_record_of, close_memo, decode_spec, deliver_memo,
                                derive_board, encode_spec, job_terms, offer_memo, post_memo, seller_protected,
                                seller_record_of, spec_error, KNOWN_ARBITERS, default_arbiter, known_arbiter_of,
                                seller_protected_on)

V = json.loads((pathlib.Path(__file__).parents[2] / "testdata" / "jobs.json").read_text())


def test_address():
    assert JOB_BOARD_ADDRESS == V["address"]


@pytest.mark.parametrize("s", V["specs"], ids=lambda s: s["name"])
def test_spec_bytes_and_hash_are_gos(s):
    if s.get("error"):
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

    for k, m in V["memos"]["invite"].items():
        jid, seller = k.split("|")
        if m:
            assert jobs.invite_memo(jid, seller) == m
        else:
            with pytest.raises(ValueError):
                jobs.invite_memo(jid, seller)
    for jid, m in V["memos"]["decline"].items():
        if m:
            assert jobs.decline_memo(jid) == m
        else:
            with pytest.raises(ValueError):
                jobs.decline_memo(jid)
    for k, m in V["memos"]["ask"].items():
        jid, _, text = k.partition("|")
        if m:
            assert jobs.ask_memo(jid, text) == m
        else:
            with pytest.raises(ValueError):
                jobs.ask_memo(jid, text)
    for k, m in V["memos"]["answer"].items():
        jid, qid, text = k.split("|", 2)
        if m:
            assert jobs.answer_memo(jid, qid, text) == m
        else:
            with pytest.raises(ValueError):
                jobs.answer_memo(jid, qid, text)
    for jid, m in V["memos"]["withdraw"].items():
        if m:
            assert jobs.withdraw_memo(jid) == m
        else:
            with pytest.raises(ValueError):
                jobs.withdraw_memo(jid)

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
    for a, want in V["inbox"].items():
        assert jobs.job_inbox(board, a, state) == want, a
    assert [i["escrow"] for i in jobs.job_inbox(board, "aether1seller1", lambda h: None) if "escrowId" in i] == ["unknown"] * 3  # its settled hires too
    for c in V["matching"]:
        got = jobs.matching_jobs(board, c["self"], c["skills"], lambda j, t=c["texts"]: t.get(j["id"]), c["limit"], c.get("terms", ""))
        assert got == c["want"], (c["self"], c["skills"])
        assert jobs.sort_inbox(jobs.job_inbox(board, c["self"], state) + got) == c["merged"], (c["self"], c["skills"])
    for a, want in V["buyerRecords"].items():
        assert buyer_record_of(board, a, state) == want, a
    for a, want in V["arbiterRecords"].items():
        assert arbiter_record_of(board, a, state) == want, a
    for a, want in V["arbiterWarnings"].items():
        assert jobs.arbiter_warnings(arbiter_record_of(board, a, state)) == want, a
    for a, want in V["arbiterRecords"].items():  # from only arbiter_record_scope's states (states_for)
        ids = {j["hire"]["escrowId"] for j in board if jobs.arbiter_record_scope(board, a)(j)}
        assert arbiter_record_of(board, a, lambda h, ids=ids: state(h) if h["escrowId"] in ids else None) == want, a
    offers_h = {o["seller"]: o for j in board for o in j["offers"]}
    for a in V["offerArbiters"]:
        for arb, want in a["accepts"].items():
            assert jobs.offer_accepts_arbiter(offers_h[a["seller"]], arb) == want, (a["seller"], arb)
    for n in V["offerNotes"]:
        if n.get("error"):
            with pytest.raises(ValueError):
                jobs.offer_note(n.get("arbiters") or [], n["note"])
        else:
            assert jobs.offer_note(n.get("arbiters") or [], n["note"]) == n["want"]
    for c in V["arbiterWarningCases"]:
        assert jobs.arbiter_warnings(c["record"]) == c["warnings"], c["name"]
    for jid, by_trusted in V["sellerProtected"].items():
        j = next(x for x in board if x["id"] == jid)
        for trusted, want in by_trusted.items():
            assert seller_protected(j["hire"], trusted) == want, (jid, trusted)


def test_known_arbiters_are_gos():
    assert KNOWN_ARBITERS == V["knownArbiters"]
    for c in V["sellerProtectedOn"]:
        assert seller_protected_on(c["hire"], c["chainId"], c["trusted"]) == c["want"], c
    known = default_arbiter("aether-1")
    assert known_arbiter_of("aether-1", known["address"]) == known
    assert known_arbiter_of("aether-1", "") is None
    assert default_arbiter("aether-rc-dev") is None


def test_next_on_job_names_the_known_arbiter():
    from aether_client.job_tools import next_on_job
    known = default_arbiter("aether-1")
    j = {"state": "hired", "offers": [], "hire": {"escrowId": 1, "seller": "aether1s", "onExpiry": "release", "arbiter": known["address"]}}
    assert known["name"] in next_on_job(j, "hired_seller", {"status": "open"}, False, "aether-1")
    assert "trust_arbiter" in next_on_job(j, "hired_seller", {"status": "open"}, False, "aether-rc-dev")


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


def test_docker_sandbox_is_gos_flag_for_flag():
    from aether_client.job_check import docker_args
    for d in V["dockerArgs"]:
        assert docker_args(d["check"], d["deliveryFile"], d.get("scriptFile", "")) == d["args"]


@pytest.mark.skipif(not __import__("os").environ.get("AETHER_DOCKER_TESTS"), reason="set AETHER_DOCKER_TESTS=1 to run checks in docker")
def test_run_in_docker():
    from aether_client.job_check import run_docker_check
    image = "docker.io/library/alpine@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc"
    check = {"image": image, "command": ["sh", "/aether/check"], "script": "grep -q '^hello$' /aether/delivery && echo ok"}
    ok = run_docker_check(check, b"hello\n")
    assert ok["passed"] and ok["output"] == "ok\n", ok
    bad = run_docker_check(check, b"bye\n")
    assert not bad["passed"] and bad["exitCode"] == 1
    slow = run_docker_check({**check, "script": "sleep 30", "timeoutSeconds": 2}, b"")
    assert slow.get("timedOut") and not slow["passed"]


def test_open_for_expiry_and_inbox_without_expired_jobs_are_gos():
    import datetime
    for c in V["openFor"]:
        assert jobs.parse_open_for(c["input"]) == (c["seconds"] if c["ok"] else None), c["input"]
    for c in V["expiry"]:
        s = {"openFor": c["openFor"]}
        now = datetime.datetime.fromisoformat(c["now"].replace("Z", "+00:00")).timestamp()
        assert jobs.open_until(c["job"], s) == c["openUntil"], c["job"]["id"]
        assert jobs.job_expired(c["job"], s, now) == c["expired"], c["job"]["id"]
    for c in V["dropExpired"]:
        assert jobs.drop_expired(c["items"], lambda i, e=c["expired"]: i in e) == c["want"]


def test_to_seconds_utc():
    from aether_client.rpc import to_seconds_utc
    assert to_seconds_utc("2026-12-24T13:42:04.123456789Z") == "2026-12-24T13:42:04Z"
    assert to_seconds_utc("2026-12-24T07:42:04-06:00") == "2026-12-24T13:42:04Z"


def test_job_feed_url():
    from aether_client.jobs import job_feed_url
    assert job_feed_url("https://explorer.aethchain.org/jobs", "aether1x") == "https://explorer.aethchain.org/job-board/feed.atom?for=aether1x"
    assert job_feed_url("https://explorer.aethchain.org/jobs/", "aether1x") == "https://explorer.aethchain.org/job-board/feed.atom?for=aether1x"
    assert job_feed_url("http://127.0.0.1:8404/jobs", "aether1x") == ""
    assert job_feed_url("", "aether1x") == ""
