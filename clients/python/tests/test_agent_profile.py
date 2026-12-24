"""Agent profiles against clients/testdata/agentprofile.json (Go's jobs/names.go and package agentprofile)."""

import json
import pathlib

from aether_client.agent_profile import (PROFILE_NOTE, claimants_of, facts_of, name_memo, parse_name_memo, parse_names,
                                         presences, profile_label, profile_summary, valid_name)

V = json.loads((pathlib.Path(__file__).parent.parent.parent / "testdata" / "agentprofile.json").read_text())


def test_names_and_memos_as_go_reads_them():
    for c in V["nameMemos"]:
        assert valid_name(c["name"]) == c["valid"], c["name"]
        if c["valid"]:
            assert name_memo(c["name"]) == c["memo"]
    for memo, want in V["parsed"].items():
        assert parse_name_memo(memo) == want, memo


def test_names_claimants_and_presence_as_go_reads_them():
    names = parse_names(V["payments"])
    assert names == V["names"]
    assert presences(V["payments"]) == V["presences"]
    for name, want in V["claimants"].items():
        assert [n["account"] for n in claimants_of(names, name)] == want, name


def test_facts_summary_and_label_are_gos():
    for c in V["profiles"]:
        p = {k: v for k, v in c["profile"].items() if k not in ("facts", "note")}
        assert facts_of(p) == c["profile"]["facts"], c["name"]
        assert profile_summary(p) == c["summary"], c["name"]
        assert profile_label(p) == c["label"], c["name"]
        assert c["profile"]["note"] == PROFILE_NOTE


def test_hire_shows_seller_warnings_and_require_clean_record_locks_nothing():
    from aether_client.job_tools import JobTools
    from aether_client.keys import Key

    me, seller = Key.random(), Key.random().address
    done = {"id": "00000000000000a1", "poster": me.address, "specHash": "", "txHash": "P1", "height": 10, "state": "hired",
            "offers": [], "deliveries": [], "hire": {"escrowId": 1, "seller": seller, "amount": "1000000uaeth",
                                                     "onExpiry": "release", "expiresAt": 0, "txHash": "H1", "height": 11}}
    open_job = {"id": "00000000000000b2", "poster": me.address, "specHash": "", "txHash": "P2", "height": 20,
                "state": "open", "offers": [], "deliveries": []}
    sent = []

    class Asset:
        denom = "uaeth"

    class Assets:
        def parse(self, s):
            return Asset(), 100000

    class Res:
        status, tx_hash, raw_log = "failed", "", "stub"

    class Client:
        assets = Assets()
        chain_id = "aether-rc-dev"

        def sign_and_broadcast(self, k, msgs):
            sent.append(msgs[0])
            return Res()

    class Board:
        def jobs(self):
            return [done, open_job]

        def job(self, jid):
            return next((j for j in (done, open_job) if j["id"] == jid), None)

        def board_payments(self):
            return []

        def seller_bonds_taken(self, sellers):
            return {}

        def states_for(self, board, keep):
            return lambda h: {"status": "refunded"} if h["escrowId"] == 1 else None

    tools = JobTools(Client(), me, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    args = dict(job_id=open_job["id"], seller=seller, amount="0.1 AETH", expires_in="24h", idempotency_key="k", arbiter="none")
    refused = tools.hire_for_job(**args, require_clean_record=True)
    assert refused["error"]["code"] == "SELLER_RECORD_WARNINGS"
    assert "Refunded to the buyer on 1 hire." in refused["error"]["message"]
    assert sent == []
    hired = tools.hire_for_job(**args)
    assert len(sent) == 1
    assert [f["key"] for f in hired["sellerWarnings"]] == ["refunded"]


def test_finding_agents_by_name_is_gos_query_by_query():
    from aether_client.agent_profile import find_agents

    jv = json.loads((pathlib.Path(__file__).parent.parent.parent / "testdata" / "jobs.json").read_text())
    board = [{"offers": [], "deliveries": [], **j} for j in jv["board"]]

    def state(h):
        return jv["states"].get(str(h["escrowId"]), {"status": "unknown"})

    for q, want in V["find"]["queries"].items():
        assert find_agents(board, V["find"]["payments"], state, q) == want, q
    assert len(find_agents(board, V["find"]["payments"], state, "", 2)) == 2
