"""Answer promises (docs/ANSWER-PROMISES.md), the buyer's side, as Go's package paywall does it
(promise.go): a seller states, in the offers it already signs, what a paid answer will be, in three
terms a program can check:

  - it is not empty;
  - it is JSON holding these fields;
  - one of its fields is a time no older than a bound.

The promise rides in the signed offers and nowhere else: the standard x402 offer (the JWS in
extensions["offer-receipt"], ML-DSA-65: offer_promise) and, for an escrowed call, the signed escrow
offer (escrow_call). A promise named only in an offer's plain extra.answer binds nobody, and is
refused.

The seller's own paywall holds it to the promise first: an answer that breaks it is not sent, the
buyer gets a 502 promise_broken (is_promise_broken), and the payment may be presented again.
check_answer is the same check for a buyer, on what it received.

A promise is a dict as it is on the wire: {"nonEmpty": bool, "fields": [str], "freshness":
{"field": str, "maxAgeSeconds": int}}, each part optional. Shared vectors:
clients/testdata/promises.json.
"""

import base64
import hashlib
import json
import math
import re
import time
from dataclasses import dataclass
from typing import List, Optional, Tuple

from dilithium_py.ml_dsa import ML_DSA_65

_ANSWER_PROMISE_DOMAIN = "aether-x402-answer-promise/v1\n"
OFFER_RECEIPT_EXTENSION = "offer-receipt"  # the x402 extensions key the signed offers are under
OFFER_ALG = "ML-DSA-65"  # the JWS alg of a signed offer
_PUBKEY_BYTES = 1952
_SIGNATURE_BYTES = 3309
_OFFER_VERSION = 1

MAX_PROMISE_FIELDS = 32  # the most fields a promise names
MAX_PROMISE_FIELD = 128  # the longest one, in bytes
ERR_PROMISE_BROKEN = "promise_broken"  # the error of the 502 a paywall answers in place of an answer that breaks its promise
BROKEN_EMPTY = "empty"
BROKEN_NOT_JSON = "not_json"
BROKEN_MISSING_FIELD = "missing_field"
BROKEN_NO_TIMESTAMP = "no_timestamp"
BROKEN_STALE = "stale"
_CLOCK_SKEW_SECONDS = 300  # how far in the future a freshness timestamp may be


def _lines(domain: str, *fields) -> bytes:
    return (domain + "".join(f"{f}\n" for f in fields)).encode()


def _is_int(v) -> bool:
    return isinstance(v, int) and not isinstance(v, bool)


def _field_problem(f) -> Optional[str]:
    if (not isinstance(f, str) or not f or len(f.encode("utf-8", "surrogatepass")) > MAX_PROMISE_FIELD or any(c in f for c in ",\r\n")
            or f.startswith(".") or f.endswith(".") or ".." in f):
        return (f"answer promise: {f!r} is not a field name (dots step into objects; no commas or line breaks; "
                f"at most {MAX_PROMISE_FIELD} bytes)")
    return None


def promise_problem(p) -> Optional[str]:
    """Why p can't be a signed promise, or None if it can (None p: no promise, which is fine)."""
    if p is None:
        return None
    if not isinstance(p, dict):
        return "answer promise: not an object"
    non_empty, fields, fr = p.get("nonEmpty"), p.get("fields"), p.get("freshness")
    if non_empty is not None and not isinstance(non_empty, bool):
        return "answer promise: nonEmpty is not true or false"
    if fields is not None and not isinstance(fields, list):
        return "answer promise: fields is not a list"
    if fr is not None and not isinstance(fr, dict):
        return "answer promise: freshness is not an object"
    fields = fields or []
    if not non_empty and not fields and fr is None:
        return "answer promise: it promises nothing"
    if len(fields) > MAX_PROMISE_FIELDS:
        return f"answer promise: {len(fields)} fields; at most {MAX_PROMISE_FIELDS}"
    seen = set()
    for f in fields:
        problem = _field_problem(f)
        if problem:
            return problem
        if f in seen:
            return f"answer promise: field {f!r} is named twice"
        seen.add(f)
    if fr is not None:
        problem = _field_problem(fr.get("field"))
        if problem:
            return problem
        age = fr.get("maxAgeSeconds")
        if not _is_int(age) or age <= 0 or age >= 1 << 63:
            return "answer promise: the freshness bound must be a positive whole number of seconds"
    return None


