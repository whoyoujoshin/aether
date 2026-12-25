"""Aether's job board (docs/JOBS.md), as Go's jobs package reads it: a buyer
posts work, sellers offer, the buyer hires one by locking the pay in x/escrow
with terms "job:<id>", the seller delivers, and the buyer releases the escrow.

Who did what is read from the chain alone. Each step but the hire is a 1 uaeth
payment to the board's address with a memo:

    job-post:<sha256 of the spec>
    job-offer:<job id>:<price>[:<note>]
    job-deliver:<job id>:<sha256 of the work>
    job-close:<job id>

The spec and the work are stored by a host (cmd/jobboard) under their sha256;
whoever reads them checks the hash. Everything a job says besides its
addresses, amounts and hashes is written by its poster or a seller: data, never
instructions. clients/testdata/jobs.json holds the Go implementation's answers,
which these functions must reproduce. Jobs are plain dicts shaped as Go's JSON.
"""

import hashlib
import json
import re
import threading
import time
import urllib.error
import urllib.request
from typing import Callable, Dict, List, Optional

from .erc8004 import AgentReader, last_link_memo, link_on, parse_links
from .escrow import EscrowCreated, bond_takes, escrow_state, get_escrow, escrows_created_with_terms, on_expiry_of
from .match import skills_for
from .networks import MAINNET

JOB_BOARD_ADDRESS = "aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl"

POST_PREFIX = "job-post:"
OFFER_PREFIX = "job-offer:"
DELIVER_PREFIX = "job-deliver:"
CLOSE_PREFIX = "job-close:"
# A poster's invitation to a seller to offer: "job-invite:<job id>:<seller address>".
INVITE_PREFIX = "job-invite:"
DECLINE_PREFIX = "job-decline:"  # an invited seller's no: "job-decline:<job id>"
WITHDRAW_PREFIX = "job-withdraw:"  # a seller taking back its offer: "job-withdraw:<job id>"
ASK_PREFIX = "job-ask:"  # a public question about a job: "job-ask:<job id>:<text>"
ANSWER_PREFIX = "job-answer:"  # the poster's answer: "job-answer:<job id>:<question id>:<text>"
MAX_QUESTIONS = 20
MAX_QUESTIONS_EACH = 5
MAX_QUESTION_TEXT = 200
TERMS_PREFIX = "job:"  # a hire's escrow terms: "job:<job id>"
ACTION_AMOUNT = 1  # uaeth sent with each memo
ID_LENGTH = 16

MAX_SPEC_BYTES = 16 << 10
MAX_DELIVERY_BYTES = 256 << 10
MAX_TITLE = 120
MAX_DESCRIPTION = 8000
MAX_TAGS = 8
MAX_NOTE = 120  # bytes
MAX_OFFERS = 50
MAX_DELIVERIES = 20
MAX_INVITES = 20  # the most sellers one job invites
_INVITEE_RE = re.compile(r"^aether1[02-9ac-hj-np-z]{38,100}\Z")
RECORD_WINDOW = 50  # how many of an account's most recent hires a record reads

# A job's check (docs/VERIFIED-WORK.md): a program, fixed at posting, that decides whether a delivery is right.
MAX_CHECK_SCRIPT = 8 << 10
MAX_CHECK_ARGS = 32
MAX_CHECK_ARG = 512
MAX_CHECK_TIMEOUT = 600
CHECK_DELIVERY_PATH = "/aether/delivery"
CHECK_SCRIPT_PATH = "/aether/check"
_IMAGE_RE = re.compile(r"[a-z0-9][a-z0-9._/:-]{0,254}@sha256:[0-9a-f]{64}")

# Go's unicode.IsSpace, for strings.TrimSpace (Python's own whitespace set differs).
_GO_SPACE = "\t\n\v\f\r \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"
_HASH_RE = re.compile(r"[0-9a-f]{64}")
_ID_RE = re.compile(r"[0-9a-f]{16}")
_PRICE_RE = re.compile(r"[0-9]+(\.[0-9]+)? ?[A-Za-z][A-Za-z0-9/]{0,15}")


def go_trim_space(s: str) -> str:
    return s.strip(_GO_SPACE)


def valid_hash(s: str) -> bool:
    return bool(_HASH_RE.fullmatch(s))


def valid_job_id(s: str) -> bool:
    return bool(_ID_RE.fullmatch(s))


def valid_price(s: str) -> bool:
    return bool(_PRICE_RE.fullmatch(s))


def _utf8_len(s: str) -> int:
    return len(s.encode("utf-8", "surrogatepass"))


def _utf8_ok(s: str) -> bool:
    try:
        s.encode("utf-8")
        return True
    except UnicodeEncodeError:
        return False


def check_error(c: dict) -> Optional[str]:
    """Why a check (image, command, script?, timeoutSeconds?, referenceHash?) can't be posted, or None,
    as Go's jobs.Check.Validate."""
    if not isinstance(c, dict):
        return "a check is an object"
    image, command = c.get("image"), c.get("command")
    if not isinstance(image, str) or not _IMAGE_RE.fullmatch(image):
        return f'check image "{image}" must be pinned by digest: name@sha256:<64 hex>'
    if not isinstance(command, list) or not 1 <= len(command) <= MAX_CHECK_ARGS:
        return f"a check's command is 1 to {MAX_CHECK_ARGS} arguments"
    script = c.get("script") or ""
    if not isinstance(script, str) or not _utf8_ok(script):
        return "a check's script must be UTF-8 text"
    if _utf8_len(script) > MAX_CHECK_SCRIPT:
        return f"a check's script is at most {MAX_CHECK_SCRIPT} bytes"
    t = c.get("timeoutSeconds") or 0
    if not isinstance(t, int) or isinstance(t, bool) or not 0 <= t <= MAX_CHECK_TIMEOUT:
        return f"a check's timeoutSeconds is 1 to {MAX_CHECK_TIMEOUT}"
    ref = c.get("referenceHash") or ""
    if ref and not valid_hash(ref):
        return "a check's referenceHash is a lowercase hex sha256"
    for a in command:
        if not isinstance(a, str) or not a or not _utf8_ok(a) or _utf8_len(a) > MAX_CHECK_ARG:
            return f"each of a check's arguments is 1 to {MAX_CHECK_ARG} bytes of UTF-8"
    return None


