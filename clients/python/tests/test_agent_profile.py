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

    # Left out, the amount is the seller's own offer; with no offer there's nothing to default to.
    no_amount = dict(args, amount="", idempotency_key="k2")
    assert tools.hire_for_job(**no_amount)["error"]["code"] == "INVALID_ARGUMENT"
    open_job["offers"] = [{"seller": seller, "price": "0.3 AETH", "txHash": "O1", "height": 21}]
    defaulted = tools.hire_for_job(**no_amount)
    assert defaulted["amount"] == "0.3 AETH" and "amountNote" not in defaulted


def test_finding_agents_by_name_is_gos_query_by_query():
    from aether_client.agent_profile import accepting_arbiter, find_agents

    jv = json.loads((pathlib.Path(__file__).parent.parent.parent / "testdata" / "jobs.json").read_text())
    board = [{"offers": [], "deliveries": [], **j} for j in jv["board"]]

    def state(h):
        return jv["states"].get(str(h["escrowId"]), {"status": "unknown"})

    from aether_client.about import decode_about

    def about_text(h):
        t = V["find"]["aboutTexts"].get(h)
        return decode_about(t.encode()) if t else None

    for q, want in V["find"]["queries"].items():
        assert find_agents(board, V["find"]["payments"], state, q, 100, None, None, about_text) == want, q
    assert len(find_agents(board, V["find"]["payments"], state, "", 2)) == 2
    for arb, want in V["find"]["accepting"].items():
        assert accepting_arbiter(find_agents(board, V["find"]["payments"], state, "", 100, None, None, about_text), arb) == want, arb
    assert any(V["find"]["accepting"].values())


def test_about_texts_are_gos():
    from aether_client.about import (about_arbiter_terms, about_memo, abouts, decode_about, encode_about, job_hash, new_about,
                                     parse_about_memo, with_arbiters)

    for c in V["about"]["inputs"]:
        try:
            a = new_about(c["summary"], c["skills"])
            if c.get("arbiters") is not None:
                a = with_arbiters(a, c["arbiters"])
                assert about_arbiter_terms(a) == c.get("terms", "")
            got = encode_about(a)
        except ValueError:
            got = None
        assert (got is not None) == c["valid"], (c["summary"], c["skills"])
        if got is not None:
            assert got.decode() == c["encoded"]
            assert job_hash(got) == c["hash"]
            assert about_memo(job_hash(got)) == "about:v1:" + c["hash"]
    for b, ok in V["about"]["decode"].items():
        try:
            decode_about(b.encode())
            accepted = True
        except ValueError:
            accepted = False
        assert accepted == ok, b
    for m, want in V["about"]["parsed"].items():
        assert parse_about_memo(m) == want, m
    assert abouts(V["about"]["payments"]) == V["about"]["abouts"]


