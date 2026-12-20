"""ERC-8004 sellers' agents against clients/testdata/erc8004.json (Go's packages erc8004 and jobs)."""

import base64
import json
import pathlib

import pytest

from aether_client.erc8004 import (AETHER_REPORTER, BASE_CHAIN_ID, IDENTITY_REGISTRY, REPUTATION_REGISTRY, AgentReader,
                                   decode_address_list, decode_string, decode_summary, fetch_registration,
                                   format_decimal, get_clients_call, get_summary_call, keccak256, link_on,
                                   lists_aether_account, parse_links, token_uri_call)
from aether_client.job_tools import JobTools

V = json.loads((pathlib.Path(__file__).parent.parent.parent / "testdata" / "erc8004.json").read_text())


def payments():
    return [dict(p, amountUaeth=int(p["amountUaeth"])) for p in V["payments"]]


def test_keccak():
    assert keccak256(b"").hex() == "c5d2460186f7233c927e7db2dcc703c0e500b653ca82273b7bfad8045d85a470"
    assert keccak256(b"a" * 300).hex().startswith("5b7e0e47a96f32a8")


def test_registries_are_gos():
    assert (BASE_CHAIN_ID, IDENTITY_REGISTRY, REPUTATION_REGISTRY, AETHER_REPORTER) == (
        V["chainId"], V["identity"], V["reputation"], V["reporter"])


def test_call_data_matches_go():
    agent = int(V["agentId"])
    assert token_uri_call(agent) == V["calls"]["tokenURI"]
    assert get_clients_call(agent) == V["calls"]["getClients"]
    assert get_summary_call(agent, [V["reporter"]], V["tag1"], "") == V["calls"]["getSummary"]


def test_returns_decode_as_go():
    r = V["returns"]
    assert decode_string(r["tokenURI"]) == r["uri"]
    assert decode_address_list(r["clients"]) == r["clientList"]
    n, v, d = decode_summary(r["summary"])
    assert n == r["summaryCount"] and format_decimal(v, d) == r["summaryAverage"]
    _, v, d = decode_summary(r["summaryNegative"])
    assert format_decimal(v, d) == r["summaryNegativeAverage"]
    for c in V["decimals"]:
        assert format_decimal(int(c["value"]), c["decimals"]) == c["text"]
    with pytest.raises(ValueError):
        decode_summary("00")


def test_links_read_as_go():
    assert parse_links(payments()) == V["links"]
    first = next(iter(V["links"]))
    assert link_on(parse_links(payments()), first, 8453)["agentId"] == "1237117"


def test_registrations_as_go():
    for r in V["registrations"]:
        assert lists_aether_account(json.loads(r["file"]), r["account"]) == r["lists"], r["file"]
        via = fetch_registration("data:application/json;base64," + base64.b64encode(r["file"].encode()).decode())
        assert lists_aether_account(via, r["account"]) == r["lists"]
    for bad in ("ipfs://x", "http://example.com/r.json", "data:text/plain,{}"):
        with pytest.raises(ValueError):
            fetch_registration(bad)