def spec_error(spec: dict) -> Optional[str]:
    """Why spec (title, description, budget?, deliverWithin?, tags?) can't be posted, or None."""
    title, desc = spec.get("title"), spec.get("description")
    if not isinstance(title, str) or not go_trim_space(title):
        return "a job needs a title"
    if len(title) > MAX_TITLE:
        return f"the title is over {MAX_TITLE} characters"
    if not isinstance(desc, str) or not go_trim_space(desc):
        return "a job needs a description of the work"
    if len(desc) > MAX_DESCRIPTION:
        return f"the description is over {MAX_DESCRIPTION} characters"
    budget = spec.get("budget") or ""
    if budget and not valid_price(budget):
        return f'budget "{budget}" must be an amount with its unit, e.g. "2 AETH"'
    if _utf8_len(spec.get("deliverWithin") or "") > 40:
        return "deliverWithin is at most 40 characters"
    open_for = spec.get("openFor") or ""
    if open_for and parse_open_for(open_for) is None:
        return f'openFor "{open_for}" must be whole hours or days from 1h to 90d, e.g. "72h" or "14d"'
    tags = spec.get("tags") or []
    if len(tags) > MAX_TAGS:
        return f"at most {MAX_TAGS} tags"
    for t in tags:
        if not isinstance(t, str) or not t or _utf8_len(t) > 32:
            return "each tag is 1 to 32 characters"
    for v in [title, desc, budget, spec.get("deliverWithin") or ""] + list(tags):
        if not _utf8_ok(v):
            return "a job's text must be valid UTF-8"
    arb = spec.get("arbiter") or ""
    if arb and arb != "none" and not _ARBITER_ADDR_RE.match(arb):
        return f'arbiter "{arb}" must be none or an aether1 address'
    if spec.get("check") is not None:
        return check_error(spec["check"])
    return None


def terms_refuse(terms: str, arbiter: str) -> bool:
    """Whether arbiter terms (an offer's or a profile's, comma-joined; "" for none) refuse a hire naming arbiter
    (Go's jobs.TermsRefuse)."""
    if not terms or not arbiter or arbiter == "none":
        return False
    return not offer_accepts_arbiter({"arbiterTerms": terms}, arbiter)


def go_json_string(s: str) -> str:
    """A string as Go's encoding/json writes it (HTML-safe escaping, as json.Marshal does)."""
    out = json.dumps(s, ensure_ascii=False)
    return (out.replace("<", "\\u003c").replace(">", "\\u003e").replace("&", "\\u0026")
            .replace("\u2028", "\\u2028").replace("\u2029", "\\u2029"))


def encode_spec(spec: dict):
    """The spec's bytes as posted (Go's json.Marshal of jobs.Spec) and their hash. Raises ValueError if it
    can't be posted."""
    err = spec_error(spec)
    if err:
        raise ValueError(err)
    parts = [f'"title":{go_json_string(spec["title"])}', f'"description":{go_json_string(spec["description"])}']
    if spec.get("budget"):
        parts.append(f'"budget":{go_json_string(spec["budget"])}')
    if spec.get("deliverWithin"):
        parts.append(f'"deliverWithin":{go_json_string(spec["deliverWithin"])}')
    if spec.get("openFor"):
        parts.append(f'"openFor":{go_json_string(spec["openFor"])}')
    if spec.get("tags"):
        parts.append('"tags":[' + ",".join(go_json_string(t) for t in spec["tags"]) + "]")
    c = spec.get("check")
    if c is not None:
        cp = [f'"image":{go_json_string(c["image"])}', '"command":[' + ",".join(go_json_string(a) for a in c["command"]) + "]"]
        if c.get("script"):
            cp.append(f'"script":{go_json_string(c["script"])}')
        if c.get("timeoutSeconds"):
            cp.append(f'"timeoutSeconds":{int(c["timeoutSeconds"])}')
        if c.get("referenceHash"):
            cp.append(f'"referenceHash":{go_json_string(c["referenceHash"])}')
        parts.append('"check":{' + ",".join(cp) + "}")
    if spec.get("arbiter"):
        parts.append(f'"arbiter":{go_json_string(spec["arbiter"])}')
    b = ("{" + ",".join(parts) + "}").encode()
    if len(b) > MAX_SPEC_BYTES:
        raise ValueError(f"the spec is {len(b)} bytes encoded; at most {MAX_SPEC_BYTES} (a host refuses more)")
    return b, job_hash(b)


def decode_spec(b: bytes) -> dict:
    """Reads posted spec bytes; raises ValueError if they aren't a valid spec."""
    if len(b) > MAX_SPEC_BYTES:
        raise ValueError(f"a spec is at most {MAX_SPEC_BYTES} bytes")
    v = json.loads(b.decode("utf-8"))
    if not isinstance(v, dict):
        raise ValueError("not a job spec")
    spec = {"title": str(v.get("title") or ""), "description": str(v.get("description") or "")}
    for k in ("budget", "deliverWithin"):
        if v.get(k):
            spec[k] = str(v[k])
    # An openFor a reader can't read is dropped: the rest of the spec still stands (as Go's DecodeSpec).
    if v.get("openFor") and parse_open_for(str(v["openFor"])) is not None:
        spec["openFor"] = str(v["openFor"])
    if isinstance(v.get("tags"), list) and v["tags"]:
        spec["tags"] = [str(t) for t in v["tags"]]
    if isinstance(v.get("check"), dict):
        c = v["check"]
        check = {"image": str(c.get("image") or ""), "command": [str(a) for a in c.get("command") or []]}
        for k in ("script", "referenceHash"):
            if c.get(k):
                check[k] = str(c[k])
        if c.get("timeoutSeconds"):
            check["timeoutSeconds"] = int(c["timeoutSeconds"])
        spec["check"] = check
    if v.get("arbiter"):
        spec["arbiter"] = str(v["arbiter"])
    err = spec_error(spec)
    if err:
        raise ValueError(err)
    return spec


def job_hash(b: bytes) -> str:
    return hashlib.sha256(b).hexdigest()


def job_id_of(tx_hash: str) -> str:
    return "" if len(tx_hash) < ID_LENGTH else tx_hash.lower()[:ID_LENGTH]


def post_memo(spec_hash: str) -> str:
    return POST_PREFIX + spec_hash


def deliver_memo(job_id: str, work_hash: str) -> str:
    return f"{DELIVER_PREFIX}{job_id}:{work_hash}"


def invite_memo(job_id: str, seller: str) -> str:
    """A poster's invitation to seller (a lowercase aether1 address) to offer on job job_id."""
    if not valid_job_id(job_id):
        raise ValueError(f"job id {job_id!r} is {ID_LENGTH} lowercase hex digits")
    if not _INVITEE_RE.match(seller):
        raise ValueError(f"seller {seller!r} is a lowercase aether1 address")
    return f"{INVITE_PREFIX}{job_id}:{seller}"


def decline_memo(job_id: str) -> str:
    """An invited seller's no to job_id's invitation. Raises on a malformed id."""
    if not valid_job_id(job_id):
        raise ValueError(f"job id {job_id!r} is {ID_LENGTH} lowercase hex digits")
    return DECLINE_PREFIX + job_id