def promise_hash(p) -> str:
    """What a signature that covers p commits to: the hex SHA-256 of its terms, a line each under a
    domain line. "" for no promise."""
    if not p:
        return ""
    fr = p.get("freshness")
    return hashlib.sha256(_lines(_ANSWER_PROMISE_DOMAIN, "true" if p.get("nonEmpty") else "false", ",".join(p.get("fields") or []),
                                 fr["field"] if fr else "", fr["maxAgeSeconds"] if fr else 0)).hexdigest()


def same_promise(a, b) -> bool:
    """Whether two promises have the same terms."""
    return promise_hash(a) == promise_hash(b)


def read_signed_promise(v) -> Optional[dict]:
    """A promise from a signed payload: None for none. Raises ValueError on a term it doesn't know
    (a promise this code can't check must not be read as a weaker one), a wrong shape, or a promise
    that can't be signed."""
    if v is None:
        return None
    if not isinstance(v, dict):
        raise ValueError("answer promise: not an object")
    for k in v:
        if k not in ("nonEmpty", "fields", "freshness"):
            raise ValueError(f"answer promise: unknown term {k!r}")
    if isinstance(v.get("freshness"), dict):
        for k in v["freshness"]:
            if k not in ("field", "maxAgeSeconds"):
                raise ValueError(f"answer promise: unknown freshness term {k!r}")
    problem = promise_problem(v)
    if problem:
        raise ValueError(problem)
    out = {}
    if v.get("nonEmpty"):
        out["nonEmpty"] = True
    if v.get("fields"):
        out["fields"] = list(v["fields"])
    if v.get("freshness"):
        out["freshness"] = {"field": v["freshness"]["field"], "maxAgeSeconds": v["freshness"]["maxAgeSeconds"]}
    return out


@dataclass
class PromiseBroken:
    """How an answer breaks a promise."""
    reason: str  # BROKEN_EMPTY, BROKEN_NOT_JSON, BROKEN_MISSING_FIELD, BROKEN_NO_TIMESTAMP or BROKEN_STALE
    field: str  # the field, for a missing or stale one
    detail: str


_MISSING = object()


def _lookup(doc: dict, path: str):
    cur = doc
    for step in path.split("."):
        if not isinstance(cur, dict) or step not in cur:
            return _MISSING
        cur = cur[step]
    return cur


# RFC 3339, as Go's time.RFC3339Nano reads it: a date, "T", a time, an optional fraction, and "Z" or
# an offset.
_RFC3339 = re.compile(r"(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:[.,](\d+))?(Z|[+-]\d{2}:\d{2})", re.ASCII)
_NUMERIC = re.compile(r"[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?", re.ASCII)
_MONTH_DAYS = (31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31)


def _days_from_civil(y: int, m: int, d: int) -> int:
    """Days from 1970-01-01 to y-m-d in the proleptic Gregorian calendar (any year, 0 included)."""
    y -= m <= 2
    era = y // 400
    yoe = y - era * 400
    doy = (153 * (m + (-3 if m > 2 else 9)) + 2) // 5 + d - 1
    doe = yoe * 365 + yoe // 4 - yoe // 100 + doy
    return era * 146097 + doe - 719468


def _rfc3339_seconds(s: str) -> Optional[float]:
    m = _RFC3339.fullmatch(s)
    if not m:
        return None
    year, month, day, hour, minute, second = (int(x) for x in m.groups()[:6])
    if not 1 <= month <= 12 or hour > 23 or minute > 59 or second > 59:
        return None
    leap = year % 4 == 0 and (year % 100 != 0 or year % 400 == 0)
    if not 1 <= day <= _MONTH_DAYS[month - 1] + (1 if leap and month == 2 else 0):
        return None
    offset = 0
    if m.group(8) != "Z":
        oh, om = int(m.group(8)[1:3]), int(m.group(8)[4:6])
        if oh > 24 or om > 60:  # Go's bounds
            return None
        offset = (-1 if m.group(8)[0] == "-" else 1) * (oh * 3600 + om * 60)
    frac = float("0." + m.group(7)) if m.group(7) else 0.0
    return _days_from_civil(year, month, day) * 86400 + hour * 3600 + minute * 60 + second - offset + frac


