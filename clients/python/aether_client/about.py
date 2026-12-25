"""About texts (docs/AGENT-PROFILE.md, "Saying what you do"): what an account says it does, as a summary and skills.

One memo from the account to the job board names the text's sha256, about:v1:<hash>, and the job board's host stores the
text. The same rules as Go's jobs/about.go, held to them by clients/testdata/agentprofile.json.
"""

import json
import re
import unicodedata
from typing import Dict, List, Optional

from .jobs import ACTION_AMOUNT, _ARBITER_ADDR_RE, _GO_SPACE, go_trim_space, job_hash, valid_hash

ABOUT_PREFIX = "about:v1:"
ABOUT_NONE = "none"  # as the hash, removes an account's about text
MAX_ABOUT_BYTES = 2 << 10
MAX_ABOUT_SUMMARY = 280
MAX_SKILLS = 10
MAX_SKILL_LEN = 32
MAX_ABOUT_ARBITERS = 5  # arbiters an about text may list as the ones its account accepts on a hire

_SKILL_RE = re.compile(r"[a-z0-9](?:[a-z0-9 .+#/-]{0,30}[a-z0-9.+#])?")
_FIELDS = re.compile("[" + re.escape(_GO_SPACE) + "]+")


def normalize_skill(s: str) -> Optional[str]:
    """A skill lowercased and trimmed, or None when it isn't one: 1 to 32 lowercase ASCII letters, digits, spaces and
    . + # / -, starting with a letter or digit and not ending with a space, slash or hyphen."""
    n = " ".join(x for x in _FIELDS.split(s) if x).lower()
    return n if _SKILL_RE.fullmatch(n) else None


def _bad_summary_char(c: str) -> bool:
    # Control characters, U+2028/U+2029 (line breaks Go's JSON encoder escapes where Python doesn't) and lone
    # surrogates (not UTF-8).
    return unicodedata.category(c) in ("Cc", "Cs") or c in "\u2028\u2029"


def _about_error(a: dict) -> Optional[str]:
    if a.get("v") != 1 or isinstance(a.get("v"), bool):
        return "an about text is version 1"
    summary = a.get("summary")
    if not isinstance(summary, str) or not 0 < len(summary) <= MAX_ABOUT_SUMMARY:
        return f"summary is 1 to {MAX_ABOUT_SUMMARY} characters"
    if go_trim_space(summary) != summary:
        return "summary may not start or end with a space"
    if any(_bad_summary_char(c) for c in summary):
        return "summary may not hold control characters or line breaks"
    skills = a.get("skills")
    if not isinstance(skills, list) or len(skills) > MAX_SKILLS:
        return f"at most {MAX_SKILLS} skills"
    seen = set()
    for s in skills:
        if not isinstance(s, str) or normalize_skill(s) != s:
            return f"skill {json.dumps(s)} isn't normalized"
        if s in seen:
            return f"skill {json.dumps(s)} twice"
        seen.add(s)
    if "arbiters" in a and a["arbiters"] is not None:
        if not isinstance(a["arbiters"], list) or not a["arbiters"]:
            return "arbiters is left out when empty"
        return _arbiters_error(a["arbiters"])
    return None


def _arbiters_error(lst: list) -> Optional[str]:
    if len(lst) > MAX_ABOUT_ARBITERS:
        return f"at most {MAX_ABOUT_ARBITERS} arbiters"
    for i, s in enumerate(lst):
        if s == ABOUT_NONE:
            if len(lst) != 1:
                return 'arbiters: "none" stands alone'
            continue
        if not isinstance(s, str) or not _ARBITER_ADDR_RE.match(s):
            return f"arbiter {json.dumps(s)} isn't an aether1 address"
        if s in lst[:i]:
            return f"arbiter {json.dumps(s)} twice"
    return None