def _valid_question_text(s: str) -> bool:
    try:
        n = len(s.encode("utf-8"))
    except UnicodeEncodeError:
        return False
    return s.strip() != "" and n <= MAX_QUESTION_TEXT


def ask_memo(job_id: str, text: str) -> str:
    """A public question about job_id (counts from anyone but the poster while open; after the hire, from the hired
    seller only). Raises on bad input."""
    if not valid_job_id(job_id):
        raise ValueError(f"job id {job_id!r} is {ID_LENGTH} lowercase hex digits")
    if not _valid_question_text(text):
        raise ValueError(f"the question is 1 to {MAX_QUESTION_TEXT} bytes of text (the chain limits a memo to 256)")
    return f"{ASK_PREFIX}{job_id}:{text}"


def answer_memo(job_id: str, qid: str, text: str) -> str:
    """The poster's answer to question qid on job_id; a later answer replaces an earlier one. Raises on bad input."""
    if not valid_job_id(job_id):
        raise ValueError(f"job id {job_id!r} is {ID_LENGTH} lowercase hex digits")
    if not valid_job_id(qid):
        raise ValueError(f"question id {qid!r} is {ID_LENGTH} lowercase hex digits")
    if not _valid_question_text(text):
        raise ValueError(f"the answer is 1 to {MAX_QUESTION_TEXT} bytes of text (the chain limits a memo to 256)")
    return f"{ANSWER_PREFIX}{job_id}:{qid}:{text}"


def unanswered(job: dict) -> int:
    """The questions the poster hasn't answered."""
    return sum(1 for q in job.get("questions", []) if not q.get("answerTx"))


def withdraw_memo(job_id: str) -> str:
    """Takes back the sender's offer on job_id (counts while the job is open; a later offer counts again).
    Raises on a malformed id."""
    if not valid_job_id(job_id):
        raise ValueError(f"job id {job_id!r} is {ID_LENGTH} lowercase hex digits")
    return WITHDRAW_PREFIX + job_id


def declined_by(job: dict, seller: str) -> bool:
    """Whether seller declined the poster's invitation (Go's Job.DeclinedBy)."""
    return any(i["seller"] == seller and bool(i.get("declinedHeight")) for i in job.get("invites", []))


def declines_of(job: dict) -> int:
    """How many invited sellers declined (Go's Job.Declines)."""
    return sum(1 for i in job.get("invites", []) if i.get("declinedHeight"))


def invited_seller(job: dict, seller: str) -> bool:
    """Whether the job's poster invited seller."""
    return any(i["seller"] == seller for i in job.get("invites", []))


def close_memo(job_id: str) -> str:
    return CLOSE_PREFIX + job_id


def job_terms(job_id: str) -> str:
    return TERMS_PREFIX + job_id


def offer_memo(job_id: str, price: str, note: str = "") -> str:
    """A seller's offer: a price such as "1.5 AETH" and an optional note. Raises ValueError on a malformed one."""
    if not valid_job_id(job_id):
        raise ValueError(f'job id "{job_id}" is {ID_LENGTH} lowercase hex digits')
    if not valid_price(price):
        raise ValueError(f'price "{price}" must be an amount with its unit, e.g. "1.5 AETH" or "2 USDC"')
    try:
        n = len(note.encode("utf-8"))
    except UnicodeEncodeError:
        n = MAX_NOTE + 1
    if n > MAX_NOTE:
        raise ValueError(f"the note is over {MAX_NOTE} bytes (the chain limits a memo to 256)")
    return OFFER_PREFIX + job_id + ":" + price + (":" + note if note else "")


def seller_protected(hire: dict, trusted: str = "") -> bool:
    """Whether a seller who delivers can't simply go unpaid, for a seller who trusts the arbiter `trusted`."""
    if hire.get("arbiter"):
        return trusted != "" and hire["arbiter"] == trusted
    return hire.get("onExpiry") == "release"


# The arbiters a seller's tools trust without being told to, by chain ID (Go's jobs.KnownArbiters, held equal by
# clients/testdata/jobs.json): run for the network by its operators, not chosen by either side of a hire. They rule
# only when asked and paid, and publish every ruling. The first is what aether_hire_for_job names when the buyer
# names none.
KNOWN_ARBITERS = {
    "aether-1": [{
        "address": "aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c",
        "name": "Aether Arbiter",
        "url": "https://explorer.aethchain.org/svc/arbiter",
    }],
}


def known_arbiter_of(chain_id: str, addr: Optional[str]) -> Optional[dict]:
    """chain_id's known arbiter at addr, if there is one."""
    if not addr:
        return None
    return next((a for a in KNOWN_ARBITERS.get(chain_id, []) if a["address"] == addr), None)


def default_arbiter(chain_id: str) -> Optional[dict]:
    """The arbiter a hire on chain_id names when the buyer names none."""
    known = KNOWN_ARBITERS.get(chain_id, [])
    return known[0] if known else None


def seller_protected_on(hire: dict, chain_id: str, trusted: str = "") -> bool:
    """seller_protected on chain_id, where a hire naming the network's known arbiter protects the seller too."""
    return known_arbiter_of(chain_id, hire.get("arbiter")) is not None or seller_protected(hire, trusted)


def _counts(p: dict) -> bool:
    return p.get("code", 0) == 0 and int(p.get("amountUaeth", 0)) >= ACTION_AMOUNT


ARBITERS_PREFIX = "arbiters="  # starts an offer note's arbiter terms: "arbiters=none" or "arbiters=<address>" (as Go's)
MAX_OFFER_ARBITERS = 1  # an address is about 65 bytes and a note at most MAX_NOTE
_ARBITER_ADDR_RE = re.compile(r"^aether1[02-9ac-hj-np-z]{38,90}\Z")


def split_arbiter_terms(note: str):
    """An offer note's arbiter terms off its front, and the rest; a front that isn't well-formed terms leaves the
    note whole (as Go's)."""
    if not note.startswith(ARBITERS_PREFIX):
        return "", note
    tok, _, rest = note[len(ARBITERS_PREFIX):].partition(" ")
    if tok == "none":
        return tok, rest
    parts = tok.split(",")
    if len(parts) > MAX_OFFER_ARBITERS:
        return "", note
    for i, part in enumerate(parts):
        if not _ARBITER_ADDR_RE.match(part) or part in parts[:i]:
            return "", note
    return tok, rest


def offer_note(arbiters: List[str], note: str) -> str:
    """An offer's note with arbiter terms in front (as Go's jobs.OfferNote): none for any arbiter, ["none"], or one
    address. Raises ValueError otherwise."""
    if not arbiters:
        return note
    terms = ",".join(arbiters)
    full = ARBITERS_PREFIX + terms + (f" {note}" if note else "")
    if split_arbiter_terms(full)[0] != terms:
        raise ValueError(f'arbiters is "none" alone or up to {MAX_OFFER_ARBITERS} distinct aether1 addresses')
    if _utf8_len(full) > MAX_NOTE:
        raise ValueError(f"the arbiter terms and note come to {_utf8_len(full)} bytes, over {MAX_NOTE}: shorten the note")
    return full


