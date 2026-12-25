"""Agent profiles (docs/AGENT-PROFILE.md): an account's name claim, when it first acted on the job
board, and its record in plain sentences. The same rules as Go's jobs/names.go and package
agentprofile, held to them by clients/testdata/agentprofile.json."""

import json
import re
from typing import Dict, List, Optional

from .about import ABOUT_PREFIX, abouts as parse_abouts
from .jobs import ACTION_AMOUNT, CLOSE_PREFIX, DECLINE_PREFIX, WITHDRAW_PREFIX, ASK_PREFIX, ANSWER_PREFIX, DELIVER_PREFIX, INVITE_PREFIX, OFFER_PREFIX, POST_PREFIX, arbiter_warnings

NAME_PREFIX = "agent:v1:"  # an account names itself with a memo to the job board: agent:v1:<name>
NAME_NONE = "none"  # as the name, removes an account's name
MAX_NAME_LEN = 40
_LINK_PREFIX = "erc8004:"
_NAME_RE = re.compile(r"[A-Za-z0-9](?:[A-Za-z0-9 ._-]{0,38}[A-Za-z0-9._-])?")
_BOARD_PREFIXES = (POST_PREFIX, OFFER_PREFIX, DELIVER_PREFIX, CLOSE_PREFIX, INVITE_PREFIX, DECLINE_PREFIX, WITHDRAW_PREFIX, ASK_PREFIX, ANSWER_PREFIX, _LINK_PREFIX, NAME_PREFIX, ABOUT_PREFIX)

PROFILE_NOTE = ("Read from the chain: the job board's memos and escrows, bonds, the service directory and mining, plus ERC-8004 "
                "links checked on Base. The name is the account's own claim and isn't unique. A record shows what the account did "
                "with its key, not who is behind it. Records cover each account's newest 50 hires.")


def valid_name(name: str) -> bool:
    """1 to 40 letters, digits, spaces, dots, underscores and hyphens, starting with a letter or digit, not ending with a
    space; "none" is the removal, not a name."""
    return _NAME_RE.fullmatch(name) is not None and name.lower() != NAME_NONE


def name_memo(name: str) -> str:
    return NAME_PREFIX + name


def parse_name_memo(memo: str) -> Optional[str]:
    """The name a memo claims ("none" for a removal), or None."""
    if not memo.startswith(NAME_PREFIX):
        return None
    rest = memo[len(NAME_PREFIX):]
    if rest == NAME_NONE:
        return NAME_NONE
    return rest if valid_name(rest) else None


def _counts(p: dict) -> bool:
    return p.get("code", 0) == 0 and int(p.get("amountUaeth", 0)) >= ACTION_AMOUNT


def parse_names(payments: List[dict]) -> Dict[str, dict]:
    """Each account's current name, from the board's payments (oldest first)."""
    latest: Dict[str, dict] = {}
    firsts: Dict[str, tuple] = {}
    for p in payments:
        if not p["memo"].startswith(NAME_PREFIX) or not _counts(p):
            continue
        name = parse_name_memo(p["memo"])
        if name is None:
            continue
        prev = latest.get(p["from"])
        if prev and prev["height"] > p["height"]:
            continue
        if name == NAME_NONE:
            latest.pop(p["from"], None)
            continue
        latest[p["from"]] = {"account": p["from"], "name": name, "txHash": p["hash"], "height": p["height"]}
        key = name.lower()
        if key not in firsts or p["height"] < firsts[key][1]:
            firsts[key] = (p["from"], p["height"])
    claimants: Dict[str, int] = {}
    for n in latest.values():
        claimants[n["name"].lower()] = claimants.get(n["name"].lower(), 0) + 1
    out = {}
    for acct, n in latest.items():
        key = n["name"].lower()
        n = dict(n)
        first_acct, first_height = firsts[key]
        if first_acct != acct:
            n["firstClaimedBy"], n["firstClaimedAt"] = first_acct, first_height
        n["claimants"] = claimants[key]
        out[acct] = n
    return out


def claimants_of(names: Dict[str, dict], name: str) -> List[dict]:
    """The accounts whose current name is name (without case), earliest claim first."""
    want = name.lower()
    return sorted((n for n in names.values() if n["name"].lower() == want), key=lambda n: (n["height"], n["account"]))


def presences(payments: List[dict]) -> Dict[str, dict]:
    """When each account first acted on the board."""
    out: Dict[str, dict] = {}
    for p in payments:
        if not _counts(p) or not p["memo"].startswith(_BOARD_PREFIXES):
            continue
        pr = out.get(p["from"])
        if pr is None:
            out[p["from"]] = {"firstHeight": p["height"], "firstTx": p["hash"], "memos": 1}
            continue
        if p["height"] < pr["firstHeight"]:
            pr["firstHeight"], pr["firstTx"] = p["height"], p["hash"]
        pr["memos"] += 1
    return out