def _unix_seconds(n) -> Optional[float]:
    try:
        n = float(n)
    except (OverflowError, ValueError):
        return None
    if math.isnan(n) or math.isinf(n) or n <= 0:
        return None
    return n / 1000 if n > 1e11 else n  # milliseconds


def _answer_time(v) -> Optional[float]:
    """A freshness field read: an RFC 3339 string, or unix seconds (milliseconds when too big for
    seconds), as a number or in a string."""
    if isinstance(v, str):
        t = _rfc3339_seconds(v)
        if t is not None:
            return t
        return _unix_seconds(v) if _NUMERIC.fullmatch(v) else None
    if isinstance(v, (int, float)) and not isinstance(v, bool):
        return _unix_seconds(v)
    return None


def _no_constants(name):
    raise ValueError(f"{name} is not JSON")


def _strict_json(text: str):
    """One JSON value and nothing after it, as any JSON parser reads it (no NaN or Infinity)."""
    return json.loads(text, parse_constant=_no_constants)


# The characters trimmed from both ends of an answer before it is held to a promise, and of a
# transaction hash before it names a purchase. The set is written out, the same in the Go,
# TypeScript and Python code, because each language's own trim takes a different one: this is
# Unicode's White_Space, without U+001C to U+001F (which str.strip takes).
ANSWER_SPACE = ("\t\n\v\f\r \x85\xa0\u1680" + "".join(chr(c) for c in range(0x2000, 0x200B))
                + "\u2028\u2029\u202f\u205f\u3000")


def trim_answer_space(s: str) -> str:
    """s without the answer-space characters at its ends."""
    return s.strip(ANSWER_SPACE)


def unserved(status: int) -> bool:
    """Whether a paywall counts a response with this status as not served (5xx, or 403): the payment
    may be presented again."""
    return status >= 500 or status == 403


def check_answer(p, status: int, body, at: Optional[float] = None) -> Optional[PromiseBroken]:
    """Holds a paid answer to promise p: None if it keeps the promise, or if there is nothing to hold
    it to: no promise, or a status that is "not served" already (5xx or 403), which nobody is charged
    for. Every other status is held to the promise, 404, 400 and 429 included. at is when the answer
    was given (unix seconds): now for a buyer. body is bytes or str."""
    if not p or unserved(status):
        return None
    text = trim_answer_space(body.decode("utf-8", "replace") if isinstance(body, (bytes, bytearray)) else body)
    fields, fr = p.get("fields") or [], p.get("freshness")
    at = time.time() if at is None else at
    if (p.get("nonEmpty") or fields or fr) and not text:
        return PromiseBroken(BROKEN_EMPTY, "", "it is empty")
    if p.get("nonEmpty") and text in ("null", '""', "{}", "[]"):
        return PromiseBroken(BROKEN_EMPTY, "", f"it is an empty JSON value ({text})")
    if not fields and not fr:
        return None
    try:
        doc = _strict_json(text)
    except (ValueError, RecursionError):
        doc = None
    if not isinstance(doc, dict):
        return PromiseBroken(BROKEN_NOT_JSON, "", "it is not a JSON object, so it holds none of the promised fields")
    for f in fields:
        if _lookup(doc, f) in (_MISSING, None):
            return PromiseBroken(BROKEN_MISSING_FIELD, f, f"the promised field {f!r} is missing")
    if fr:
        name = fr["field"]
        v = _lookup(doc, name)
        if v is _MISSING or v is None:
            return PromiseBroken(BROKEN_NO_TIMESTAMP, name, f"the field {name!r}, which says how fresh it is, is missing")
        t = _answer_time(v)
        if t is None:
            return PromiseBroken(BROKEN_NO_TIMESTAMP, name, f"the field {name!r} is not a time (RFC 3339, or unix seconds)")
        age = at - t
        if age > fr["maxAgeSeconds"]:
            return PromiseBroken(BROKEN_STALE, name, f"it is {round(age)}s old by its own {name!r}; the promise is at most {fr['maxAgeSeconds']}s")
        if age < -_CLOCK_SKEW_SECONDS:
            return PromiseBroken(BROKEN_STALE, name, f"its {name!r} is {round(-age)}s in the future")
    return None


