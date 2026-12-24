"""Identity proofs (docs/AGENT-PROFILE.md, "Proving who you are"), as Go's package identity makes and checks them.

An agent signs a short statement with its account's ML-DSA-44 key; a verifier checks the signature, that the chain
says that key signs for the account, the audience, the nonce and the age. Nothing goes on chain. Tested against
clients/testdata/identity.json.
"""

import base64
import json
import time
from datetime import datetime, timezone
from typing import Callable, Optional

from . import bech32
from .keys import PUBKEY_BYTES, Key
from .rotation import signs_for

DOMAIN = "aether-identity/v1"
TOKEN_PREFIX = "aid1."
MAX_FIELD = 128
MIN_NONCE = 8
DEFAULT_MAX_AGE = 600
CLOCK_SKEW = 120
_SIGNATURE_BYTES = 2420


def statement_text(s: dict) -> str:
    """The exact text signed, for {"account", "audience", "nonce", "issued"}."""
    return (f"{DOMAIN}\naccount: {s['account']}\naudience: {s['audience']}\nnonce: {s['nonce']}\n"
            f"issued: {int(s['issued'])}\n")


def check_field(name: str, v: str) -> Optional[str]:
    """Why v can't be an audience or nonce, or None."""
    if len(v) > MAX_FIELD:
        return f"{name} is at most {MAX_FIELD} characters"
    if any(ord(c) < 0x20 or ord(c) > 0x7E for c in v):
        return f"{name} may hold only printable ASCII characters"
    if v.strip(" ") != v or v.strip() != v:
        return f"{name} may not start or end with a space"
    return None


def _is_aether_address(a: str) -> bool:
    if a != a.lower():
        return False
    try:
        return bech32.decode(a)[0] == "aether"
    except ValueError:
        return False


def _check(s: dict) -> Optional[str]:
    if not _is_aether_address(s["account"]):
        return "account is not an Aether address"
    bad = check_field("audience", s["audience"]) or check_field("nonce", s["nonce"])
    if bad:
        return bad
    if not s["nonce"]:
        return "nonce is required: ask the verifier for one"
    if not s["issued"] > 0:
        return "issued is required"
    return None


def parse_statement(text: str) -> dict:
    """Reads statement_text back; raises ValueError saying why it isn't one."""
    lines = text.split("\n")
    if len(lines) != 6 or lines[0] != DOMAIN or lines[5] != "":
        raise ValueError("not an aether-identity/v1 statement")
    vals = []
    for i, k in enumerate(("account: ", "audience: ", "nonce: ")):
        if not lines[i + 1].startswith(k):
            raise ValueError(f'line {i + 2} is not "{k.strip()}"')
        vals.append(lines[i + 1][len(k):])
    issued = lines[4][len("issued: "):] if lines[4].startswith("issued: ") else ""
    try:
        n = int(issued)
    except ValueError:
        n = None
    if n is None or str(n) != issued:
        raise ValueError('line 5 is not "issued: <unix seconds>"')
    s = {"account": vals[0], "audience": vals[1], "nonce": vals[2], "issued": n}
    bad = _check(s)
    if bad:
        raise ValueError(bad)
    return s


def _b64(b: bytes) -> str:
    return base64.urlsafe_b64encode(b).decode().rstrip("=")


def _unb64(s: str) -> bytes:
    if not s or any(c not in "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_" for c in s) or len(s) % 4 == 1:
        raise ValueError("not base64url")
    raw = base64.urlsafe_b64decode(s + "=" * (-len(s) % 4))
    if _b64(raw) != s:  # Go's RawURLEncoding refuses non-zero trailing bits
        raise ValueError("not base64url")
    return raw


def proof_token(statement: dict, public_key: bytes, signature: bytes) -> str:
    """aid1.<statement>.<public key>.<signature>, each unpadded base64url."""
    return TOKEN_PREFIX + ".".join(_b64(b) for b in (statement_text(statement).encode(), public_key, signature))