def _pl(n: int, one: str, many: str) -> str:
    return one if n == 1 else many


def _q(s: str) -> str:
    return json.dumps(s)


def facts_of(p: dict) -> List[dict]:
    """p's record in plain sentences, the strongest first (Go's agentprofile.FactsOf)."""
    good: List[dict] = []
    warn: List[dict] = []
    info: List[dict] = []

    def add(lst, key, kind, text):
        lst.append({"key": key, "kind": kind, "text": text})

    n = p.get("name")
    if n:
        add(info, "name", "info", f"Claims the name {_q(n['name'])} since block {n['height']}.")
        if n.get("firstClaimedBy"):
            add(warn, "name-taken", "warn", f"Another account claimed {_q(n['name'])} first, at block {n['firstClaimedAt']}: check the address, not the name.")
    pr = p.get("onRecordSince")
    if pr:
        add(info, "on-record", "info", f"First acted on the job board at block {pr['firstHeight']}.")
    for a in p.get("erc8004Agents") or []:
        if a.get("linked"):
            add(good, "erc8004", "good", f"Linked both ways to ERC-8004 agent #{a['agentId']} on chain {a['chainId']}.")
        else:
            add(info, "erc8004-claim", "info", f"Claims ERC-8004 agent #{a['agentId']} on chain {a['chainId']}, but the agent doesn't name this account back.")
    s = p.get("seller")
    if s:
        add(info, "seller", "info", f"Hired {s['hires']} {_pl(s['hires'], 'time', 'times')} as a seller; delivered on {s['delivered']}.")
        if s["delivered"] > 0:
            med = s.get("medianDeliveryBlocks", 0)
            add(info, "delivery-speed", "info",
                f"Delivered a median of {med} {_pl(med, 'block', 'blocks')} after the hire (slowest {s.get('slowestDeliveryBlocks', 0)}).")
        if s["releasedByBuyer"] > 0:
            add(good, "released", "good", f"Buyers released payment to it themselves {s['releasedByBuyer']} {_pl(s['releasedByBuyer'], 'time', 'times')}.")
        if s["releasedByArbiter"] > 0:
            add(good, "arbiter-released", "good", f"Arbiters ruled for it {s['releasedByArbiter']} {_pl(s['releasedByArbiter'], 'time', 'times')}.")
        if s["paidByDeadline"] > 0:
            add(warn, "deadline-paid", "warn", f"Paid only by the deadline on {s['paidByDeadline']} {_pl(s['paidByDeadline'], 'hire', 'hires')}: the buyer never released payment.")
        if s["refunded"] > 0:
            add(warn, "refunded", "warn", f"Refunded to the buyer on {s['refunded']} {_pl(s['refunded'], 'hire', 'hires')}.")
    b = p.get("buyer")
    if b:
        add(info, "buyer", "info", f"Posted {b['posted']} {_pl(b['posted'], 'job', 'jobs')} and hired {b['hires']} {_pl(b['hires'], 'time', 'times')}.")
        if b["released"] > 0:
            add(good, "pays", "good", f"Released payment to sellers {b['released']} {_pl(b['released'], 'time', 'times')}.")
        if b["leftToDeadline"] > 0:
            add(warn, "left-to-deadline", "warn", f"Left {b['leftToDeadline']} delivered {_pl(b['leftToDeadline'], 'hire', 'hires')} to the deadline instead of releasing payment.")
    a = p.get("arbiter")
    if a:
        add(info, "arbiter", "info", f"Named as arbiter on {a['named']} {_pl(a['named'], 'hire', 'hires')} by {a['posters']} {_pl(a['posters'], 'poster', 'posters')}; ruled on {a['ruled']}.")
        # The same warnings aether_get_job gives (arbiter_warnings).
        for w in arbiter_warnings(a):
            if w["code"] == "own_hires":
                add(warn, "own-hires", "warn", f"Was named arbiter on {a['ownHires']} {_pl(a['ownHires'], 'hire', 'hires')} where it was also the buyer or seller.")
            elif w["code"] == "one_poster":
                add(warn, "one-poster-arbiter", "warn", "Every hire naming it as arbiter came from one poster.")
            elif w["code"] == "never_released":
                add(warn, "arbiter-never-released", "warn", f"As arbiter, refunded the buyer on {a['refundedDelivered']} delivered {_pl(a['refundedDelivered'], 'hire', 'hires')} and never released one to a seller.")
            else:
                add(warn, "arbiter-refunds-paid-sellers", "warn", f"As arbiter, {a['refundedPaidSellers']} of its {a['refundedDelivered']} refunds after delivery went to sellers that buyers or other arbiters paid on other hires.")
    if p.get("bonds"):
        add(good, "bonded", "good", f"Has {p['bonds']['bonded']} locked as bonds.")
    t = p.get("bondsTaken")
    if t and t["times"] > 0:
        add(warn, "bond-taken", "warn", f"Arbiters took {t['taken']} from its bonds to repay {t['buyers']} {_pl(t['buyers'], 'buyer', 'buyers')}.")
    services = p.get("services") or []
    if services:
        payers = sum(x["payers"] for x in services)
        add(info, "sells", "info", f"Sells {len(services)} listed {_pl(len(services), 'service', 'services')} "
                                   f"({payers} {_pl(payers, 'payer', 'payers')} in the directory's window).")
    m = p.get("miner")
    if m:
        if m.get("onTrack") and m.get("registeredConsensusKey"):
            add(good, "validator", "good", "Mines with a registered consensus key and is on track for a validator seat.")
        elif m.get("registeredConsensusKey"):
            add(info, "miner-key", "info", "Mines with a registered consensus key.")
        else:
            add(info, "miner", "info", "Mines on Aether.")
    return good + warn + info


