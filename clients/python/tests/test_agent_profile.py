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