def is_promise_broken(status: int, body) -> Optional[str]:
    """Whether a response is a paywall's promise_broken answer (the upstream's answer broke the
    seller's signed promise, so it wasn't served and the payment isn't used up): the reason ("" if
    it gives none), or None if the response is anything else."""
    if status != 502:
        return None
    try:
        e = json.loads(body)
    except (ValueError, TypeError, RecursionError):
        return None
    if not isinstance(e, dict) or e.get("error") != ERR_PROMISE_BROKEN:
        return None
    return e["reason"] if isinstance(e.get("reason"), str) else ""


@dataclass
class SignedOffer:
    """A signed offer (the JWS of an x402 offer-receipt extension), verified."""
    kid: str  # the JWS header's key ID
    public_key: bytes  # the ML-DSA-65 key that signed it; a paid response's X-AETHER-OFFER-RECEIPT-KEY ties it to the payee
    resource_url: str
    scheme: str
    network: str  # CAIP-2: "cosmos:<chain id>"
    asset: str
    pay_to: str
    amount: str
    valid_until: int = 0
    answer: Optional[dict] = None  # what the seller promises about the answer (None: nothing)


def _b64url(part, what: str) -> bytes:
    if not isinstance(part, str) or not re.fullmatch(r"[A-Za-z0-9_-]*", part) or len(part) % 4 == 1:
        raise ValueError(f"jws: {what} is not base64url")
    try:
        return base64.urlsafe_b64decode(part + "=" * (-len(part) % 4))
    except ValueError:
        raise ValueError(f"jws: {what} is not base64url") from None


def _json_object(raw: bytes, what: str) -> dict:
    try:
        v = _strict_json(raw.decode("utf-8"))
    except (ValueError, RecursionError):
        raise ValueError(f"jws: {what} is not JSON") from None
    if not isinstance(v, dict):
        raise ValueError(f"jws: {what} is not an object")
    return v


def verify_offer(compact: str, public_key: Optional[bytes] = None) -> SignedOffer:
    """Verifies a compact JWS offer (ML-DSA-65, deterministic FIPS 204 with an empty context) and
    reads its payload. public_key, if given, is the offer key the buyer expects; otherwise the key in
    the JWS header is used. If both are present they must be the same key. Raises ValueError if it
    doesn't check out."""
    parts = compact.split(".") if isinstance(compact, str) else []
    if len(parts) != 3 or not all(parts):
        raise ValueError("jws: compact serialization must have three parts")
    header, payload = _json_object(_b64url(parts[0], "header"), "header"), _json_object(_b64url(parts[1], "payload"), "payload")
    alg, kid = header.get("alg"), header.get("kid")
    if not isinstance(alg, str) or not alg or not isinstance(kid, str) or not kid:
        raise ValueError("jws: header must include alg and kid")
    key = public_key
    jwk = header.get("jwk")
    if jwk is not None:
        if not isinstance(jwk, dict):
            raise ValueError("jwk: not an object")
        if "priv" in jwk:
            raise ValueError("jwk: public key must not contain priv")
        if jwk.get("kty") != "AKP":
            raise ValueError(f"jwk: kty {jwk.get('kty')!r} is not AKP")
        if jwk.get("alg") != OFFER_ALG:
            raise ValueError(f"jwk: alg {jwk.get('alg')!r} is not {OFFER_ALG}")
        pub = _b64url(jwk.get("pub"), "jwk pub")
        if len(pub) != _PUBKEY_BYTES:
            raise ValueError(f"jwk: public key must be {_PUBKEY_BYTES} bytes")
        if key is not None and bytes(key) != pub:
            raise ValueError("jws: header jwk does not match the given public key")
        key = pub
    if alg != OFFER_ALG:
        raise ValueError(f"jws: alg {alg!r} is not {OFFER_ALG}")
    if key is None:
        raise ValueError("jws: no public key: give one, or use a JWS whose header carries jwk")
    if len(key) != _PUBKEY_BYTES:
        raise ValueError(f"jws: public key must be {_PUBKEY_BYTES} bytes")
    sig = _b64url(parts[2], "signature")
    if len(sig) != _SIGNATURE_BYTES:
        raise ValueError(f"jws: signature is {len(sig)} bytes, want {_SIGNATURE_BYTES}")
    try:
        ok = ML_DSA_65.verify(bytes(key), f"{parts[0]}.{parts[1]}".encode(), sig)
    except Exception:  # noqa: BLE001 - a key or signature the verifier won't read
        ok = False
    if not ok:
        raise ValueError("jws: bad signature")
    version = payload.get("version")
    if isinstance(version, bool) or not isinstance(version, (int, float)):
        raise ValueError("payload: missing version" if version is None else "payload: version is not a number")
    if int(version) != _OFFER_VERSION:
        raise ValueError(f"offer: unsupported version {version}")

    def text(k):
        return payload[k] if isinstance(payload.get(k), str) else ""

    until = payload.get("validUntil")
    o = SignedOffer(kid, bytes(key), text("resourceUrl"), text("scheme"), text("network"), text("asset"), text("payTo"), text("amount"),
                    int(until) if isinstance(until, (int, float)) and not isinstance(until, bool) else 0)
    if not (o.resource_url and o.scheme and o.network and o.asset and o.pay_to and o.amount):
        raise ValueError("offer: missing a required payload field")
    try:
        o.answer = read_signed_promise(payload.get("answer"))
    except ValueError as e:
        raise ValueError(f"offer: {e}") from None
    return o