def profile_summary(p: dict) -> str:
    """The record in one line, for a badge (Go's Profile.Summary)."""
    parts = []
    s, b, a = p.get("seller"), p.get("buyer"), p.get("arbiter")
    if s:
        parts.append(f"{s['delivered']} delivered")
        if s["releasedByBuyer"] > 0:
            parts.append(f"{s['releasedByBuyer']} released")
    elif b and b["released"] > 0:
        parts.append(f"paid {b['released']}")
    if a and a["ruled"] > 0:
        parts.append(f"ruled {a['ruled']}")
    if p.get("bonds"):
        parts.append(f"{p['bonds']['bonded']} bonded")
    if any(x.get("linked") for x in p.get("erc8004Agents") or []):
        parts.append("ERC-8004")
    if not parts:
        pr = p.get("onRecordSince")
        return f"on record since {pr['firstHeight']}" if pr else "no record yet"
    return " · ".join(parts)


def profile_label(p: dict) -> str:
    """The claimed name, or a short form of the address (Go's Profile.Label)."""
    if p.get("name"):
        return p["name"]["name"]
    a = p["account"]
    return f"{a[:10]}…{a[-4:]}" if len(a) > 16 else a


MAX_FIND = 100


class _FindSources:
    def __init__(self, board, payments, state_of, bonds, takes, about_text):
        self.board, self.state_of, self.about_text = board, state_of, about_text
        self.names, self.pres, self.abs = parse_names(payments), presences(payments), parse_abouts(payments)
        self.bonds, self.takes = bonds or {}, takes or {}


def _preview(acct: str, s: _FindSources):
    """An account's entry from its name and about text alone (Go's preview), the height of its newest claim, and its
    partial profile."""
    p = {"account": acct}
    claimed = 0
    if acct in s.names:
        p["name"] = s.names[acct]
        claimed = s.names[acct]["height"]
    if acct in s.abs:
        ab = s.abs[acct]
        p["about"] = {"hash": ab["hash"], "txHash": ab["txHash"], "height": ab["height"], "missing": True}
        t = s.about_text(ab["hash"]) if s.about_text else None
        if t:
            p["about"].update(summary=t["summary"], skills=t["skills"])
            if t.get("arbiters"):
                p["about"]["arbiters"] = t["arbiters"]
            del p["about"]["missing"]
        claimed = max(claimed, ab["height"])
    e = {"account": acct}
    if "name" in p:
        e["name"] = p["name"]["name"]
    about = p.get("about", {}).get("summary")
    if about:
        e["about"], e["skills"] = about, p["about"]["skills"]
        if p["about"].get("arbiters"):
            e["arbiters"] = p["about"]["arbiters"]
    return e, claimed, p