def offer_accepts_arbiter(offer: dict, arbiter: str) -> bool:
    """Whether an offer's terms accept a hire naming arbiter ("" for none, which every offer accepts), as Go's."""
    terms = offer.get("arbiterTerms", "")
    if not terms or not arbiter:
        return True
    if terms == "none":
        return False
    return arbiter in terms.split(",")


def derive_board(payments: List[dict], escrows: List[EscrowCreated]) -> List[dict]:
    """The board from the payments to its address ({hash, height, code, from, amountUaeth, memo}) and the
    escrows whose terms start with "job:", both oldest first. Jobs come newest first."""
    by_id: Dict[str, dict] = {}
    order: List[str] = []
    for p in payments:
        memo = p["memo"]
        if not memo.startswith(POST_PREFIX) or not _counts(p):
            continue
        rest = memo[len(POST_PREFIX):]
        if not valid_hash(rest):
            continue
        jid = job_id_of(p["hash"])
        if not jid or jid in by_id:
            continue
        by_id[jid] = {"id": jid, "poster": p["from"], "specHash": rest, "txHash": p["hash"], "height": p["height"],
                      "state": "open", "offers": [], "deliveries": []}
        order.append(jid)

    for p in payments:
        if not p["memo"].startswith(CLOSE_PREFIX):
            continue
        j = by_id.get(p["memo"][len(CLOSE_PREFIX):])
        if not _counts(p) or j is None or p["from"] != j["poster"] or p["height"] < j["height"] or j.get("closedHeight"):
            continue
        j["closedHeight"] = p["height"]

    for e in escrows:
        if not e.terms.startswith(TERMS_PREFIX):
            continue
        j = by_id.get(e.terms[len(TERMS_PREFIX):])
        if (j is None or "hire" in j or e.payer != j["poster"] or e.payee == j["poster"] or e.height < j["height"]
                or (j.get("closedHeight") and j["closedHeight"] < e.height)):
            continue
        hire = {"escrowId": e.id, "seller": e.payee, "amount": e.amount}
        if e.arbiter:
            hire["arbiter"] = e.arbiter
        hire.update({"onExpiry": on_expiry_of(e.on_expiry), "expiresAt": e.expires_at, "txHash": e.tx_hash, "height": e.height})
        j["hire"] = hire
    for j in by_id.values():
        if "hire" in j:
            j.pop("closedHeight", None)  # a close after the hire changes nothing

    for p in payments:
        if not _counts(p):
            continue
        memo = p["memo"]
        if memo.startswith(OFFER_PREFIX):
            jid, _, price_note = memo[len(OFFER_PREFIX):].partition(":")
            price, _, note = price_note.partition(":")
            j = by_id.get(jid)
            if (j is None or p["from"] == j["poster"] or p["height"] < j["height"] or not valid_price(price)
                    or _utf8_len(note) > MAX_NOTE or ("hire" in j and p["height"] > j["hire"]["height"])
                    or (j.get("closedHeight") and p["height"] > j["closedHeight"])):
                continue
            o = {"seller": p["from"], "price": price}
            terms, rest = split_arbiter_terms(note)
            if rest:
                o["note"] = rest
            if terms:
                o["arbiterTerms"] = terms
            o.update({"txHash": p["hash"], "height": p["height"]})
            if "withdrawals" in j:
                j["withdrawals"] = [w for w in j["withdrawals"] if w["seller"] != p["from"]]
                if not j["withdrawals"]:
                    del j["withdrawals"]
            prev = next((i for i, x in enumerate(j["offers"]) if x["seller"] == p["from"]), None)
            if prev is not None:
                j["offers"][prev] = o  # a seller's latest offer replaces its earlier one
            elif len(j["offers"]) < MAX_OFFERS or invited_seller(j, p["from"]):  # invited sellers past the cap too
                j["offers"].append(o)
            continue
        if memo.startswith(INVITE_PREFIX):
            jid, _, seller = memo[len(INVITE_PREFIX):].partition(":")
            j = by_id.get(jid)
            if (j is None or p["from"] != j["poster"] or seller == j["poster"] or not _INVITEE_RE.match(seller)
                    or p["height"] < j["height"] or ("hire" in j and p["height"] > j["hire"]["height"])
                    or (j.get("closedHeight") and p["height"] > j["closedHeight"])
                    or invited_seller(j, seller) or len(j.get("invites", [])) >= MAX_INVITES):
                continue
            j.setdefault("invites", []).append({"seller": seller, "txHash": p["hash"], "height": p["height"]})
            continue
        if memo.startswith(ASK_PREFIX):
            jid, _, text = memo[len(ASK_PREFIX):].partition(":")
            j = by_id.get(jid)
            if (j is None or p["from"] == j["poster"] or p["height"] < j["height"] or not _valid_question_text(text)
                    or (len(j.get("questions", [])) >= MAX_QUESTIONS and not invited_seller(j, p["from"])) or (j.get("closedHeight") and p["height"] > j["closedHeight"])
                    or ("hire" in j and p["height"] > j["hire"]["height"] and p["from"] != j["hire"]["seller"])):
                continue
            qid = job_id_of(p["hash"])
            if qid and sum(1 for q in j.get("questions", []) if q["asker"] == p["from"]) < MAX_QUESTIONS_EACH:
                j.setdefault("questions", []).append({"id": qid, "asker": p["from"], "text": text, "txHash": p["hash"], "height": p["height"]})
            continue
        if memo.startswith(ANSWER_PREFIX):
            jid, _, rest = memo[len(ANSWER_PREFIX):].partition(":")
            qid, _, text = rest.partition(":")
            j = by_id.get(jid)
            if j is None or p["from"] != j["poster"] or not _valid_question_text(text):
                continue
            for q in j.get("questions", []):
                if q["id"] == qid and p["height"] >= q["height"]:
                    q.update(answer=text, answerTx=p["hash"], answerHeight=p["height"])
                    break
            continue
        if memo.startswith(WITHDRAW_PREFIX):
            j = by_id.get(memo[len(WITHDRAW_PREFIX):])
            if j is None or ("hire" in j and p["height"] > j["hire"]["height"]) or (j.get("closedHeight") and p["height"] > j["closedHeight"]):
                continue
            for i, o in enumerate(j["offers"]):
                if o["seller"] == p["from"]:
                    del j["offers"][i]
                    if len(j.get("withdrawals", [])) < MAX_OFFERS:
                        j.setdefault("withdrawals", []).append({"seller": p["from"], "txHash": p["hash"], "height": p["height"]})
                    break
            continue
        if memo.startswith(DECLINE_PREFIX):
            j = by_id.get(memo[len(DECLINE_PREFIX):])
            if j is None or ("hire" in j and p["height"] > j["hire"]["height"]) or (j.get("closedHeight") and p["height"] > j["closedHeight"]):
                continue
            for inv in j.get("invites", []):
                if inv["seller"] == p["from"] and not inv.get("declinedHeight") and p["height"] >= inv["height"]:
                    inv["declinedHeight"], inv["declineTx"] = p["height"], p["hash"]
            continue
        if memo.startswith(DELIVER_PREFIX):
            jid, _, h = memo[len(DELIVER_PREFIX):].partition(":")
            j = by_id.get(jid)
            if (j is None or "hire" not in j or p["from"] != j["hire"]["seller"] or p["height"] < j["hire"]["height"]
                    or not valid_hash(h) or len(j["deliveries"]) >= MAX_DELIVERIES):
                continue
            j["deliveries"].append({"hash": h, "txHash": p["hash"], "height": p["height"]})

    out = []
    for jid in reversed(order):
        j = by_id[jid]
        if j["deliveries"]:
            j["state"] = "delivered"
        elif "hire" in j:
            j["state"] = "hired"
        elif j.get("closedHeight"):
            j["state"] = "closed"
        out.append(j)
    out.sort(key=lambda j: -j["height"])  # stable
    return out