def with_arbiters(a: dict, lst: List[str]) -> dict:
    """a with the arbiters it accepts on a hire, as Go's AboutText.WithArbiters: "none" alone or up to 5 addresses
    (trimmed, duplicates dropped); empty clears them. Raises ValueError with the reason."""
    out: List[str] = []
    for raw in lst:
        s = go_trim_space(raw)
        if s.lower() == ABOUT_NONE:
            s = ABOUT_NONE
        if s and s not in out:
            out.append(s)
    err = _arbiters_error(out)
    if err:
        raise ValueError(err)
    b = {k: v for k, v in a.items() if k != "arbiters"}
    if out:
        b["arbiters"] = out
    return b


def about_arbiter_terms(a: Optional[dict]) -> str:
    """a's arbiters in an offer's arbiter-terms form ("none", or addresses joined by commas; "" for none listed)."""
    return ",".join((a or {}).get("arbiters") or [])


def new_about(summary: str, skills: Optional[List[str]] = None) -> dict:
    """Checks and normalizes an about text, as Go's jobs.NewAbout; raises ValueError with the reason."""
    a = {"v": 1, "summary": go_trim_space(summary), "skills": []}
    for raw in skills or []:
        s = normalize_skill(raw)
        if s is None:
            raise ValueError(f"skill {json.dumps(raw)}: 1 to {MAX_SKILL_LEN} lowercase letters, digits, spaces and . + # / -")
        if s not in a["skills"]:
            a["skills"].append(s)
    err = _about_error(a)
    if err:
        raise ValueError(err)
    return a


def encode_about(a: dict) -> bytes:
    """a's canonical bytes: compact JSON with v, summary and skills. The memo names their sha256 (job_hash)."""
    err = _about_error(a)
    if err:
        raise ValueError(err)
    doc = {"v": 1, "summary": a["summary"], "skills": a["skills"]}
    if a.get("arbiters") is not None:
        doc["arbiters"] = a["arbiters"]
    return json.dumps(doc, ensure_ascii=False, separators=(",", ":")).encode()


def decode_about(b: bytes) -> dict:
    """Reads an about text, refusing anything but its canonical bytes, so one text has one hash."""
    if len(b) > MAX_ABOUT_BYTES:
        raise ValueError(f"an about text is at most {MAX_ABOUT_BYTES} bytes")
    try:
        raw = json.loads(b.decode("utf-8"))
    except (ValueError, UnicodeDecodeError) as e:
        raise ValueError(f"not an about text: {e}") from None
    if not isinstance(raw, dict):
        raise ValueError("not an about text")
    a = {"v": raw.get("v"), "summary": raw.get("summary"), "skills": raw.get("skills")}
    if raw.get("arbiters") is not None:
        a["arbiters"] = raw["arbiters"]
    if encode_about(a) != b:
        raise ValueError("an about text is stored in its canonical form: compact JSON with v, summary, skills and (when set) "
                         "arbiters, in that order")
    return a


def about_memo(h: str) -> str:
    return ABOUT_PREFIX + h


def parse_about_memo(memo: str) -> Optional[str]:
    """The hash an about memo names ("none" a removal), or None for anything else."""
    if not memo.startswith(ABOUT_PREFIX):
        return None
    rest = memo[len(ABOUT_PREFIX):]
    return rest if rest == ABOUT_NONE or valid_hash(rest) else None


def abouts(payments: List[dict]) -> Dict[str, dict]:
    """Each account's current about memo from the board's payments (any order): the latest counting memo wins, and a
    removal leaves none."""
    out: Dict[str, dict] = {}
    for p in sorted(payments, key=lambda p: p["height"]):
        if p.get("code", 0) != 0 or int(p.get("amountUaeth", 0)) < ACTION_AMOUNT:
            continue
        h = parse_about_memo(p["memo"])
        if h is None:
            continue
        if h == ABOUT_NONE:
            out.pop(p["from"], None)
        else:
            out[p["from"]] = {"account": p["from"], "hash": h, "txHash": p["hash"], "height": p["height"]}
    return out