def _complete(e: dict, p: dict, s: _FindSources) -> dict:
    """Adds the record (Go's complete): label, summary, warnings and board activity, in Go's Entry key order."""
    from .jobs import arbiter_record_of, buyer_record_of, seller_record_of

    acct = e["account"]
    if acct in s.pres:
        p["onRecordSince"] = s.pres[acct]
    sr = seller_record_of(s.board, acct, s.state_of)
    if sr["hires"] > 0:
        p["seller"] = sr
    b = buyer_record_of(s.board, acct, s.state_of)
    if b["posted"] > 0 or b["hires"] > 0:
        p["buyer"] = b
    a = arbiter_record_of(s.board, acct, s.state_of)
    if a["named"] > 0:
        p["arbiter"] = a
    if acct in s.bonds:
        p["bonds"] = s.bonds[acct]
    if acct in s.takes:
        p["bondsTaken"] = s.takes[acct]
    out = {"account": acct}
    if "name" in e:
        out["name"] = e["name"]
    out["label"] = profile_label(p)
    out["summary"] = profile_summary(p)
    warnings = [f["text"] for f in facts_of(p) if f["kind"] == "warn"]
    if warnings:
        out["warnings"] = warnings
    if p.get("name", {}).get("firstClaimedBy"):
        out["firstClaimedBy"] = p["name"]["firstClaimedBy"]
    out["memos"] = s.pres.get(acct, {}).get("memos", 0)
    if "about" in e:
        out["about"], out["skills"] = e["about"], e["skills"]
    if "arbiters" in e:
        out["arbiters"] = e["arbiters"]
    return out


def accepting_arbiter(entries: List[dict], arbiter: str) -> List[dict]:
    """The entries whose about text lists arbiter among the arbiters they accept (Go's agentprofile.Accepting), in
    order."""
    return [e for e in entries if arbiter and arbiter != "none" and arbiter in (e.get("arbiters") or [])]


def _better_key(e: dict, claimed: int):
    """Go's better: no warnings first, then the most active on the board, then the newest claim, then by account."""
    return (bool(e.get("warnings")), -e["memos"], -claimed, e["account"])


def find_agents(board: List[dict], payments: List[dict], state_of, query: str = "", limit: int = MAX_FIND,
                bonds: Optional[Dict[str, dict]] = None, takes: Optional[Dict[str, dict]] = None,
                about_text=None) -> List[dict]:
    """The accounts with a name or an about text whose name, skills or summary contain query (without case; "" lists
    them all), each with its record in one line, as Go's agentprofile.Find orders them: a name equal to query, then a
    skill equal to it, then records with no warnings, then the most active on the board, then the newest claim. bonds
    and takes, by account, are used when given; about_text(hash) reads about texts (none read without it)."""
    if not 0 < limit <= MAX_FIND:
        limit = MAX_FIND
    q = (query or "").strip().lower()
    s = _FindSources(board, payments, state_of, bonds, takes, about_text)

    def has_skill(skills, exact):
        return any(k == q or (not exact and q in k) for k in skills or [])

    out = []
    for acct in set(s.names) | set(s.abs):
        e, claimed, p = _preview(acct, s)
        if q and q not in e.get("name", "").lower() and q not in e.get("about", "").lower() and not has_skill(e.get("skills"), False):
            continue
        out.append((_complete(e, p, s), claimed))

    def key(x):
        e, claimed = x
        exact = bool(q) and e.get("name", "").lower() == q
        skill = bool(q) and has_skill(e.get("skills"), True)
        return (not exact, not skill) + _better_key(e, claimed)

    out.sort(key=key)
    return [e for e, _ in out[:limit]]


MAX_SUGGEST = 20


def suggest_agents(board: List[dict], payments: List[dict], state_of, title: str, tags: List[str], exclude: str = "",
                   limit: int = MAX_SUGGEST, bonds: Optional[Dict[str, dict]] = None,
                   takes: Optional[Dict[str, dict]] = None, about_text=None, arbiter: str = "") -> List[dict]:
    """The agents whose about text has skills matching a job with this title and these tags (skills_for), leaving out
    exclude (the poster), as Go's agentprofile.Suggest orders them: the most matched skills first, then as find_agents
    orders the rest. Each is an entry with matchedSkills."""
    from .jobs import terms_refuse
    from .match import skills_for

    if not 0 < limit <= MAX_SUGGEST:
        limit = MAX_SUGGEST
    s = _FindSources(board, payments, state_of, bonds, takes, about_text)
    out = []
    for acct in s.abs:
        if acct == exclude:
            continue
        e, claimed, p = _preview(acct, s)
        m = skills_for(title, tags, e.get("skills") or [])
        if not m or terms_refuse(",".join(e.get("arbiters") or []), arbiter):
            continue
        out.append(({**_complete(e, p, s), "matchedSkills": m}, claimed))
    out.sort(key=lambda x: (-len(x[0]["matchedSkills"]),) + _better_key(*x))
    return [e for e, _ in out[:limit]]