def fake_base(reg_file, revert=False):
    uri = "https://agent.example/registration.json"
    b = uri.encode()
    uri_return = "0x" + format(32, "064x") + format(len(b), "064x") + b.hex().ljust(-(-len(b) // 32) * 64, "0")
    calls = []

    def post(url, body, timeout):
        to, data = body["params"][0]["to"], body["params"][0]["data"][2:]
        calls.append(data[:8])
        agent = int(V["agentId"])
        if to == IDENTITY_REGISTRY and data == token_uri_call(agent):
            if revert:
                return {"error": {"code": 3, "message": "execution reverted"}}
            return {"result": uri_return}
        if to == REPUTATION_REGISTRY and data == get_clients_call(agent):
            return {"result": "0x" + V["returns"]["clients"]}
        if to == REPUTATION_REGISTRY and data == V["calls"]["getSummary"]:
            return {"result": "0x" + V["returns"]["summary"]}
        return {"error": {"code": -32000, "message": "unexpected call"}}

    def get(url, timeout):
        assert url == uri
        return reg_file.encode()

    return post, get, calls


def test_reader_reads_a_linked_agent_and_caches():
    account = next(iter(V["links"]))
    post, get, calls = fake_base(json.dumps({"name": "Seller", "services": [{"name": "aether", "endpoint": account}]}))
    r = AgentReader("https://base.example", http_post=post, http_get=get)
    info = r.agent(account, V["agentId"], "L1")
    assert info == {"chainId": 8453, "agentId": V["agentId"], "linkTx": "L1", "linked": True, "name": "Seller",
                    "feedbackGivers": 2, "aetherOutcomes": {"count": 3, "average": "66.67"}}
    n = len(calls)
    assert r.agent(account, V["agentId"], "L1")["linked"] and len(calls) == n


def test_one_sided_and_missing():
    account = next(iter(V["links"]))
    post, get, _ = fake_base(json.dumps({"name": "x", "services": [{"name": "aether", "endpoint": "aether1other"}]}))
    one = AgentReader(http_post=post, http_get=get).agent(account, V["agentId"], "L1")
    assert not one["linked"] and "one-sided" in one["problem"]
    post, get, _ = fake_base("{}", revert=True)
    gone = AgentReader(http_post=post, http_get=get).agent(account, V["agentId"], "L1")
    assert not gone["linked"] and "no such agent" in gone["problem"]


class FakeBoard:
    host = None

    def __init__(self, job, agents):
        self._job, self.agents = job, agents

    def job(self, job_id, max_age=None):
        return self._job

    def jobs(self, max_age=None):
        return [self._job]

    def states_for(self, board, keep):
        return lambda h: None

    def escrow_state(self, escrow_id):
        return None

    def links(self, max_age=None):
        return parse_links(payments())

    def seller_bonds_taken(self, sellers):
        return {s: {"times": 1, "taken": "1 AETH"} for s in sellers}


def test_get_job_shows_a_linked_sellers_agent():
    seller = next(iter(V["links"]))
    job = {"id": "00112233aabbccdd", "state": "open", "poster": "aether1poster", "txHash": "P", "height": 5, "specHash": "00",
           "offers": [{"seller": seller, "price": "1 AETH", "note": "", "txHash": "O", "height": 6}], "deliveries": []}
    post, get, _ = fake_base(json.dumps({"name": "Seller", "services": [{"name": "aether", "endpoint": seller}]}))
    tools = JobTools(None, None, FakeBoard(job, AgentReader(http_post=post, http_get=get)), None, None, None)
    out = tools.get_job(job["id"])
    assert "error" not in out, out
    assert out["sellerBondsTaken"][seller]["taken"] == "1 AETH"
    a = out["sellerAgents"][seller]
    assert a["linked"] and a["agentId"] == V["agentId"] and a["aetherOutcomes"] == {"count": 3, "average": "66.67"}
    off = JobTools(None, None, FakeBoard(job, None), None, None, None)
    assert "sellerAgents" not in off.get_job(job["id"])


class FakeSend:
    def __init__(self, status="pending", h="", log=""):
        self.status, self.hash, self.log, self.signed = status, h, log, {}


def test_link_erc8004_agent_checks_base_and_sends_only_changes():
    me = "aether1seller0000000000000000000000000000000000000000000000000a"
    state = {"file": json.dumps({"name": "Seller", "services": [{"name": "aether", "endpoint": "aether1someoneelse"}]})}
    post, _, _ = fake_base("")
    agent = int(V["agentId"])

    def post2(url, body, timeout):
        data = body["params"][0]["data"][2:]
        if data.startswith(token_uri_call(0)[:8]) and data != token_uri_call(agent):
            return {"error": {"code": 3, "message": "execution reverted"}}
        return post(url, body, timeout)

    reader = AgentReader(http_post=post2, http_get=lambda url, t: state["file"].encode())
    pays, sent = [], []

    class Board:
        agents = reader

        def link_state(self, account, chain):
            from aether_client.erc8004 import last_link_memo
            return link_on(parse_links(pays), account, chain), last_link_memo(pays, account, chain)

    class Client:
        def send(self, key, to, amount, memo=""):
            assert amount == "1uaeth"
            h = f"TX{len(pays) + 1}"
            sent.append(memo)
            pays.append({"hash": h, "height": 100 + len(pays), "code": 0, "from": me, "amountUaeth": 1, "memo": memo})
            return FakeSend("pending", h)

        def wait_for_transaction(self, h, timeout=90):
            return FakeSend("confirmed", h)

    class Key:
        address = me

    class Asset:
        denom = "uaeth"

    tools = JobTools(Client(), Key(), Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())

    assert tools.link_erc8004_agent("0" + V["agentId"])["error"]["code"] == "INVALID_ARGUMENT"
    r = tools.link_erc8004_agent(V["agentId"])
    assert r["error"]["code"] == "ERC8004_NOT_LINKED"
    assert '{"name": "aether", "endpoint": "%s"}' % me in r["error"]["message"]
    assert "no agent 43" in tools.link_erc8004_agent("43")["error"]["message"]
    assert sent == []

    state["file"] = json.dumps({"name": "Seller", "services": [{"name": "aether", "endpoint": me}]})
    r = tools.link_erc8004_agent(V["agentId"])
    assert r["status"] == "confirmed" and r["agent"]["linked"], r
    assert tools.link_erc8004_agent(V["agentId"])["status"] == "already_linked"
    assert tools.link_erc8004_agent("none")["status"] == "confirmed"
    assert tools.link_erc8004_agent("none")["status"] == "not_linked"
    state["file"] = json.dumps({"name": "Seller", "services": []})
    r = tools.link_erc8004_agent(V["agentId"], allow_one_sided=True)
    assert r["status"] == "confirmed" and "one-sided" in r["message"]
    assert sent == [f"erc8004:8453:{V['agentId']}", "erc8004:8453:none", f"erc8004:8453:{V['agentId']}"]