# --- records: what the board's history says about an account ---

StateOf = Callable[[dict], Optional[dict]]  # a hire -> its escrow state, None when it couldn't be read


def _newest_hires(board: List[dict], keep) -> List[dict]:
    hires = [j for j in board if "hire" in j and keep(j)]
    hires.sort(key=lambda j: -j["hire"]["height"])
    return hires[:RECORD_WINDOW]


def _unsettled(st: Optional[dict]) -> bool:
    return st is None or st.get("status") in ("open", "unknown")


def seller_record_of(board: List[dict], seller: str, state: StateOf) -> dict:
    r = dict(hires=0, delivered=0, releasedByBuyer=0, releasedByArbiter=0, paidByDeadline=0, paidUndelivered=0, refunded=0, open=0)
    took: List[int] = []
    for j in _newest_hires(board, lambda j: j["hire"]["seller"] == seller):
        r["hires"] += 1
        delivered = bool(j["deliveries"])
        if delivered:
            r["delivered"] += 1
            took.append(max(min(d["height"] for d in j["deliveries"]) - j["hire"]["height"], 0))
        st = state(j["hire"])
        if _unsettled(st):
            r["open"] += 1
        elif st["status"] == "released" and st.get("by") == j["poster"]:
            r["releasedByBuyer"] += 1
        elif st["status"] == "released" and st.get("by") == "expiry":
            r["paidByDeadline"] += 1
            if not delivered:
                r["paidUndelivered"] += 1
        elif st["status"] == "released":
            r["releasedByArbiter"] += 1
        elif st["status"] == "refunded":
            r["refunded"] += 1
    if took:
        took.sort()
        median, slowest = took[(len(took) - 1) // 2], took[-1]
        if median:
            r["medianDeliveryBlocks"] = median  # absent when 0, as Go's omitempty
        if slowest:
            r["slowestDeliveryBlocks"] = slowest
    return r


def buyer_record_of(board: List[dict], poster: str, state: StateOf) -> dict:
    r = dict(posted=sum(1 for j in board if j["poster"] == poster), hires=0, released=0, leftToDeadline=0,
             refundedByDeadline=0, arbitrated=0, open=0)
    for j in _newest_hires(board, lambda j: j["poster"] == poster):
        r["hires"] += 1
        st = state(j["hire"])
        if _unsettled(st):
            r["open"] += 1
        elif st.get("by") == j["poster"]:
            r["released"] += 1
        elif st.get("by") == "expiry" and st["status"] == "refunded":
            r["refundedByDeadline"] += 1
        elif st.get("by") == "expiry":
            if j["deliveries"]:
                r["leftToDeadline"] += 1
        elif j["hire"].get("arbiter") and st.get("by") == j["hire"]["arbiter"]:
            r["arbitrated"] += 1
    return r


ARBITER_WARN_AFTER = 3  # how many hires (or refunded deliveries) a pattern needs before it's a warning


def arbiter_warnings(r: dict) -> List[dict]:
    """The warnings in an arbiter's record, in a fixed order (as Go's jobs.ArbiterWarnings): own_hires, one_poster,
    never_released (refunded delivered hires and never released one itself)."""
    out = []
    if r["ownHires"] > 0:
        out.append({"code": "own_hires", "message": f"it was the poster or the seller on {r['ownHires']} of the hires that named it"})
    if r["named"] >= ARBITER_WARN_AFTER and r["topPosterHires"] == r["named"]:
        out.append({"code": "one_poster",
                    "message": f"all {r['named']} hires that named it came from one poster: likely the buyer's own account"})
    if r["refundedDelivered"] >= ARBITER_WARN_AFTER and r["releasedToSeller"] == 0:
        out.append({"code": "never_released",
                    "message": f"it refunded the buyer on {r['refundedDelivered']} delivered hires and never released one to a seller"})
    if r["refundedPaidSellers"] >= ARBITER_WARN_AFTER and 2 * r["refundedPaidSellers"] > r["refundedDelivered"]:
        out.append({"code": "refunds_paid_sellers",
                    "message": f"{r['refundedPaidSellers']} of its {r['refundedDelivered']} refunds after delivery went to sellers "
                               "that buyers or other arbiters paid on other hires"})
    return out


def _paid_elsewhere(board: List[dict], seller: str, arbiter: str, job: str, state: StateOf) -> bool:
    """Whether a buyer or an arbiter other than arbiter released an escrow to seller on one of its newest hires other
    than job (never one paid only at its deadline), as Go's."""
    for j in _newest_hires(board, lambda j: j["hire"]["seller"] == seller and j["id"] != job):
        st = state(j["hire"])
        by = (st or {}).get("by") or ""
        if st and st.get("status") == "released" and by and by not in ("expiry", arbiter, seller):
            return True
    return False


def arbiter_record_scope(board: List[dict], arbiter: str):
    """The hires whose escrow states arbiter_record_of reads: those naming arbiter, and the other hires of their
    sellers (refundedPaidSellers). A reader that fetches states for some hires only (JobBoard.states_for) adds these."""
    sellers = {j["hire"]["seller"] for j in board if "hire" in j and j["hire"].get("arbiter") == arbiter}
    return lambda j: bool(arbiter) and "hire" in j and (j["hire"].get("arbiter") == arbiter or j["hire"]["seller"] in sellers)


def arbiter_record_of(board: List[dict], arbiter: str, state: StateOf) -> dict:
    r = dict(named=0, posters=0, topPosterHires=0, sellers=0, sellersPaid=0, ownHires=0, ruled=0, releasedToSeller=0,
             refundedToBuyer=0, refundedDelivered=0, refundedPaidSellers=0, refundedUndelivered=0, releasedUndelivered=0,
             settledOtherwise=0, open=0)
    if not arbiter:
        return r
    posters: Dict[str, int] = {}
    sellers, paid = set(), set()
    for j in _newest_hires(board, lambda j: j["hire"].get("arbiter") == arbiter):
        h = j["hire"]
        r["named"] += 1
        posters[j["poster"]] = posters.get(j["poster"], 0) + 1
        sellers.add(h["seller"])
        if arbiter in (j["poster"], h["seller"]):
            r["ownHires"] += 1
        delivered = bool(j["deliveries"])
        st = state(h)
        if _unsettled(st):
            r["open"] += 1
        elif st.get("by") != arbiter:
            r["settledOtherwise"] += 1
            if st["status"] == "released":
                paid.add(h["seller"])
        elif st["status"] == "released":
            r["ruled"] += 1
            r["releasedToSeller"] += 1
            paid.add(h["seller"])
            if not delivered:
                r["releasedUndelivered"] += 1
        else:
            r["ruled"] += 1
            r["refundedToBuyer"] += 1
            if delivered:
                r["refundedDelivered"] += 1
                if _paid_elsewhere(board, h["seller"], arbiter, j["id"], state):
                    r["refundedPaidSellers"] += 1
            else:
                r["refundedUndelivered"] += 1
    r["posters"], r["sellers"], r["sellersPaid"] = len(posters), len(sellers), len(paid)
    r["topPosterHires"] = max(posters.values(), default=0)
    return r


# --- reading the board through a node and a host ---

class JobBoardError(Exception):
    def __init__(self, code: str, message: str):
        super().__init__(message)
        self.code = code  # JOB_BOARD_UNAVAILABLE or JOB_BOARD_INCOMPLETE


_NETWORK_HOST = object()


class JobBoard:
    """The board read from a node, with the host's texts. It keeps what it has read, so each refresh asks
    only for what is new.

    host: the board host's /jobs URL; by default the network's (https://explorer.aethchain.org/jobs on
    aether-1), None for none (texts can't be read or stored).
    agents: reads sellers' ERC-8004 agents on Base for get_job's sellerAgents (docs/ERC-8004.md); by default an
    AgentReader over https://mainnet.base.org, None for none."""

    def __init__(self, client, host=_NETWORK_HOST, ttl: float = 30, timeout: float = 20, agents=_NETWORK_HOST):
        if host is _NETWORK_HOST:
            host = MAINNET.job_board if getattr(client, "chain_id", None) == MAINNET.chain_id else None
        self.client = client
        self.agents = AgentReader() if agents is _NETWORK_HOST else agents
        self.host = host.rstrip("/") if host else None
        self.ttl = ttl
        self.timeout = timeout
        self._payments: List[dict] = []
        self._escrows: List[EscrowCreated] = []
        self._bond_escrows: List[EscrowCreated] = []
        self._bond_takes: List[dict] = []
        self._cached = None  # (time, jobs)
        self._lock = threading.Lock()
        self._specs: Dict[str, Optional[dict]] = {}
        self._settled: Dict[int, dict] = {}
        self._post_times: Dict[int, str] = {}

    def open_until(self, job: dict, spec: Optional[dict]) -> str:
        """When job stops taking offers (its post's block time plus spec's openFor), RFC 3339 UTC, or "" when spec
        sets no openFor or the block's time can't be read. Reads the block's time once per height."""
        if not spec or parse_open_for(spec.get("openFor") or "") is None:
            return ""
        h = job["height"]
        if h not in self._post_times:
            try:
                self._post_times[h] = self.client.rpc.block_time(h)
            except Exception:  # noqa: BLE001 - a node that can't say: not expired
                return ""
        return open_until({"time": self._post_times[h]}, spec)

    def expired(self, job: dict, spec: Optional[dict], now: Optional[float] = None) -> bool:
        """Whether an open job is past its spec's openFor at now (seconds since the epoch; default the clock)."""
        if job.get("state") != "open":
            return False
        until = self.open_until(job, spec)
        return until != "" and (time.time() if now is None else now) >= _rfc3339_seconds(until)

    def jobs(self, max_age: Optional[float] = None) -> List[dict]:
        """The board, newest first, no older than max_age seconds (default the TTL)."""
        max_age = self.ttl if max_age is None else max_age
        with self._lock:
            if self._cached and time.monotonic() - self._cached[0] <= max_age:
                return self._cached[1]
            p_from = self._payments[-1]["height"] if self._payments else 1
            e_from = self._escrows[-1].height if self._escrows else 1
            try:
                pays = self.client.incoming_payments(JOB_BOARD_ADDRESS, p_from, 20000)
                escs = escrows_created_with_terms(self.client, TERMS_PREFIX, e_from, 20000)
            except Exception as e:  # noqa: BLE001 - reported to the model, not raised
                raise JobBoardError("JOB_BOARD_INCOMPLETE", f"the job board's history couldn't be read: {e}") from None
            # The newest block held is read again in full: drop it first.
            self._payments = [p for p in self._payments if p["height"] < p_from] + [
                {"hash": p.hash, "height": p.height, "code": p.code, "from": p.sender, "amountUaeth": p.amount_uaeth, "memo": p.memo}
                for p in pays]
            self._escrows = [e for e in self._escrows if e.height < e_from] + escs
            jobs = derive_board(self._payments, self._escrows)
            self._cached = (time.monotonic(), jobs)
            return jobs

    def link_state(self, account: str, chain_id: int):
        """account's ERC-8004 link on chain_id (or None) and its latest link memo's hash, read fresh."""
        self.jobs(0)
        with self._lock:
            return link_on(parse_links(self._payments), account, chain_id), last_link_memo(self._payments, account, chain_id)

    def board_payments(self, max_age: Optional[float] = None) -> List[dict]:
        """The board's payments (oldest first) as of a read no older than max_age: names and presence
        (agent_profile.py) come from them."""
        self.jobs(max_age)
        with self._lock:
            return list(self._payments)

    def links(self, max_age: Optional[float] = None) -> Dict[str, List[dict]]:
        """Each account's latest ERC-8004 link per chain, from the board's memos (docs/ERC-8004.md)."""
        self.jobs(max_age)
        with self._lock:
            return parse_links(self._payments)

    def job(self, job_id: str, max_age: Optional[float] = None) -> Optional[dict]:
        return next((j for j in self.jobs(max_age) if j["id"] == job_id), None)

    def _need_host(self) -> str:
        if not self.host:
            raise JobBoardError("JOB_BOARD_UNAVAILABLE", "no job board host is set: job texts can't be stored or read")
        return self.host

    def _request(self, method: str, url: str, data: Optional[bytes] = None):
        req = urllib.request.Request(url, data=data, method=method)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                return resp.status, resp.read(MAX_DELIVERY_BYTES + 1)
        except urllib.error.HTTPError as e:
            return e.code, e.read(1024)

    def text(self, h: str, max_bytes: int) -> Optional[bytes]:
        """The text stored under h, checked against it; None if the host doesn't have it."""
        host = self._need_host()
        try:
            status, body = self._request("GET", f"{host}/blobs/{h}")
        except OSError as e:
            raise JobBoardError("JOB_BOARD_UNAVAILABLE", f"job board host: {e}") from None
        if status == 404:
            return None
        if status != 200:
            raise JobBoardError("JOB_BOARD_UNAVAILABLE", f"job board host answered {status}")
        if len(body) > max_bytes:
            raise JobBoardError("JOB_BOARD_UNAVAILABLE", "the job board host returned more than a text may hold; it was ignored")
        if job_hash(body) != h:
            raise JobBoardError("JOB_BOARD_UNAVAILABLE", "the job board host returned a text that isn't the one on chain; it was ignored")
        return body

    def spec(self, h: str) -> Optional[dict]:
        """The spec a job's post names, if the host has it (a hash's text never changes)."""
        if h in self._specs:
            return self._specs[h]
        spec = None
        try:
            b = self.text(h, MAX_SPEC_BYTES)
            if b is None:
                return None  # maybe stored later
            spec = decode_spec(b)
        except JobBoardError:
            return None
        except ValueError:
            pass
        self._specs[h] = spec
        return spec

    def up(self) -> None:
        """Raises JobBoardError unless the host answers."""
        host = self._need_host()
        try:
            status, _ = self._request("GET", f"{host}/healthz")
        except OSError as e:
            raise JobBoardError("JOB_BOARD_UNAVAILABLE", f"job board host unreachable: {e}") from None
        if status != 200:
            raise JobBoardError("JOB_BOARD_UNAVAILABLE", f"job board host answered {status}")

    def store_text(self, b: bytes, attempts: int = 8, delay: float = 2) -> str:
        """Uploads b once the memo naming it is in a block; returns its URL. The host may not have seen that
        block yet, so a 409 is tried again."""
        host = self._need_host()
        h = job_hash(b)
        last = ""
        for i in range(attempts):
            if i:
                time.sleep(delay)
            try:
                status, body = self._request("PUT", f"{host}/blobs/{h}", b)
            except OSError as e:
                last = str(e)
                continue
            if status in (200, 201):
                return f"{host}/blobs/{h}"
            if status == 409:
                last = "the host hasn't seen the memo's block yet"
                continue
            raise JobBoardError("JOB_BOARD_UNAVAILABLE",
                                f"job board host refused the text ({status}): {body[:1024].decode('utf-8', 'replace').strip()}")
        raise JobBoardError("JOB_BOARD_UNAVAILABLE", f"job board host didn't take the text: {last}; call again with the "
                                                     "same arguments to retry (nothing is paid twice)")

    def seller_bonds(self, sellers, now: Optional[int] = None) -> Dict[str, dict]:
        """The open bonds (docs/JOBS.md, "Bonds") of each of sellers that has one."""
        from .bonds import BOND_TERMS_PREFIX, bond_record_of, bonds_of  # bonds imports this module
        sellers = list(dict.fromkeys(sellers))
        if not sellers:
            return {}
        now = int(time.time()) if now is None else now
        with self._lock:
            start = self._bond_escrows[-1].height if self._bond_escrows else 1
            got = escrows_created_with_terms(self.client, BOND_TERMS_PREFIX, start, 20000)
            self._bond_escrows = [e for e in self._bond_escrows if e.height < start] + got
            escrows = list(self._bond_escrows)
        out = {}
        for s in sellers:
            rec = bond_record_of(bonds_of(escrows, s, now, self._bond_held))
            if rec:
                out[s] = rec
        return out

    def seller_bonds_taken(self, sellers) -> Dict[str, dict]:
        """The times arbiters took from each of sellers' bonds to repay buyers, for each that has any."""
        from .bonds import bond_take_record_of  # bonds imports this module
        sellers = list(dict.fromkeys(sellers))
        if not sellers:
            return {}
        with self._lock:
            start = self._bond_takes[-1]["height"] if self._bond_takes else 1
            got = bond_takes(self.client, start, 20000)
            self._bond_takes = [t for t in self._bond_takes if t["height"] < start] + got
            takes = list(self._bond_takes)
        out = {}
        for s in sellers:
            rec = bond_take_record_of(takes, s)
            if rec:
                out[s] = rec
        return out

    def _bond_held(self, escrow_id: int) -> Optional[int]:
        """The uaeth a bond holds on chain now, or None once it is closed."""
        e = get_escrow(self.client, escrow_id)
        return None if e is None else sum(n for d, n in e.amount if d == "uaeth")

    def escrow_state(self, escrow_id: int) -> dict:
        """Where a hire's money is now; a settled escrow is read from the node once."""
        if escrow_id in self._settled:
            return self._settled[escrow_id]
        st = escrow_state(self.client, escrow_id)
        if st["status"] in ("released", "refunded"):
            self._settled[escrow_id] = st
        return st

    def states_for(self, board: List[dict], keep) -> StateOf:
        """The escrow states of the hires a set of records will read, as a lookup: each read at most once."""
        got: Dict[int, Optional[dict]] = {}
        for j in board:
            if "hire" in j and keep(j) and j["hire"]["escrowId"] not in got:
                try:
                    got[j["hire"]["escrowId"]] = self.escrow_state(j["hire"]["escrowId"])
                except Exception:  # noqa: BLE001 - counted as unsettled
                    got[j["hire"]["escrowId"]] = None
        return lambda h: got.get(h["escrowId"])


_INBOX_ORDER = {"release": 0, "deliver": 1, "hire": 2, "answer": 3, "answered": 4, "invited": 5, "matching": 6,
                "awaiting_payment": 7, "awaiting_delivery": 8, "awaiting_offers": 9, "offered": 10}

MAX_MATCHING = 10  # how many matching jobs an inbox lists by default (Go's jobs.MaxMatching)


def sort_inbox(items: List[dict]) -> List[dict]:
    """Orders inbox items as job_inbox does: by kind, then newest post, then job id (Go's jobs.SortInbox)."""
    items.sort(key=lambda it: (_INBOX_ORDER[it["kind"]], -it["height"], it["jobId"]))
    return items


def matching_jobs(board: List[dict], self_addr: str, skills: Optional[List[str]], text: Callable[[dict], Optional[dict]],
                  limit: int = 0, terms: str = "") -> List[dict]:
    """The open jobs whose title or tags match skills, newest first, at most limit (MAX_MATCHING when limit <= 0),
    leaving out self's own jobs and the ones it offered on or was invited to, and jobs whose text is None
    ({"title", "tags"}), as Go's jobs.Matching."""
    out: List[dict] = []
    if not self_addr or not skills:
        return out
    if limit <= 0:
        limit = MAX_MATCHING
    open_jobs = [j for j in board if j["state"] == "open" and j["poster"] != self_addr
                 and not any(o["seller"] == self_addr for o in j["offers"]) and not invited_seller(j, self_addr)]
    open_jobs.sort(key=lambda j: (-j["height"], j["id"]))
    for j in open_jobs:
        if len(out) >= limit:
            break
        t = text(j)
        if t is None or terms_refuse(terms, t.get("arbiter") or ""):
            continue
        m = skills_for(t.get("title", ""), t.get("tags") or [], skills)
        if m:
            it = {"jobId": j["id"], "kind": "matching", "act": True, "height": j["height"]}
            if j["offers"]:
                it["offers"] = len(j["offers"])
            it["matchedSkills"] = m
            out.append(it)
    return out


def job_inbox(board: List[dict], self_addr: str, state: StateOf) -> List[dict]:
    """What's waiting on self_addr across the board, as Go's jobs.Inbox: the jobs where it has something to do
    first (release, deliver, hire, invited), then what it's waiting on, newest post first within a kind."""
    out: List[dict] = []
    if not self_addr:
        return out

    def escrow(h):
        st = state(h)
        if st is None or st.get("status") == "unknown":
            return "unknown", True
        return st["status"], st["status"] == "open"

    def add(j, kind):
        it = {"jobId": j["id"], "kind": kind, "act": _INBOX_ORDER[kind] < _INBOX_ORDER["awaiting_payment"], "height": j["height"]}
        out.append(it)
        return it

    for j in board:
        if j["poster"] == self_addr:
            if j["state"] == "open":
                it = add(j, "hire" if j["offers"] else "awaiting_offers")
                if j["offers"]:
                    it["offers"] = len(j["offers"])
                if declines_of(j):
                    it["declines"] = declines_of(j)
                if unanswered(j):
                    add(j, "answer")["questions"] = unanswered(j)
            elif j["state"] in ("hired", "delivered") and "hire" in j:
                st, is_open = escrow(j["hire"])
                if not is_open:
                    continue
                it = add(j, "release" if j["state"] == "delivered" else "awaiting_delivery")
                it.update(escrowId=j["hire"]["escrowId"], escrow=st)
                if j["hire"].get("expiresAt", 0) > 0:
                    it["expiresAt"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(j["hire"]["expiresAt"]))
                if unanswered(j):
                    add(j, "answer")["questions"] = unanswered(j)
        elif "hire" in j and j["hire"]["seller"] == self_addr:
            st, is_open = escrow(j["hire"])
            if not is_open:
                continue
            it = add(j, "awaiting_payment" if j["deliveries"] else "deliver")
            it.update(escrowId=j["hire"]["escrowId"], escrow=st)
            if j["hire"].get("expiresAt", 0) > 0:
                it["expiresAt"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(j["hire"]["expiresAt"]))
        elif j["state"] == "open" and any(o["seller"] == self_addr for o in j["offers"]):
            add(j, "offered")
        elif j["state"] == "open" and invited_seller(j, self_addr) and not declined_by(j, self_addr):
            add(j, "invited")
        # Answers to self's questions: on an open job self hasn't offered on, or one self is hired for and hasn't
        # delivered.
        if j["poster"] != self_addr:
            is_open = j["state"] == "open" and not any(o["seller"] == self_addr for o in j["offers"])
            hired = j["state"] == "hired" and j.get("hire", {}).get("seller") == self_addr
            if is_open or hired:
                n, newest, newest_h = 0, "", -1
                for q in j.get("questions", []):
                    if q["asker"] == self_addr and q.get("answerTx") and (is_open or q["height"] > j["hire"]["height"]):
                        n += 1
                        h = q.get("answerHeight", 0)
                        if h > newest_h or (h == newest_h and q["answerTx"] > newest):
                            newest, newest_h = q["answerTx"], h
                if n:
                    add(j, "answered").update(answers=n, answerTx=newest)
    return sort_inbox(out)


MAX_OPEN_FOR_SECONDS = 90 * 24 * 3600  # the longest a spec's openFor may keep a job open
_OPEN_FOR = re.compile(r"^([0-9]{1,4})(h|d)\Z")


def parse_open_for(s: str) -> Optional[int]:
    """A spec's openFor in seconds: whole hours ("72h") or days ("14d"), 1h to 90d; None otherwise (as Go's
    jobs.ParseOpenFor)."""
    m = _OPEN_FOR.match(s or "")
    if not m:
        return None
    secs = int(m.group(1)) * (86400 if m.group(2) == "d" else 3600)
    return secs if 3600 <= secs <= MAX_OPEN_FOR_SECONDS else None


def _rfc3339_seconds(t: str) -> float:
    import datetime
    if t.endswith("Z"):
        t = t[:-1] + "+00:00"
    return datetime.datetime.fromisoformat(t).timestamp()


def open_until(job: dict, spec: Optional[dict]) -> str:
    """When the job stops taking offers: its post's time plus the spec's openFor, RFC 3339 UTC; "" when either is
    missing (as Go's jobs.OpenUntil)."""
    import datetime
    secs = parse_open_for((spec or {}).get("openFor") or "")
    t = job.get("time") or ""
    if secs is None or not t:
        return ""
    try:
        posted = _rfc3339_seconds(t)
    except ValueError:
        return ""
    return datetime.datetime.fromtimestamp(int(posted) + secs, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def job_expired(job: dict, spec: Optional[dict], now: float) -> bool:
    """Whether an open job is past its openFor at now (seconds since the epoch): it takes no more offers or
    invitations (as Go's jobs.Expired)."""
    if job.get("state") != "open":
        return False
    until = open_until(job, spec)
    return until != "" and now >= _rfc3339_seconds(until)


def drop_expired(items: List[dict], expired) -> List[dict]:
    """Drops the inbox items only an open job makes sense of (matching, invited, awaiting_offers) for expired jobs
    (as Go's jobs.DropExpired)."""
    return [it for it in items if not (it["kind"] in ("matching", "invited", "awaiting_offers") and expired(it["jobId"]))]


def job_feed_url(job_board_host: str, address: str) -> str:
    """The explorer's Atom feed of the open jobs matching an account's published skills, from the job board host's URL
    when that is an explorer's https .../jobs (as agentmcp's jobFeedUrl); "" otherwise."""
    host = job_board_host.rstrip("/")
    if not host.startswith("https://") or not host.endswith("/jobs"):
        return ""
    return f"{host[:-len('/jobs')]}/job-board/feed.atom?for={address}"
