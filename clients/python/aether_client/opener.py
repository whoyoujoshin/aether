"""The account opener (cmd/faucet --opener; package opener in Go): it sends a new address
0.001 AETH once, only while the chain has no account for it, so the address's first mining find
can land. Asking takes a small proof of work: a nonce whose sha256("<challenge>:<nonce>") starts
with the challenge's number of zero bits. Shared vectors: clients/testdata/opener.json."""

import hashlib
import json
import time
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass
from typing import Optional


@dataclass
class OpenerReply:
    success: bool
    #: "account_exists" when the chain already has the account (counted as a success), "pending", or a refusal's code.
    code: str
    message: str
    tx_hash: str
    retry_after_seconds: int


def zero_bits(b: bytes) -> int:
    """Leading zero bits of b."""
    n = 0
    for x in b:
        if x:
            return n + 8 - x.bit_length()
        n += 8
    return n


def solve_challenge(challenge: str, bits: int, deadline: Optional[float] = None) -> str:
    """The first nonce (counting from 0) whose sha256("challenge:nonce") has at least bits leading
    zero bits. deadline: a time.monotonic() after which it gives up (TimeoutError)."""
    prefix = f"{challenge}:".encode()
    n = 0
    while True:
        if n % 65536 == 0 and deadline is not None and time.monotonic() > deadline:
            raise TimeoutError("gave up on the account opener's challenge")
        if zero_bits(hashlib.sha256(prefix + str(n).encode()).digest()) >= bits:
            return str(n)
        n += 1


class OpenerRefused(Exception):
    """An opener refused (a reason in reply.code and reply.message, maybe retry_after_seconds)."""

    def __init__(self, reply: OpenerReply):
        after = f" (try again in {reply.retry_after_seconds}s)" if reply.retry_after_seconds else ""
        super().__init__(f"the account opener didn't open it: {reply.message or 'it refused'}{after}")
        self.reply = reply


def _http(url: str, body: Optional[dict], timeout: float):
    """(status, parsed JSON or None)."""
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, headers={"Content-Type": "application/json"} if data else {},
                                 method="POST" if data else "GET")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            status, raw = resp.status, resp.read()
    except urllib.error.HTTPError as e:
        status, raw = e.code, e.read()
    try:
        return status, json.loads(raw or b"null")
    except ValueError:
        return status, None


def ask_opener(request_url: str, address: str, timeout: float = 120) -> OpenerReply:
    """Asks the opener at request_url (ending in /request) to open address: fetches its challenge,
    solves it, and sends the request. An address the chain already has comes back as success with
    code "account_exists". Raises OpenerRefused when the opener says no."""
    if not request_url.endswith("/request"):
        raise ValueError(f"the opener's URL {request_url} doesn't end in /request")
    deadline = time.monotonic() + timeout
    base = request_url[: -len("/request")]
    status, ch = _http(f"{base}/challenge?address={urllib.parse.quote(address)}", None, timeout)
    if status != 200:
        raise ConnectionError(f"the account opener didn't give a challenge: HTTP {status}")
    if (not isinstance(ch, dict) or not isinstance(ch.get("challenge"), str) or not ch["challenge"]
            or not isinstance(ch.get("bits"), int) or not 0 <= ch["bits"] <= 32):
        raise ValueError("the account opener gave an unusable challenge")
    nonce = solve_challenge(ch["challenge"], ch["bits"], deadline)
    status, raw = _http(request_url, {"address": address, "pow": {"challenge": ch["challenge"], "nonce": nonce}},
                        max(1.0, deadline - time.monotonic()))
    if not isinstance(raw, dict):
        if status >= 400:
            raise ConnectionError(f"couldn't reach the account opener: HTTP {status}")
        raw = {}
    reply = OpenerReply(
        success=raw.get("success") is True,
        code=raw.get("code") if isinstance(raw.get("code"), str) else "",
        message=raw.get("message") if isinstance(raw.get("message"), str) else "",
        tx_hash=raw.get("tx_hash") if isinstance(raw.get("tx_hash"), str) else "",
        retry_after_seconds=raw.get("retry_after_seconds") if isinstance(raw.get("retry_after_seconds"), int) else 0,
    )
    if reply.success or reply.code == "pending":
        return reply
    if reply.code == "account_exists":
        reply.success = True
        return reply
    raise OpenerRefused(reply)