def caip2_network(network: str) -> str:
    """An Aether chain ID, or an already-CAIP-2 network, as offer payloads carry it."""
    return network if ":" in network else f"cosmos:{network}"


def offer_promise(pr, index: int, public_key: Optional[bytes] = None) -> Tuple[Optional[dict], Optional[SignedOffer]]:
    """The buyer's read of a 402 (pr: its decoded body): the promise the seller signed in its standard
    x402 offer for accepts[index] (the JWS in extensions["offer-receipt"]). Returns (None, None) if
    the seller promises nothing and signed no offer for it, (None, offer) for a signed offer with no
    promise, and (promise, offer) for a signed promise. public_key, if given, is the offer key the
    buyer expects.

    Raises ValueError when the offer must not be relied on: a signed offer that doesn't verify or is
    for other terms, a promise in the offer's plain extra.answer that isn't the one signed, or one
    that no signed offer carries (nothing holds the seller to it)."""
    accepts = pr.get("accepts") if isinstance(pr, dict) else None
    if not isinstance(accepts, list) or not _is_int(index) or not 0 <= index < len(accepts) or not isinstance(accepts[index], dict):
        raise ValueError("no such offer")
    accept = accepts[index]
    extra = accept.get("extra")
    if extra is not None and not isinstance(extra, dict):
        raise ValueError("the offer's extra is not an object")
    plain = (extra or {}).get("answer")
    problem = promise_problem(plain)
    if problem:
        raise ValueError(problem)
    extensions = pr.get("extensions")
    if extensions is not None and not isinstance(extensions, dict):
        raise ValueError("extensions is not an object")
    ext = (extensions or {}).get(OFFER_RECEIPT_EXTENSION)
    if ext is not None and not isinstance(ext, dict):
        raise ValueError("offer-receipt extension: not an object")
    info = (ext or {}).get("info")
    if info is not None and not isinstance(info, dict):
        raise ValueError("offer-receipt extension: info is not an object")
    offers = (info or {}).get("offers")
    if offers is not None and not isinstance(offers, list):
        raise ValueError("offer-receipt extension: offers is not a list")
    for art in offers or []:
        if not isinstance(art, dict) or not _is_int(art.get("acceptIndex")) or art["acceptIndex"] != index:
            continue
        offer = verify_offer(art.get("signature"), public_key)
        network = accept.get("network")
        if (offer.pay_to != accept.get("payTo") or offer.scheme != accept.get("scheme")
                or not isinstance(network, str) or offer.network != caip2_network(network)):
            raise ValueError("the signed offer is for other terms than the offer it is attached to")
        if not same_promise(offer.answer, plain):
            raise ValueError("the offer's answer promise is not the one the seller signed")
        return offer.answer, offer
    if plain:
        raise ValueError("the offer names an answer promise, but no signed offer carries it: it binds nobody")
    return None, None


def promise_fields(p) -> List[str]:
    """The fields a promise names (its freshness field included), for showing to a person."""
    if not p:
        return []
    return list(p.get("fields") or []) + ([p["freshness"]["field"]] if p.get("freshness") else [])