def parse_proof(token: str) -> dict:
    """Reads a token (its form only; verify_identity checks the rest): {"statement", "public_key", "signature"}.
    Raises ValueError saying why it isn't one."""
    t = (token or "").strip()
    if not t.startswith(TOKEN_PREFIX):
        raise ValueError(f"a proof starts {TOKEN_PREFIX}")
    parts = t[len(TOKEN_PREFIX):].split(".")
    if len(parts) != 3:
        raise ValueError("a proof is aid1.<statement>.<public key>.<signature>")
    raw = []
    for i, p in enumerate(parts):
        try:
            raw.append(_unb64(p))
        except ValueError:
            raise ValueError(f"part {i + 1} is not base64url") from None
    try:
        text = raw[0].decode("utf-8")
    except UnicodeDecodeError:
        raise ValueError("not an aether-identity/v1 statement") from None
    statement = parse_statement(text)
    if len(raw[1]) != PUBKEY_BYTES:
        raise ValueError("the public key is not an ML-DSA-44 key")
    if len(raw[2]) != _SIGNATURE_BYTES:
        raise ValueError("the signature is not an ML-DSA-44 signature")
    return {"statement": statement, "public_key": raw[1], "signature": raw[2]}


def prove_identity(key: Key, audience: str, nonce: str, now: Optional[int] = None) -> str:
    """A proof that key's account is the agent's, over the verifier's audience and nonce."""
    s = {"account": key.address, "audience": audience, "nonce": nonce, "issued": int(time.time()) if now is None else int(now)}
    bad = _check(s)
    if bad:
        raise ValueError(bad)
    return proof_token(s, key.public_key, key.sign(statement_text(s).encode(), deterministic=True))


def _go_duration(sec: int) -> str:
    h, m, s = sec // 3600, (sec % 3600) // 60, sec % 60
    return f"{h}h{m}m{s}s" if h else f"{m}m{s}s" if m else f"{s}s"


def verify_identity(token: str, stored_key: Callable[[str], Optional[bytes]], audience: str = "", nonce: str = "",
                    max_age: int = 0, now: Optional[int] = None) -> dict:
    """Checks token against what you asked for and the key the chain stores on the account (stored_key:
    AetherClient.account_pub_key; None when none is stored; it raises when the chain can't be read, and so does
    this). Returns {"valid", "account", "audience", "nonce", "issued", "problems"}."""
    try:
        p = parse_proof(token)
    except ValueError as e:
        return {"valid": False, "audience": "", "problems": [str(e)]}
    s = p["statement"]
    r = {"valid": False, "account": s["account"], "audience": s["audience"], "nonce": s["nonce"],
         "issued": datetime.fromtimestamp(s["issued"], timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")}
    problems = []
    now = int(time.time()) if now is None else int(now)
    max_age = max_age if max_age and max_age > 0 else DEFAULT_MAX_AGE
    if s["issued"] > now + CLOCK_SKEW:
        problems.append("it was made in the future: check the agent's clock")
    elif s["issued"] < now - max_age:
        problems.append(f"it is older than {_go_duration(max_age)}: ask for a fresh one")
    if audience and s["audience"] != audience:
        problems.append(f"it was made for {json.dumps(s['audience'])}, not {json.dumps(audience)}")
    if nonce and s["nonce"] != nonce:
        problems.append("it signs a different nonce: it was made for another request")
    elif not nonce and len(s["nonce"]) < MIN_NONCE:
        problems.append(f"its nonce is under {MIN_NONCE} characters")
    if not Key.verify(p["public_key"], statement_text(s).encode(), p["signature"]):
        problems.append("the signature doesn't match the statement")
        return {**r, "problems": problems}
    if not signs_for(s["account"], p["public_key"], stored_key(s["account"])):
        problems.append(f"the key that signed doesn't sign for {s['account']} (a retired key after a rotation, or another account's)")
    return {**r, "problems": problems} if problems else {**r, "valid": True}
