"""Pay-once retrieval (docs/PAID-RETRIEVAL.md), the buyer's side, as Go's package paywall does it
(retrieve.go): a buyer that paid and lost the response reads it again instead of paying again.

A seller that turned it on keeps each paid response for 24 hours and serves it at PAID_PATH_PREFIX +
the purchase ID to the buyer alone: the request must be signed now by the key of the account that
paid (HEADER_PAID_AUTH). The purchase ID is no secret and opens nothing by itself: it is a hash of
public facts (who paid whom, with which payment), which a buyer computes from what it paid. Each
signed request is good once, for five minutes.

Shared vectors: clients/testdata/paidretrieval.json.
"""

import base64
import hashlib
import json
import re
import time
import urllib.parse
from dataclasses import dataclass
from typing import Optional

from .keys import Key
from .promise import trim_answer_space
from .receipt import RECEIPT_HEADER

PAID_PATH_PREFIX = "/x402/paid/"  # where a paywall serves kept paid responses: + the purchase ID
HEADER_PURCHASE = "X-AETHER-PURCHASE"  # response header: a kept paid response's purchase ID
HEADER_PAID_AUTH = "X-AETHER-PAID-AUTH"  # request header: the buyer's signed request to read it again
HEADER_PAID_STATUS = "X-AETHER-PAID-STATUS"  # response header: the HTTP status it was first served with
PAID_RESPONSE_TTL_SECONDS = 86_400  # how long a paid response is kept
ERR_PAID_AUTH_REQUIRED = "auth_required"
ERR_PAID_AUTH_REPLAYED = "auth_replayed"
ERR_NO_PURCHASE = "no_purchase"

_PURCHASE_DOMAIN = "aether-x402-purchase/v1\n"
_PAID_READ_DOMAIN = "aether-x402-paid-read/v1\n"
_HASH = re.compile(r"[0-9a-f]{64}", re.ASCII)
_MAX_KEPT = 4 << 20


def _lines(domain: str, *fields) -> bytes:
    return (domain + "".join(f"{f}\n" for f in fields)).encode()


def purchase_id(network: str, pay_to: str, scheme: str, payer: str, payment: str) -> str:
    """Names one paid response: the hex SHA-256 of the network, the payee, the scheme, the payer and
    the payment (a transaction hash, a request ID or an escrow id), a line each under a domain line."""
    return hashlib.sha256(_lines(_PURCHASE_DOMAIN, network, pay_to, scheme, payer, purchase_payment(scheme, payment))).hexdigest()


_TX_HASH_SCHEMES = frozenset({"aether-memo", "exact", "upto"})
_UPPER_A_TO_Z = {c: c - 32 for c in range(ord("a"), ord("z") + 1)}


def purchase_payment(scheme: str, payment: str) -> str:
    """A payment as a purchase ID names it. Where the payment is a transaction hash (aether-memo,
    exact, upto) it is the hash as the paywall reads it: without the space around it and with a to z
    in upper case (only those: str.upper would also change other letters), so a hash held in lower
    case names the same purchase. A request ID or an escrow id is taken as it is."""
    if scheme not in _TX_HASH_SCHEMES:
        return payment
    return trim_answer_space(payment).translate(_UPPER_A_TO_Z)


def is_purchase_id(s) -> bool:
    """Whether s has the form of a purchase ID."""
    return isinstance(s, str) and bool(_HASH.fullmatch(s))


def paid_read_message(network: str, pay_to: str, purchase: str, account: str, timestamp: int) -> bytes:
    """The exact bytes account signs to read the response kept under purchase at the service paid at
    pay_to."""
    return _lines(_PAID_READ_DOMAIN, network, pay_to, purchase, account, timestamp)


def paid_auth_header(key: Key, network: str, pay_to: str, purchase: str, timestamp: int) -> str:
    """The HEADER_PAID_AUTH value: key's signed request, at timestamp (unix seconds), to read purchase
    again."""
    sig = key.sign(paid_read_message(network, pay_to, purchase, key.address, timestamp), deterministic=True)
    v = {"account": key.address, "pubKey": base64.b64encode(key.public_key).decode(), "timestamp": timestamp,
         "signature": base64.b64encode(sig).decode()}
    return base64.b64encode(json.dumps(v, separators=(",", ":")).encode()).decode()


def paid_record_url(service_url: str, retrieve_url: str, purchase: str) -> str:
    """Where purchase is read again, for a service reached at service_url whose offer names
    retrieve_url ("": at the service's origin). A retrieve_url on another host than the service's
    raises ValueError: a signed request must not be sent to wherever an offer points."""
    if not is_purchase_id(purchase):
        raise ValueError("not a purchase ID")
    try:
        su = urllib.parse.urlsplit(service_url)
    except ValueError:
        su = None
    if su is None or su.scheme not in ("http", "https") or not su.netloc:
        raise ValueError(f"{service_url!r} is not an http(s) URL")
    base = f"{su.scheme}://{su.netloc}{PAID_PATH_PREFIX}"
    if retrieve_url:
        try:
            cu = urllib.parse.urlsplit(retrieve_url)
        except ValueError:
            cu = None
        if (cu is None or cu.scheme != su.scheme or cu.netloc != su.netloc or cu.query or cu.fragment or "?" in retrieve_url
                or "#" in retrieve_url or not cu.path.endswith(PAID_PATH_PREFIX)):
            raise ValueError(f"the service's retrieveUrl {retrieve_url!r} is not under {su.scheme}://{su.netloc}")
        base = f"{cu.scheme}://{cu.netloc}{cu.path}"
    return base + purchase


@dataclass
class Retrieved:
    """A paid response read again."""
    status: int  # the HTTP status it was first served with
    content_type: str
    body: bytes
    receipt: str = ""  # the X-PAYMENT-RECEIPT header it was served with ("" for none)


class NotKept(Exception):
    """retrieve_paid's error when the service keeps nothing for this buyer under the ID: it was never
    kept, it is another account's, or its 24 hours are over."""

    def __init__(self):
        super().__init__("the service keeps no response for this purchase")


def retrieve_paid(target: str, key: Key, network: str, pay_to: str, purchase: str, *, allow_private: bool = False,
                  now: Optional[float] = None) -> Retrieved:
    """Reads purchase again from target (paid_record_url), as key's account, signing the request now.
    Redirects aren't followed. Raises NotKept if the seller keeps nothing under the ID for this
    account, ValueError for any other answer."""
    from .paywall import _get_header, _http  # it imports this module
    auth = paid_auth_header(key, network, pay_to, purchase, int(time.time() if now is None else now))
    r = _http("GET", target, b"", {HEADER_PAID_AUTH: auth}, allow_private=allow_private)
    if r.status == 200:
        if _get_header(r.headers, HEADER_PURCHASE) != purchase:
            raise ValueError(f"{target} answered 200 without this purchase's ID: not a kept response")
        if r.truncated or len(r.body) > _MAX_KEPT:
            raise ValueError(f"{target} answered with more than a kept response holds")
        try:
            status = int(_get_header(r.headers, HEADER_PAID_STATUS) or "")
        except ValueError:
            status = 0
        return Retrieved(status, _get_header(r.headers, "Content-Type") or "", r.body, _get_header(r.headers, RECEIPT_HEADER) or "")
    if r.status == 404:
        raise NotKept()
    raise ValueError(f"{target} answered HTTP {r.status}: {r.body[:200].decode('utf-8', 'replace').strip()}")