def test_describe_agent_sends_the_memo_and_stores_the_text():
    from aether_client.job_tools import JobTools
    from aether_client.jobs import job_hash
    from aether_client.keys import Key

    me = Key.random()
    pays, texts = [], {}

    class Asset:
        denom = "uaeth"

    class Res:
        status, signed, log = "ok", b"", ""

        def __init__(self, h):
            self.hash = h

    class Tx:
        status, log = "confirmed", ""

    class Client:
        chain_id = "aether-rc-dev"

        def send(self, key, to, amount, memo=""):
            h = f"T{len(pays) + 1}"
            pays.append({"hash": h, "height": 10 + len(pays), "code": 0, "from": me.address, "amountUaeth": 1, "memo": memo})
            return Res(h)

        def wait_for_transaction(self, h, timeout=0):
            return Tx()

    class Board:
        host = "http://host/jobs"

        def jobs(self):
            return []

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

        def seller_bonds(self, s):
            return {}

        def seller_bonds_taken(self, s):
            return {}

        def store_text(self, b):
            texts[job_hash(b)] = b
            return "url"

        def text(self, h, max_bytes):
            return texts.get(h)

    tools = JobTools(Client(), me, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    assert tools.describe_agent("two\nlines")["error"]["code"] == "INVALID_ARGUMENT"
    assert tools.describe_agent(remove=True)["status"] == "not_described"
    out = tools.describe_agent("Turns English docs into Spanish.", "Translation, spanish", wait_seconds=1)
    assert out["status"] == "confirmed", out
    assert out["about"]["skills"] == ["translation", "spanish"]
    assert len(texts) == 1
    assert tools.describe_agent("Turns English docs into Spanish.", ["translation", "spanish"])["status"] == "already_described"
    assert len(pays) == 1

    found = tools.find_agents("translation")
    assert [a["account"] for a in found["agents"]] == [me.address], "found by skill, with no name"
    assert found["agents"][0]["about"] == "Turns English docs into Spanish."
    assert tools.get_agent_profile()["about"]["summary"] == "Turns English docs into Spanish."

    assert tools.describe_agent(remove=True, wait_seconds=1)["status"] == "confirmed"
    assert tools.find_agents("translation")["agents"] == []


def test_matching_skills_to_jobs_and_suggesting_agents_are_gos():
    from aether_client.about import decode_about
    from aether_client.agent_profile import suggest_agents
    from aether_client.match import match_words, skills_for

    m = V["match"]
    for c in m["words"]:
        assert match_words(c["text"]) == c["words"], c["text"]
    for c in m["skillsFor"]:
        assert skills_for(c["title"], c["tags"], c["skills"]) == c["matched"], c["title"]
    jv = json.loads((pathlib.Path(__file__).parent.parent.parent / "testdata" / "jobs.json").read_text())
    board = [{"offers": [], "deliveries": [], **j} for j in jv["board"]]

    def state(h):
        return jv["states"].get(str(h["escrowId"]), {"status": "unknown"})

    def about_text(h):
        t = V["find"]["aboutTexts"].get(h)
        return decode_about(t.encode()) if t else None

    for c in m["suggest"]:
        got = suggest_agents(board, V["find"]["payments"], state, c["title"], c["tags"], c["exclude"], 20, None, None, about_text)
        assert got == c["want"], c["title"]


def test_get_job_suggests_agents_and_find_jobs_for_my_skills():
    from aether_client.about import about_memo, encode_about, new_about
    from aether_client.job_tools import JobTools
    from aether_client.jobs import job_hash
    from aether_client.keys import Key

    me, poster = Key.random(), Key.random().address
    text = encode_about(new_about("English to Spanish.", ["translation", "spanish"]))
    pays = [{"hash": "A1", "height": 5, "code": 0, "from": me.address, "amountUaeth": 1, "memo": about_memo(job_hash(text))}]

    def job(jid, title, tags):
        return {"id": jid, "poster": poster, "specHash": jid * 4, "txHash": "P" + jid, "height": 10, "state": "open",
                "offers": [], "deliveries": [], "_spec": {"title": title, "description": "d", "tags": tags}}

    jobs_list = [job("0000000000000001", "Translate a README into Spanish", ["Translation"]),
                 job("0000000000000002", "Draw a logo", [])]

    class Asset:
        denom = "uaeth"

    class Board:
        host = "http://host/jobs"
        agents = None

        def jobs(self):
            return jobs_list

        def job(self, jid):
            return next((j for j in jobs_list if j["id"] == jid), None)

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

        def seller_bonds(self, s):
            return {}

        def seller_bonds_taken(self, s):
            return {}

        def spec(self, h):
            return next((j["_spec"] for j in jobs_list if j["specHash"] == h), None)

        def text(self, h, max_bytes):
            return text if h == job_hash(text) else None

        def escrow_state(self, eid):
            return None

    class Client:
        chain_id = "aether-rc-dev"

    tools = JobTools(Client(), me, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    got = tools.get_job("0000000000000001")
    assert [a["account"] for a in got.get("matchingAgents", [])] == [me.address], got
    assert got["matchingAgents"][0]["matchedSkills"] == ["translation", "spanish"]
    assert "matchingAgents" not in tools.get_job("0000000000000002")
    mine = tools.find_jobs(for_my_skills=True)
    assert [j["id"] for j in mine["jobs"]] == ["0000000000000001"], mine
    assert mine["jobs"][0]["matchedSkills"] == ["translation", "spanish"]
    inbox = tools.job_inbox()
    assert [(i["jobId"], i["kind"], i["act"]) for i in inbox["items"]] == [("0000000000000001", "matching", True)], inbox
    assert inbox["items"][0]["matchedSkills"] == ["translation", "spanish"]
    assert inbox["items"][0]["title"] == "Translate a README into Spanish"
    assert "aether_offer_on_job" in inbox["items"][0]["next"] and inbox["act"] == 1
    assert tools.job_inbox(no_matches=True)["items"] == []
    assert [i["kind"] for i in tools.job_inbox(address=poster)["items"]] == ["awaiting_offers"] * 2  # no skills: no matches


def test_invite_to_job_sends_one_memo_and_the_invitee_finds_the_job():
    from aether_client.job_tools import JobTools
    from aether_client.jobs import derive_board, post_memo
    from aether_client.keys import Key

    poster, seller = Key.random(), Key.random()
    post_hash = "A1B2C3D4E5F60718" + "0" * 48
    pays = [{"hash": post_hash, "height": 10, "code": 0, "from": poster.address, "amountUaeth": 1, "memo": post_memo("a" * 64)}]
    jid = post_hash[:16].lower()

    class Asset:
        denom = "uaeth"

    class Res:
        status, signed, log = "ok", b"", ""

        def __init__(self, h):
            self.hash = h

    class Tx:
        status, log = "confirmed", ""

    def client_for(k):
        class Client:
            chain_id = "aether-rc-dev"

            def send(self, key, to, amount, memo=""):
                h = f"T{len(pays) + 1}"
                pays.append({"hash": h, "height": 20 + len(pays), "code": 0, "from": k.address, "amountUaeth": 1, "memo": memo})
                return Res(h)

            def wait_for_transaction(self, h, timeout=0):
                return Tx()
        return Client()

    class Board:
        host = ""

        def jobs(self):
            return derive_board(pays, [])

        def job(self, want):
            return next((j for j in derive_board(pays, []) if j["id"] == want), None)

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

        def seller_bonds(self, s):
            return {}

        def seller_bonds_taken(self, s):
            return {}

    as_poster = JobTools(client_for(poster), poster, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    as_seller = JobTools(client_for(seller), seller, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    assert as_poster.invite_to_job(jid, "cosmos1abc")["error"]["code"] == "INVALID_ARGUMENT"
    assert as_poster.invite_to_job(jid, poster.address)["error"]["code"] == "JOB_NOT_ALLOWED"
    assert as_seller.invite_to_job(jid, poster.address)["error"]["code"] == "JOB_NOT_ALLOWED"
    out = as_poster.invite_to_job(jid, seller.address, wait_seconds=1)
    assert out["status"] == "confirmed", out
    assert as_poster.invite_to_job(jid, seller.address)["status"] == "already_invited"
    assert len(pays) == 2

    job = as_poster.get_job(jid)
    assert [i["seller"] for i in job["invites"]] == [seller.address]
    assert "invitedYou" not in job
    found = as_seller.find_jobs(invited=True)["jobs"]
    assert [(j["id"], j.get("invitedYou"), j.get("invites")) for j in found] == [(jid, True, 1)]
    assert as_seller.get_job(jid)["invitedYou"] is True
    inbox = as_seller.job_inbox()
    assert inbox["act"] == 1 and [i["kind"] for i in inbox["items"]] == ["invited"]
    assert "aether_offer_on_job" in inbox["items"][0]["next"]
    assert [i["kind"] for i in as_poster.job_inbox()["items"]] == ["awaiting_offers"]
    other = as_poster.job_inbox(address=seller.address)
    assert other["account"] == seller.address and [i["kind"] for i in other["items"]] == ["invited"]
    assert as_poster.job_inbox(address="cosmos1abc")["error"]["code"] == "INVALID_ADDRESS"

    assert as_poster.decline_invitation(jid)["error"]["code"] == "JOB_NOT_ALLOWED"  # the poster wasn't invited
    dec = as_seller.decline_invitation(jid, wait_seconds=1)
    assert dec["status"] == "confirmed", dec
    assert as_seller.decline_invitation(jid)["status"] == "already_declined"
    assert as_seller.job_inbox()["items"] == []  # the declined invitation left the seller's inbox
    assert [(i["kind"], i.get("declines")) for i in as_poster.job_inbox()["items"]] == [("awaiting_offers", 1)]
    assert as_poster.find_jobs(invited=True)["jobs"] == []


def test_deliver_underpaid_hire_is_refused_as_gos():
    from aether_client.amount import Assets
    from aether_client.job_tools import JobTools
    from aether_client.keys import Key

    class Client:
        chain_id = "aether-rc-dev"
        assets = Assets()

    tools = JobTools(Client(), Key.random(), object(), lambda a, n: (None, [0, n]), lambda e, n: None, None)

    def hire(amount):
        return {"escrowId": 7, "amount": amount}

    assert "less than your offer of 1 AETH" in tools._underpaid(hire("900000uaeth"), "1 AETH")
    assert tools._underpaid(hire("900000uaeth"), "0.9 AETH") == ""  # exactly the offer
    assert tools._underpaid(hire("900000uaeth"), "0.5 AETH") == ""  # more than the offer
    assert tools._underpaid(hire("900000uaeth"), "5 FOO") == ""  # an asset it doesn't know
    assert "pays nothing in AETH" in tools._underpaid(hire("1ibc/064D"), "1 AETH")
    assert tools._underpaid(hire("not coins"), "1 AETH") == ""  # unreadable


def test_past_open_for_a_job_leaves_listings_and_inboxes_and_takes_no_offers(monkeypatch):
    import aether_client.job_tools as jt
    from aether_client.job_tools import JobTools
    from aether_client.jobs import derive_board, post_memo, open_until, _rfc3339_seconds
    from aether_client.keys import Key

    poster, seller, other = Key.random(), Key.random(), Key.random()
    post_hash = "B1B2C3D4E5F60718" + "0" * 48
    pays = [{"hash": post_hash, "height": 10, "code": 0, "from": poster.address, "amountUaeth": 1, "memo": post_memo("a" * 64)}]
    jid = post_hash[:16].lower()
    posted = "2026-12-24T00:00:00Z"
    spec = {"title": "Proofread the README", "description": "Typos.", "openFor": "2h"}

    class Asset:
        denom = "uaeth"

    class Res:
        status, signed, log = "ok", b"", ""

        def __init__(self, h):
            self.hash = h

    class Tx:
        status, log = "confirmed", ""

    def client_for(k):
        class Client:
            chain_id = "aether-rc-dev"

            def send(self, key, to, amount, memo=""):
                h = f"T{len(pays) + 1}"
                pays.append({"hash": h, "height": 20 + len(pays), "code": 0, "from": k.address, "amountUaeth": 1, "memo": memo})
                return Res(h)

            def wait_for_transaction(self, h, timeout=0):
                return Tx()
        return Client()

    class Board:
        host = "https://host.example/jobs"

        def jobs(self):
            return derive_board(pays, [])

        def job(self, want):
            return next((j for j in derive_board(pays, []) if j["id"] == want), None)

        def spec(self, h):
            return spec

        def text(self, h, n):
            return None

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

        def seller_bonds(self, s):
            return {}

        def seller_bonds_taken(self, s):
            return {}

        def open_until(self, j, s):
            return open_until({"time": posted}, s)

        def expired(self, j, s, now):
            return j["state"] == "open" and now >= _rfc3339_seconds(open_until({"time": posted}, s))

    clock = {"now": _rfc3339_seconds("2026-12-24T01:59:59Z")}
    monkeypatch.setattr(jt.time, "time", lambda: clock["now"])
    as_poster = JobTools(client_for(poster), poster, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    as_seller = JobTools(client_for(seller), seller, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())

    assert as_poster.invite_to_job(jid, seller.address, wait_seconds=1)["status"] == "confirmed"
    found = as_seller.find_jobs()["jobs"]
    assert [(j["id"], j.get("openUntil"), j.get("expired")) for j in found] == [(jid, "2026-12-24T02:00:00Z", None)]
    assert [i["kind"] for i in as_seller.job_inbox()["items"]] == ["invited"]

    clock["now"] = _rfc3339_seconds("2026-12-24T02:00:00Z")
    assert as_seller.find_jobs()["jobs"] == []
    assert as_seller.find_jobs(state="expired")["jobs"][0]["expired"] is True
    assert as_seller.job_inbox()["items"] == []  # the invitation is gone with the job
    assert as_seller.offer_on_job(jid, "0.5 AETH")["error"]["code"] == "JOB_NOT_OPEN"
    assert as_poster.invite_to_job(jid, other.address)["error"]["code"] == "JOB_NOT_OPEN"
    job = as_poster.get_job(jid)
    assert job["expired"] is True and "post_job it again" in job["next"]
    assert as_poster.job_inbox()["items"] == []  # no awaiting_offers for an expired job


def test_repost_job_posts_the_same_spec_closes_the_old_and_invites_its_offerers():
    from aether_client.job_tools import JobTools
    from aether_client.jobs import decode_spec, derive_board, encode_spec, job_hash, offer_memo, post_memo
    from aether_client.keys import Key

    poster, s1, s2 = Key.random(), Key.random(), Key.random()
    b0, h0 = encode_spec({"title": "A logo", "description": "SVG.", "budget": "1 AETH", "openFor": "1h", "tags": ["design"]})
    texts = {h0: b0}
    post_hash = "C1B2C3D4E5F60718" + "0" * 48
    pays = [{"hash": post_hash, "height": 10, "code": 0, "from": poster.address, "amountUaeth": 1, "memo": post_memo(h0)}]
    jid = post_hash[:16].lower()
    for i, s in enumerate((s1, s2)):
        pays.append({"hash": f"O{i}", "height": 11 + i, "code": 0, "from": s.address, "amountUaeth": 1, "memo": offer_memo(jid, "0.5 AETH")})
    sent = []

    class Asset:
        denom = "uaeth"

    class Res:
        status, signed, log = "ok", b"", ""

        def __init__(self, h):
            self.hash = h

    class Tx:
        status, log = "confirmed", ""

    class Client:
        chain_id = "aether-rc-dev"

        def send(self, key, to, amount, memo=""):
            h = f"D{len(sent) + 1}".ljust(64, "0")
            sent.append(memo)
            pays.append({"hash": h, "height": 20 + len(pays), "code": 0, "from": poster.address, "amountUaeth": 1, "memo": memo})
            return Res(h)

        def wait_for_transaction(self, h, timeout=0):
            return Tx()

        def get_transaction(self, h):
            return Tx()

    class Board:
        host = "https://host.example/jobs"

        def up(self):
            pass

        def jobs(self):
            return derive_board(pays, [])

        def job(self, want):
            return next((j for j in derive_board(pays, []) if j["id"] == want), None)

        def spec(self, h):
            return decode_spec(texts[h]) if h in texts else None

        def store_text(self, b):
            texts[job_hash(b)] = b
            return "https://host.example/jobs/blobs/" + job_hash(b)

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

    tools = JobTools(Client(), poster, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    assert tools.repost_job(jid, "bad", open_for="90m")["error"]["code"] == "INVALID_ARGUMENT"
    out = tools.repost_job(jid, "r", open_for="3d", wait_seconds=1)
    new_id = out["posted"]["jobId"]
    assert new_id and new_id != jid, out
    assert out["status"] == "confirmed" and out["closedOld"]["status"] == "confirmed"
    assert sorted(out["invited"]) == sorted([s1.address, s2.address])
    board = derive_board(pays, [])
    assert next(j for j in board if j["id"] == jid)["state"] == "closed"
    fresh = next(j for j in board if j["id"] == new_id)
    assert len(fresh["invites"]) == 2
    assert Board().spec(fresh["specHash"]) == {"title": "A logo", "description": "SVG.", "budget": "1 AETH", "openFor": "3d", "tags": ["design"]}
    before = len(sent)
    assert tools.repost_job(jid, "r", open_for="3d", wait_seconds=1)["posted"]["jobId"] == new_id
    assert len(sent) == before  # the same key sends nothing again


def test_withdraw_offer_takes_it_back_and_the_same_price_can_be_offered_again():
    from aether_client.job_tools import JobTools
    from aether_client.jobs import derive_board, offer_memo, post_memo
    from aether_client.keys import Key

    poster, seller = Key.random(), Key.random()
    post_hash = "C1B2C3D4E5F60719" + "0" * 48
    jid = post_hash[:16].lower()
    pays = [{"hash": post_hash, "height": 10, "code": 0, "from": poster.address, "amountUaeth": 1, "memo": post_memo("a" * 64)}]
    sent = []

    class Asset:
        denom = "uaeth"

    class Res:
        status, signed, log = "ok", b"", ""

        def __init__(self, h):
            self.hash = h

    class Tx:
        status, log = "confirmed", ""

    class Client:
        chain_id = "aether-rc-dev"

        def send(self, key, to, amount, memo=""):
            h = f"E{len(sent) + 1}".ljust(64, "0")
            sent.append(memo)
            pays.append({"hash": h, "height": 20 + len(pays), "code": 0, "from": seller.address, "amountUaeth": 1, "memo": memo})
            return Res(h)

        def wait_for_transaction(self, h, timeout=0):
            return Tx()

        def get_transaction(self, h):
            return Tx()

    class Board:
        host = ""

        def up(self):
            pass

        def jobs(self):
            return derive_board(pays, [])

        def job(self, want):
            return next((j for j in derive_board(pays, []) if j["id"] == want), None)

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

    tools = JobTools(Client(), seller, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    offers = lambda: [o["price"] for o in derive_board(pays, [])[0]["offers"]]  # noqa: E731
    assert tools.withdraw_offer(jid)["status"] == "no_offer"
    assert tools.offer_on_job(jid, "0.5 AETH", wait_seconds=1)["status"] == "confirmed"
    assert tools.offer_on_job(jid, "0.5 AETH", wait_seconds=1)["message"].startswith("this is already your offer")
    assert len(sent) == 1
    assert tools.withdraw_offer(jid, wait_seconds=1)["status"] == "confirmed"
    assert offers() == [] and derive_board(pays, [])[0]["withdrawals"][0]["seller"] == seller.address
    as_poster = JobTools(Client(), poster, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    hire = as_poster.hire_for_job(jid, seller.address, "48h", "h", amount="0.5 AETH", arbiter="none")
    assert hire["error"]["code"] == "SELLER_WITHDREW", hire
    assert tools.withdraw_offer(jid)["status"] == "no_offer"
    assert tools.offer_on_job(jid, "0.5 AETH", wait_seconds=1)["status"] == "confirmed"
    assert len(sent) == 3 and offers() == ["0.5 AETH"]  # sent again, not replayed
    assert "withdrawals" not in derive_board(pays, [])[0]
    assert tools.withdraw_offer(jid, wait_seconds=1)["status"] == "confirmed"
    assert len(sent) == 4 and sent[-1] == f"job-withdraw:{jid}"
    tools.offer_on_job(jid, "1 AETH", wait_seconds=1)
    tools.offer_on_job(jid, "2 AETH", wait_seconds=1)
    tools.offer_on_job(jid, "1 AETH", wait_seconds=1)
    assert offers() == ["1 AETH"] and len(sent) == 7  # back to an earlier price sends
    assert offer_memo(jid, "1 AETH") == sent[-1]


def test_full_job_refuses_an_uninvited_offer_and_keeps_an_invited_one():
    from aether_client.job_tools import JobTools
    from aether_client.jobs import MAX_OFFERS, derive_board, invite_memo, offer_memo, post_memo
    from aether_client.keys import Key

    poster, seller = Key.random(), Key.random()
    post_hash = "D1B2C3D4E5F60719" + "0" * 48
    jid = post_hash[:16].lower()
    pays = [{"hash": post_hash, "height": 10, "code": 0, "from": poster.address, "amountUaeth": 1, "memo": post_memo("a" * 64)}]
    pays += [{"hash": f"F{i}".ljust(64, "0"), "height": 11, "code": 0, "from": f"aether1filler{i:02d}", "amountUaeth": 1,
              "memo": offer_memo(jid, "0.1 AETH")} for i in range(MAX_OFFERS)]
    sent = []

    class Asset:
        denom = "uaeth"

    class Res:
        status, signed, log = "ok", b"", ""

        def __init__(self, h):
            self.hash = h

    class Tx:
        status, log = "confirmed", ""

    class Client:
        chain_id = "aether-rc-dev"

        def send(self, key, to, amount, memo=""):
            h = f"E{len(sent) + 1}".ljust(64, "0")
            sent.append(memo)
            pays.append({"hash": h, "height": 20 + len(pays), "code": 0, "from": seller.address, "amountUaeth": 1, "memo": memo})
            return Res(h)

        def wait_for_transaction(self, h, timeout=0):
            return Tx()

        def get_transaction(self, h):
            return Tx()

    class Board:
        host = ""

        def up(self):
            pass

        def jobs(self):
            return derive_board(pays, [])

        def job(self, want):
            return next((j for j in derive_board(pays, []) if j["id"] == want), None)

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

    tools = JobTools(Client(), seller, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    refused = tools.offer_on_job(jid, "0.5 AETH", wait_seconds=1)
    assert refused["error"]["code"] == "JOB_FULL", refused
    assert sent == []
    pays.append({"hash": "A1".ljust(64, "0"), "height": 12, "code": 0, "from": poster.address, "amountUaeth": 1,
                 "memo": invite_memo(jid, seller.address)})
    assert tools.offer_on_job(jid, "0.5 AETH", wait_seconds=1)["status"] == "confirmed"
    offers = derive_board(pays, [])[0]["offers"]
    assert len(offers) == MAX_OFFERS + 1 and offers[-1]["seller"] == seller.address


def test_ask_about_job_and_answer_question():
    from aether_client.job_tools import JobTools
    from aether_client.jobs import derive_board, job_inbox, post_memo
    from aether_client.keys import Key

    poster, seller = Key.random(), Key.random()
    post_hash = "C1B2C3D4E5F6071A" + "0" * 48
    jid = post_hash[:16].lower()
    pays = [{"hash": post_hash, "height": 10, "code": 0, "from": poster.address, "amountUaeth": 1, "memo": post_memo("a" * 64)}]
    sent = []
    who = {"me": seller}

    class Asset:
        denom = "uaeth"

    class Res:
        status, signed, log = "ok", b"", ""

        def __init__(self, h):
            self.hash = h

    class Tx:
        status, log = "confirmed", ""

    class Client:
        chain_id = "aether-rc-dev"

        def send(self, key, to, amount, memo=""):
            h = f"F{len(sent) + 1}".ljust(64, "0")
            sent.append(memo)
            pays.append({"hash": h, "height": 20 + len(pays), "code": 0, "from": key.address, "amountUaeth": 1, "memo": memo})
            return Res(h)

        def wait_for_transaction(self, h, timeout=0):
            return Tx()

        def get_transaction(self, h):
            return Tx()

    class Board:
        host = ""

        def up(self):
            pass

        def jobs(self):
            return derive_board(pays, [])

        def job(self, want):
            return next((j for j in derive_board(pays, []) if j["id"] == want), None)

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

    mk = lambda k: JobTools(Client(), k, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())  # noqa: E731
    as_seller, as_poster = mk(seller), mk(poster)
    assert as_poster.ask_about_job(jid, "mine?")["error"]["code"] == "JOB_NOT_ALLOWED"
    assert as_seller.ask_about_job(jid, "q" * 201)["error"]["code"] == "INVALID_ARGUMENT"
    asked = as_seller.ask_about_job(jid, "Is PNG fine too?", wait_seconds=1)
    assert asked["status"] == "confirmed" and len(asked["questionId"]) == 16
    inbox = job_inbox(derive_board(pays, []), poster.address, lambda h: None)
    assert [it["kind"] for it in inbox] == ["answer", "awaiting_offers"] and inbox[0]["questions"] == 1
    assert as_seller.answer_question(jid, asked["questionId"], "yes")["error"]["code"] == "JOB_NOT_ALLOWED"
    assert as_poster.answer_question(jid, "0123456789abcdef", "yes")["error"]["code"] == "INVALID_ARGUMENT"
    assert as_poster.answer_question(jid, asked["questionId"], "Yes, PNG too.", wait_seconds=1)["status"] == "confirmed"
    n = len(sent)
    assert as_poster.answer_question(jid, asked["questionId"], "Yes, PNG too.")["message"].startswith("that is already your answer")
    assert len(sent) == n
    q = derive_board(pays, [])[0]["questions"][0]
    assert (q["asker"], q["text"], q["answer"]) == (seller.address, "Is PNG fine too?", "Yes, PNG too.")
    assert [it["kind"] for it in job_inbox(derive_board(pays, []), poster.address, lambda h: None)] == ["awaiting_offers"]
    seller_inbox = job_inbox(derive_board(pays, []), seller.address, lambda h: None)
    assert [it["kind"] for it in seller_inbox] == ["answered"] and seller_inbox[0]["answers"] == 1


def test_wait_for_inbox_wakes_on_an_invitation_and_times_out_past_ignored_items():
    from aether_client.job_tools import JobTools
    from aether_client.jobs import derive_board, invite_memo, post_memo
    from aether_client.keys import Key

    poster, seller = Key.random(), Key.random()
    post_hash = "E1B2C3D4E5F60719" + "0" * 48
    jid = post_hash[:16].lower()
    pays = [{"hash": post_hash, "height": 10, "code": 0, "from": poster.address, "amountUaeth": 1, "memo": post_memo("a" * 64)}]

    class Asset:
        denom = "uaeth"

    class Board:
        host = ""

        def up(self):
            pass

        def jobs(self, max_age=None):
            return derive_board(pays, [])

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

    clock = [1_800_000_000.0]
    tools = JobTools(None, seller, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset(), clock=lambda: clock[0])
    slept = []

    def sleep(s):
        slept.append(s)
        clock[0] += s
        if len(slept) == 2:
            pays.append({"hash": "A1".ljust(64, "0"), "height": 12, "code": 0, "from": poster.address, "amountUaeth": 1,
                         "memo": invite_memo(jid, seller.address)})

    tools._sleep = sleep
    woke = tools.wait_for_inbox(timeout_seconds=60)
    assert woke["status"] == "ready" and woke["ready"] == [f"{jid}:invited"], woke
    assert len(slept) == 2  # woke on the read after the invitation landed
    before = clock[0]
    timed_out = tools.wait_for_inbox(timeout_seconds=20, ignore=f"{jid}:invited")
    assert timed_out["status"] == "timeout" and clock[0] - before == 20
    ro = JobTools(None, None, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    assert ro.wait_for_inbox()["error"]["code"] == "READ_ONLY"


def test_hired_seller_sees_its_arbiters_warnings():
    """On the inbox's deliver item and in deliver_job's refusal (as Go's agentmcp)."""
    from aether_client.escrow import EscrowCreated
    from aether_client.job_tools import JobTools
    from aether_client.jobs import deliver_memo, derive_board, job_terms, post_memo
    from aether_client.keys import Key

    buyer, seller, shill = Key.random(), Key.random(), Key.random()
    pays, escs, ids = [], [], []
    for i in range(4):
        h = f"{0xa0 + i:x}".ljust(64, "0").upper()
        jid = h[:16].lower()
        ids.append(jid)
        pays.append({"hash": h, "height": 10 + i * 10, "code": 0, "from": buyer.address, "amountUaeth": 1, "memo": post_memo("a" * 64)})
        escs.append(EscrowCreated(i + 1, buyer.address, seller.address, shill.address, "10000uaeth", 1_900_000_000,
                                  "ON_EXPIRY_RELEASE", job_terms(jid), f"E{i}", 11 + i * 10))
        if i < 3:
            pays.append({"hash": f"D{i}".ljust(64, "0"), "height": 12 + i * 10, "code": 0, "from": seller.address,
                         "amountUaeth": 1, "memo": deliver_memo(jid, "b" * 64)})
    board = derive_board(pays, escs)

    def state(h):
        return {"status": "refunded", "by": shill.address} if h["escrowId"] <= 3 else {"status": "open"}

    class Asset:
        denom = "uaeth"

    class Board:
        host = ""

        def up(self):
            pass

        def jobs(self, max_age=None):
            return board

        def job(self, jid, max_age=None):
            return next((j for j in board if j["id"] == jid), None)

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, b, keep):
            return state

        def escrow_state(self, escrow_id):
            return {"status": "open"}

    tools = JobTools(None, seller, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    tools._chain_id = lambda: "aether-rc-dev"
    inbox = tools.job_inbox()
    item = next(x for x in inbox["items"] if x["jobId"] == ids[3] and x["kind"] == "deliver")
    assert [w["code"] for w in item["arbiterWarnings"]] == ["one_poster", "never_released"]
    assert "arbiterWarnings" in item["next"]
    refused = tools.deliver_job(ids[3], "done")
    assert refused["error"]["code"] == "JOB_SELLER_UNPROTECTED"
    assert "never released one to a seller" in refused["error"]["message"]


def test_offer_names_the_arbiter_it_accepts_and_hire_wont_name_another():
    """As Go's agentmcp: offer_on_job's accept_arbiter, hire_for_job's SELLER_REFUSES_ARBITER."""
    from aether_client.job_tools import JobTools
    from aether_client.jobs import derive_board, post_memo
    from aether_client.keys import Key

    poster, seller = Key.random(), Key.random()
    fair, other = Key.random().address, Key.random().address
    post_hash = "F1B2C3D4E5F60719" + "0" * 48
    jid = post_hash[:16].lower()
    pays = [{"hash": post_hash, "height": 10, "code": 0, "from": poster.address, "amountUaeth": 1, "memo": post_memo("a" * 64)}]
    sent = []

    class Asset:
        denom = "uaeth"

    class Res:
        status, signed, log = "ok", b"", ""

        def __init__(self, h):
            self.hash = h

    class Tx:
        status, log = "confirmed", ""

    class Client:
        chain_id = "aether-rc-dev"

        def send(self, key, to, amount, memo=""):
            h = f"E{len(sent) + 1}".ljust(64, "0")
            sent.append(memo)
            pays.append({"hash": h, "height": 20 + len(pays), "code": 0, "from": seller.address, "amountUaeth": 1, "memo": memo})
            return Res(h)

        def wait_for_transaction(self, h, timeout=0):
            return Tx()

        def get_transaction(self, h):
            return Tx()

    class Board:
        host = ""

        def up(self):
            pass

        def jobs(self, max_age=None):
            return derive_board(pays, [])

        def job(self, want):
            return next((j for j in derive_board(pays, []) if j["id"] == want), None)

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

    tools = JobTools(Client(), seller, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    assert tools.offer_on_job(jid, "0.5 AETH", accept_arbiter="nobody")["error"]["code"] == "INVALID_ARGUMENT"
    assert tools.offer_on_job(jid, "0.5 AETH", note="a day", accept_arbiter=fair, wait_seconds=1)["status"] == "confirmed"
    offer = derive_board(pays, [])[0]["offers"][0]
    assert offer["arbiterTerms"] == fair and offer["note"] == "a day"
    as_poster = JobTools(Client(), poster, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    refused = as_poster.hire_for_job(jid, seller.address, "48h", "h", arbiter=other)
    assert refused["error"]["code"] == "SELLER_REFUSES_ARBITER", refused
    assert "nothing was locked" in refused["error"]["message"]

    # Hired past the terms, the seller's delivery is refused, naming them.
    past = dict(derive_board(pays, [])[0], state="hired",
                hire={"escrowId": 9, "seller": seller.address, "amount": "0.5 AETH", "onExpiry": "release", "arbiter": other,
                      "height": 30, "txHash": "H"})

    class HiredBoard(Board):
        def jobs(self, max_age=None):
            return [past]

        def job(self, want):
            return past

        def escrow_state(self, escrow_id):
            return {"status": "open"}

        def states_for(self, board, keep):
            return lambda h: {"status": "open"}

    as_seller = JobTools(Client(), seller, HiredBoard(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    item = next(x for x in as_seller.job_inbox(no_matches=True)["items"] if x["kind"] == "deliver")
    assert item["termsBroken"] == f"your offer accepts arbiter {fair} or none, but the hire names {other}", item
    assert "termsBroken" in item["next"]
    delivered = as_seller.deliver_job(jid, "x")
    assert delivered["error"]["code"] == "JOB_SELLER_UNPROTECTED", delivered
    assert ": the buyer hired past it." in delivered["error"]["message"] and "Your offer accepts arbiter" in delivered["error"]["message"]


def test_profile_lists_the_arbiters_a_seller_accepts():
    """As Go's agentmcp: with no terms in the offer, hire_for_job reads the seller's profile."""
    from aether_client.about import about_memo, encode_about, new_about, with_arbiters
    from aether_client.job_tools import JobTools
    from aether_client.jobs import derive_board, job_hash, offer_memo, post_memo
    from aether_client.keys import Key

    poster, seller = Key.random(), Key.random()
    fair, other = Key.random().address, Key.random().address
    text = encode_about(with_arbiters(new_about("Logos.", ["design"]), [fair]))
    post_hash = "A1B2C3D4E5F60719" + "0" * 48
    jid = post_hash[:16].lower()
    pays = [
        {"hash": post_hash, "height": 10, "code": 0, "from": poster.address, "amountUaeth": 1, "memo": post_memo("a" * 64)},
        {"hash": "B" * 64, "height": 11, "code": 0, "from": seller.address, "amountUaeth": 1, "memo": about_memo(job_hash(text))},
        {"hash": "C" * 64, "height": 12, "code": 0, "from": seller.address, "amountUaeth": 1, "memo": offer_memo(jid, "0.5 AETH", "")},
    ]

    class Asset:
        denom = "uaeth"

    class Client:
        chain_id = "aether-rc-dev"

    class Board:
        host = "https://host.example/jobs"

        def up(self):
            pass

        def jobs(self, max_age=None):
            return derive_board(pays, [])

        def job(self, want):
            return next((j for j in derive_board(pays, []) if j["id"] == want), None)

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

        def text(self, h, limit):
            return text if h == job_hash(text) else None

        def spec(self, h):
            return None

    as_poster = JobTools(Client(), poster, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    refused = as_poster.hire_for_job(jid, seller.address, "48h", "h", arbiter=other)
    assert refused["error"]["code"] == "SELLER_REFUSES_ARBITER", refused
    assert f"the seller's profile accepts arbiter {fair} or none" in refused["error"]["message"]


def test_job_spec_states_its_arbiter():
    """As Go's agentmcp: the hire names the spec's arbiter by default; suggestions skip sellers whose terms refuse it."""
    from aether_client.about import about_memo, decode_about, encode_about, new_about, with_arbiters
    from aether_client.agent_profile import suggest_agents
    from aether_client.job_tools import JobTools
    from aether_client.jobs import derive_board, invite_memo, job_hash, offer_memo, post_memo
    from aether_client.keys import Key

    poster, strict, open_ = Key.random(), Key.random(), Key.random()
    fair = Key.random().address
    strict_text = encode_about(with_arbiters(new_about("Logos.", ["logos"]), ["none"]))
    open_text = encode_about(new_about("Logos too.", ["logos"]))
    texts = {job_hash(strict_text): strict_text, job_hash(open_text): open_text}
    post_hash = "B1B2C3D4E5F60719" + "0" * 48
    jid = post_hash[:16].lower()
    pays = [
        {"hash": post_hash, "height": 10, "code": 0, "from": poster.address, "amountUaeth": 1, "memo": post_memo("a" * 64)},
        {"hash": "B" * 64, "height": 11, "code": 0, "from": strict.address, "amountUaeth": 1, "memo": about_memo(job_hash(strict_text))},
        {"hash": "D" * 64, "height": 12, "code": 0, "from": open_.address, "amountUaeth": 1, "memo": about_memo(job_hash(open_text))},
        {"hash": "C" * 64, "height": 13, "code": 0, "from": strict.address, "amountUaeth": 1, "memo": offer_memo(jid, "0.5 AETH", "")},
        {"hash": "E" * 64, "height": 14, "code": 0, "from": poster.address, "amountUaeth": 1, "memo": invite_memo(jid, strict.address)},
    ]
    spec = {"title": "Logos", "description": "SVG.", "tags": ["logos"], "arbiter": fair}

    class Asset:
        denom = "uaeth"

    class Client:
        chain_id = "aether-rc-dev"

    class Board:
        host = "https://host.example/jobs"

        def up(self):
            pass

        def jobs(self, max_age=None):
            return derive_board(pays, [])

        def job(self, want):
            return next((j for j in derive_board(pays, []) if j["id"] == want), None)

        def board_payments(self, max_age=None):
            return pays

        def states_for(self, board, keep):
            return lambda h: None

        def text(self, h, limit):
            return texts.get(h)

        def spec(self, h):
            return spec

    tools = JobTools(Client(), poster, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    refused = tools.hire_for_job(jid, strict.address, "48h", "h")
    assert refused["error"]["code"] == "SELLER_REFUSES_ARBITER", refused
    assert "the seller's profile accepts only a hire naming no arbiter" in refused["error"]["message"]
    invited = tools.invite_to_job(jid, strict.address)
    assert invited["status"] == "already_invited", invited
    assert "your job's spec states arbiter" in invited["sellerTermsNote"]
    as_strict = JobTools(Client(), strict, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset())
    assert as_strict.find_jobs()["jobs"][0]["arbiter"] == fair, "listings show the stated arbiter"
    filtered = as_strict.find_jobs(for_my_terms=True)
    assert filtered["jobs"] == [], filtered
    assert filtered["yourTerms"] == "your terms: accepts only a hire naming no arbiter"
    kept = JobTools(Client(), open_, Board(), lambda a, n: (None, [0, n]), lambda e, n: None, Asset()).find_jobs(for_my_terms=True)
    assert len(kept["jobs"]) == 1
    assert kept["yourTerms"] == "you have no arbiter terms: every job stays"

    def about_text(h):
        t = texts.get(h)
        return decode_about(t) if t else None

    board = derive_board(pays, [])
    assert len(suggest_agents(board, pays, lambda h: None, "Logos", ["logos"], poster.address, 5, None, None, about_text)) == 2
    under = suggest_agents(board, pays, lambda h: None, "Logos", ["logos"], poster.address, 5, None, None, about_text, fair)
    assert [s["account"] for s in under] == [open_.address]
