"""Escrowed calls: buying one request through an escrow (x402 scheme
aether-escrow; package paywall's escrow.go and agentmcp's escrowcall.go on
the Go side, docs/ESCROWED-CALLS.md).

The price of one call is locked in an x/escrow escrow instead of sent. The
seller is paid when the dispute window ends, unless an arbiter the seller
named refunds it first. The buyer keeps three things for a dispute: the
seller's signed offer (its consent to the arbiter), its signed receipt, and
the escrow id.

Everything a seller sends (offers, records, stored responses, an arbiter's
ruling) is untrusted data.
"""

import base64
import hashlib
import json
import re
import time
import urllib.parse
from dataclasses import dataclass
from typing import List, Optional

from .amount import format_amount
from .escrow import create_escrow_msg, escrow_created_id, escrow_outcome, get_escrow, release_escrow_msg
from .jobs import known_arbiter_of
from .keys import Key, address_bytes
from .paywall import (SCHEME_ESCROW, FetchPaidResult, PaymentError, _after_payment, _get_header, _http, _note_promise, _signing_host,
                      _with_receipt, _amounts, present_again)
from .promise import promise_hash, promise_problem, same_promise
from .receipt import RECEIPT_HEADER, ReceiptCheck, _pub, _sig_ok, decode_receipt, signed_for_payee, verify_receipt

CALL_TERMS_PREFIX = "call:v1:"  # starts the terms of an escrowed call's escrow
CALL_PATH_PREFIX = "/x402/call/"  # where a paywall serves a call's record: this + the escrow id
HEADER_CALL_AUTH = "X-AETHER-CALL-AUTH"  # a signed read of a call's stored response
CLAIM_NOTHING = "nothing"  # no response arrived
CLAIM_BAD = "bad"  # one did, and it isn't what the service sells
MAX_CLAIM_DETAIL = 2000  # bytes of the buyer's own words about a call
MAX_ESCROW_ARBITERS = 2
ERR_ESCROW_NOT_OPEN = "escrow_not_open"
ERR_ESCROW_MISMATCH = "escrow_mismatch"

_CALL_TERMS_DOMAIN = "aether-x402-call/v1\n"
_CALL_READ_DOMAIN = "aether-x402-call-read/v1\n"
_ESCROW_OFFER_DOMAIN = "aether-x402-escrow-offer/v1\n"
_CALL_CLAIM_DOMAIN = "aether-x402-call-claim/v1\n"
_ESCROW_MIN, _ESCROW_MAX = 60, 365 * 24 * 3600  # what x/escrow holds an escrow's length to
_DENOM_RE = re.compile(r"[a-zA-Z][a-zA-Z0-9/:._-]{2,127}")  # the SDK's denom rule
_HEX_HASH = re.compile(r"[0-9a-f]{64}")
_U64 = 1 << 64
# How often, and how far apart, an escrow the seller's node can't see yet is presented again.
_PROOF_RETRIES, _PROOF_RETRY_SECONDS = 5, 3.0
_MAX_RECORD = 4 << 20


def _lines(domain: str, *fields) -> bytes:
    return (domain + "".join(f"{f}\n" for f in fields)).encode()


def hash_hex(b: bytes) -> str:
    """The lowercase hex SHA-256 of b: a request body's hash, as receipts and call_terms state it."""
    return hashlib.sha256(b).hexdigest()


def receipt_header_hash(header: str) -> str:
    """What a notary is given for a receipt: the hex SHA-256 of the X-PAYMENT-RECEIPT header value,
    byte for byte as the buyer received it."""
    return hash_hex(header.encode())


def call_terms(invoice: str, method: str, request_hash: str) -> str:
    """The terms of the escrow paying for one call: "call:v1:" and the hex SHA-256 of the invoice, the
    method and the request body's hex SHA-256, a line each under a domain line. The invoice already
    names the path it was issued for, so the path isn't hashed again."""
    return CALL_TERMS_PREFIX + hash_hex(_lines(_CALL_TERMS_DOMAIN, invoice, method.upper(), request_hash))


def is_call_terms(terms) -> bool:
    """Whether terms are shaped like call_terms' result."""
    return isinstance(terms, str) and terms.startswith(CALL_TERMS_PREFIX) and bool(_HEX_HASH.fullmatch(terms[len(CALL_TERMS_PREFIX):]))


def _go_json(v) -> str:
    """Compact JSON as Go's encoding/json writes it (keys in the order given, <, > and & escaped), so
    a header is byte for byte what the Go buyer sends."""
    s = json.dumps(v, separators=(",", ":"), ensure_ascii=False)
    for c, esc in (("<", "\\u003c"), (">", "\\u003e"), ("&", "\\u0026"), ("\u2028", "\\u2028"), ("\u2029", "\\u2029")):
        s = s.replace(c, esc)
    return s


def _header(v) -> str:
    return base64.b64encode(_go_json(v).encode()).decode()


def _decode_header(s) -> Optional[dict]:
    try:
        v = json.loads(base64.b64decode(s, validate=True))
    except (ValueError, TypeError):
        return None
    return v if isinstance(v, dict) else None


def _valid_address(a) -> bool:
    if not isinstance(a, str):
        return False
    try:
        return len(address_bytes(a)) > 0
    except ValueError:
        return False


# --- the offer ---

@dataclass
class EscrowOffer:
    """An aether-escrow offer as a buyer reads it."""
    pay_to: str
    denom: str
    invoice: str
    price: int  # base units of denom
    arbiters: List[str]
    window_seconds: int  # how long the buyer has to dispute
    max_seconds: int  # the longest an escrow may run when it is presented
    refund_at_expiry: bool = False  # the seller also serves an escrow that refunds at its deadline
    call_url: str = ""  # the offer's callUrl, unchecked: see call_record_url
    signed_offer: str = ""  # the offer signed by the seller's receipt key, unchecked: see check_signed_offer
    # The offer's answer promise (extra.answer; aether_client.promise), unchecked like signed_offer:
    # it binds the seller only as part of the signed offer.
    answer: Optional[dict] = None

    @property
    def expires_in_seconds(self) -> int:
        """How long the buyer's escrow runs: the window plus half the room the offer leaves, so the
        escrow's block and a skewed clock fit on either side."""
        return self.window_seconds + (self.max_seconds - self.window_seconds + 1) // 2

    def expires_at(self, now: float) -> int:
        """The deadline (unix seconds) a buyer locking the escrow at now gives it."""
        return int(now) + self.expires_in_seconds


def read_escrow_offer(req) -> EscrowOffer:
    """Checks an aether-escrow entry of a 402's accepts and returns what a buyer needs to lock the
    escrow. Raises ValueError for an offer that must not be paid (as Go's paywall.ReadEscrowOffer)."""
    if not isinstance(req, dict) or req.get("scheme") != SCHEME_ESCROW:
        raise ValueError(f"not an {SCHEME_ESCROW} offer")
    extra = req.get("extra")
    extra = extra if isinstance(extra, dict) else {}
    raw = req.get("maxAmountRequired")
    if not isinstance(raw, str) or not re.fullmatch(r"[+-]?[0-9]+", raw) or not 0 < int(raw) < _U64:
        raise ValueError("the offer's price is invalid")
    pay_to, denom, invoice = req.get("payTo"), req.get("asset"), extra.get("invoice")
    if not _valid_address(pay_to):
        raise ValueError(f"the offer's payTo {pay_to!r} is not a valid address")
    if not isinstance(denom, str) or not _DENOM_RE.fullmatch(denom):
        raise ValueError(f"the offer's asset {denom!r} is not a denom")
    if not isinstance(invoice, str) or not invoice or len(invoice.encode()) > 256 or "\r" in invoice or "\n" in invoice:
        raise ValueError("the offer's invoice is missing or malformed")
    arbiters = extra.get("arbiters") or []
    if not isinstance(arbiters, list) or not 1 <= len(arbiters) <= MAX_ESCROW_ARBITERS:
        n = len(arbiters) if isinstance(arbiters, list) else 0
        raise ValueError(f"the offer names {n} arbiters; one or two are allowed")
    for a in arbiters:
        if not _valid_address(a):
            raise ValueError(f"the offer's arbiter {a!r} is not a valid address")
        if a == pay_to:
            raise ValueError("the offer names its own payee as arbiter")
    window, longest = extra.get("disputeWindowSeconds") or 0, extra.get("maxEscrowSeconds") or 0
    for n in (window, longest):
        if not isinstance(n, int) or isinstance(n, bool):
            raise ValueError("the offer's dispute window is missing or outside what an escrow can hold")
    if window < _ESCROW_MIN or longest <= window or longest > _ESCROW_MAX:
        raise ValueError("the offer's dispute window is missing or outside what an escrow can hold")
    on_expiry = extra.get("onExpiry") or ""
    if on_expiry not in ("release", "any", ""):
        raise ValueError(f"the offer's onExpiry {on_expiry!r} is neither release nor any")
    call_url, signed = extra.get("callUrl") or "", extra.get("signedOffer") or ""
    if not isinstance(call_url, str) or not isinstance(signed, str):
        raise ValueError("the offer's callUrl or signedOffer is malformed")
    answer = extra.get("answer")
    problem = promise_problem(answer)
    if problem:
        raise ValueError(f"the offer's {problem}")
    return EscrowOffer(pay_to, denom, invoice, int(raw), list(arbiters), window, longest, on_expiry == "any", call_url, signed, answer)


def escrow_offer_message(o: dict) -> bytes:
    """What a signed escrow offer's signature covers (o: the decoded extra.signedOffer). An offer with
    an answer promise signs one more line, "answer:" and the promise's hash; one without signs what
    it always did."""
    fields = [o["network"], o["payTo"], o["invoice"], ",".join(o["arbiters"]),
              o["disputeWindowSeconds"], o["maxEscrowSeconds"], o.get("callUrl") or "", o["at"]]
    if o.get("answer") is not None:
        fields.append("answer:" + promise_hash(o["answer"]))
    return _lines(_ESCROW_OFFER_DOMAIN, *fields)


def decode_escrow_offer(s: str) -> Optional[dict]:
    """A 402's extra.signedOffer value decoded, or None if it isn't base64 JSON."""
    return _decode_header(s)


def verify_escrow_offer(o: dict, keys=None) -> Optional[str]:
    """Why a signed escrow offer wasn't signed for its payee, or None if it was: by the key that signs
    for payTo, or by a key payTo delegated its receipts to (the same rule as receipts). keys as
    verify_receipt's: omitted, the key must hash to the payee's address."""
    try:
        arbiters = o.get("arbiters")
        if not o.get("payTo") or not o.get("invoice") or not isinstance(arbiters, list) or not 1 <= len(arbiters) <= MAX_ESCROW_ARBITERS:
            return "escrow offer: malformed"
        promise = promise_problem(o.get("answer"))
        if promise:
            return "escrow offer: " + promise
        if any(not isinstance(a, str) or not a or "," in a or "\n" in a for a in arbiters):
            return "escrow offer: malformed"
        # Every signed field is a line: one holding a line break could pass for the fields after it.
        for k in ("network", "payTo", "invoice"):
            if not isinstance(o.get(k), str) or "\n" in o[k]:
                return "escrow offer: malformed"
        if not isinstance(o.get("callUrl") or "", str) or "\n" in (o.get("callUrl") or ""):
            return "escrow offer: malformed"
        for k in ("disputeWindowSeconds", "maxEscrowSeconds", "at"):
            if not isinstance(o.get(k), int) or isinstance(o.get(k), bool):
                return "escrow offer: malformed"
        pub = _pub(o.get("signer"))
        if not pub:
            return "escrow offer: the signer isn't a base64 ML-DSA-44 public key"
        problem = signed_for_payee(o["payTo"], pub, o.get("delegation"), o["at"], keys)
        if problem:
            return "escrow offer: " + problem
        if not _sig_ok(pub, escrow_offer_message(o), o.get("signature")):
            return "escrow offer: bad signature"
    except (KeyError, TypeError, AttributeError):
        return "escrow offer: malformed"
    return None


def escrow_offer_matches(o: dict, network: str, plain: EscrowOffer) -> bool:
    """Whether o is the signed form of the plain offer on network: a buyer checks it before locking
    anything."""
    return (o.get("network") == network and o.get("payTo") == plain.pay_to and o.get("invoice") == plain.invoice
            and (o.get("callUrl") or "") == plain.call_url and o.get("disputeWindowSeconds") == plain.window_seconds
            and o.get("maxEscrowSeconds") == plain.max_seconds and o.get("arbiters") == plain.arbiters
            and same_promise(o.get("answer"), plain.answer))


def check_signed_offer(offer: EscrowOffer, network: str, keys=None) -> Optional[str]:
    """Why offer's signed form doesn't check out, or None if it does (or the seller signed none)."""
    if not offer.signed_offer:
        return None
    o = decode_escrow_offer(offer.signed_offer)
    if o is None:
        return "it is unreadable"
    problem = verify_escrow_offer(o, keys)
    if problem:
        return problem
    if not escrow_offer_matches(o, network, offer):
        return "it isn't the offer the server made"
    return None


def pick_arbiter(offer: EscrowOffer, chain_id: str, asked: str = "") -> str:
    """The arbiter a call's escrow names: the one the caller asked for if the seller accepts it, else
    the seller's first arbiter that this network's operators run. An arbiter only the seller vouches
    for is no protection, so it is never taken silently (PaymentError ARBITER_NOT_KNOWN)."""
    names = ", ".join(offer.arbiters)
    if asked:
        if asked in offer.arbiters:
            return asked
        raise PaymentError("PAYMENT_UNSUPPORTED", f"the service doesn't accept {asked} as arbiter; it accepts {names}. Nothing was paid")
    for a in offer.arbiters:
        if known_arbiter_of(chain_id, a):
            return a
    raise PaymentError("ARBITER_NOT_KNOWN", f"the service's arbiters ({names}) aren't ones this network's operators run, so a refund "
                                            "would depend on someone only the seller vouches for. Nothing was paid: pass escrow_arbiter "
                                            "to accept one of them, or pay without escrow")


# --- headers ---

def escrow_payment_header(network: str, invoice: str, escrow_id: int, tx_hash: str = "") -> str:
    """An aether-escrow X-PAYMENT header value (as Go's paywall.EncodeEscrowPayment)."""
    payload = {"invoice": invoice, "escrowId": int(escrow_id)}
    if tx_hash:
        payload["txHash"] = tx_hash
    return _header({"x402Version": 1, "scheme": SCHEME_ESCROW, "network": network, "payload": payload})


def call_read_message(network: str, pay_to: str, escrow_id: int, account: str, timestamp: int) -> bytes:
    """The exact bytes account signs to read the response stored for escrow_id at the service paid at pay_to."""
    return _lines(_CALL_READ_DOMAIN, network, pay_to, int(escrow_id), account, int(timestamp))


def _signed_by(key: Key, msg: bytes, timestamp: int) -> str:
    # Deterministic, as the Go signer: the same request signs to the same header.
    return _header({"account": key.address, "pubKey": base64.b64encode(key.public_key).decode(), "timestamp": int(timestamp),
                    "signature": base64.b64encode(key.sign(msg, deterministic=True)).decode()})


def call_auth_header(key: Key, network: str, pay_to: str, escrow_id: int, timestamp: int) -> str:
    """The X-AETHER-CALL-AUTH value: key's account asking to read the stored response of escrow_id's
    call. A seller gives it only to the call's payer or arbiter, within five minutes of timestamp."""
    return _signed_by(key, call_read_message(network, pay_to, escrow_id, key.address, timestamp), timestamp)


def call_claim_message(network: str, arbiter: str, escrow_id: int, account: str, claim: str, detail: str, timestamp: int) -> bytes:
    """What a claim's signature covers: the arbiter it is made to, the escrow, the claim and the hash
    of the buyer's own words. It shares nothing with call_read_message, so a signed read of the
    seller's record can't be passed to an arbiter as a claim."""
    return _lines(_CALL_CLAIM_DOMAIN, network, arbiter, int(escrow_id), account, claim, hash_hex(detail.encode()), int(timestamp))


def call_claim_header(key: Key, network: str, arbiter: str, escrow_id: int, claim: str, detail: str, timestamp: int) -> str:
    """A buyer's signed claim about a call, for the arbiter its escrow names (the request's "auth").
    claim is "nothing" or "bad"; detail at most 2000 bytes."""
    if claim not in (CLAIM_NOTHING, CLAIM_BAD):
        raise ValueError(f'claim {claim!r}: "{CLAIM_NOTHING}" (no response arrived) or "{CLAIM_BAD}" (it isn\'t what the service sells)')
    if len(detail.encode()) > MAX_CLAIM_DETAIL:
        raise ValueError(f"the claim's detail is {len(detail.encode())} bytes; at most {MAX_CLAIM_DETAIL}")
    return _signed_by(key, call_claim_message(network, arbiter, escrow_id, key.address, claim, detail, timestamp), timestamp)


def call_record_url(service_url: str, call_url: str, escrow_id: int) -> str:
    """Where the call paid by escrow_id is read, for a service reached at service_url whose offer or
    manifest names call_url ("" when it names none: the record is then at the service's origin).
    A call_url on another host than the service's raises ValueError: the record is the seller's word,
    and a signed read request must not be sent to wherever an offer points."""
    try:
        su = urllib.parse.urlsplit(service_url)
        host = su.netloc.rpartition("@")[2]
    except ValueError:
        su, host = None, ""
    if su is None or not host or su.scheme not in ("http", "https"):
        raise ValueError(f"{service_url!r} is not an http(s) URL")
    base = f"{su.scheme}://{host}{CALL_PATH_PREFIX}"
    if call_url:
        try:
            cu = urllib.parse.urlsplit(call_url)
            ok = (cu.scheme == su.scheme and cu.netloc.rpartition("@")[2] == host and not cu.query and not cu.fragment
                  and cu.path.endswith(CALL_PATH_PREFIX))
        except ValueError:
            ok = False
        if not ok:
            raise ValueError(f"the service's callUrl {call_url!r} is not under {su.scheme}://{host}")
        base = f"{cu.scheme}://{host}{cu.path}"
    return base + str(int(escrow_id))


# --- the receipt ---

def check_call_receipt(receipt: Optional[dict], *, network: str, escrow_id: int, payer: str, payee: str, terms: str = "",
                       invoice: str = "", keys=None) -> Optional[str]:
    """Why receipt isn't the seller's signed receipt for the call paid by this escrow, or None if it
    is: signed for the escrow's payee, naming this escrow, its payer and this network, and (given the
    invoice) a request the escrow's terms commit to. What it says was answered is the caller's to
    weigh. As Go's paywall.CheckCallReceipt; keys as verify_receipt's."""
    if receipt is None:
        return "receipt: none"
    problem = verify_receipt(receipt, keys)
    if problem:
        return problem
    for name, got, want in (("network", receipt["network"], network), ("payTo", receipt["payTo"], payee),
                            ("payer", receipt["payer"], payer), ("scheme", receipt["scheme"], SCHEME_ESCROW),
                            ("payment", receipt["payment"], str(int(escrow_id)))):
        if got != want:
            return f'receipt: {name} is "{got}", not "{want}"'
    if invoice and call_terms(invoice, receipt["method"], receipt["requestHash"]) != terms:
        return "receipt: it is for another request than the escrow's terms commit to"
    return None


# --- buying ---

def _refused(reason: str, message: str, escrow_id: int, tx_hash: str, arbiter: str) -> PaymentError:
    """A seller's refusal of a presented escrow, as agentmcp words it. The price is locked by now."""
    if reason == "invoice_already_redeemed":
        e = PaymentError("PAYMENT_ALREADY_REDEEMED", f"the server already answered for escrow {escrow_id} (probably an earlier call whose "
                         "reply was lost) and serves one response per escrow: get_escrowed_call reads the stored response", tx_hash)
    elif reason == ERR_ESCROW_NOT_OPEN:
        e = PaymentError("PAYMENT_PENDING", f"the server can't see escrow {escrow_id} as open: its node is behind, or the escrow is "
                         "settled already. If it is open, present it again (present_escrow_payment)", tx_hash)
    elif reason in (ERR_ESCROW_MISMATCH, "invoice_expired"):
        e = PaymentError("PAYMENT_REJECTED", f"the server won't serve escrow {escrow_id} ({reason}: {message}). The price is locked and "
                         "pays the seller at the deadline unless it is refunded: ask the seller to refund it, or dispute_call "
                         f"{escrow_id}: the arbiter ({arbiter}) refunds a call the seller signed no receipt for", tx_hash)
    else:
        e = PaymentError("PAYMENT_REJECTED", f"the server refused escrow {escrow_id} ({reason}): {message}", tx_hash)
    e.escrow_id = escrow_id
    return e


def present_escrow_payment(client, url: str, invoice: str, escrow_id: int, tx_hash: str = "", *, method: str = "GET",
                           body: bytes = b"", headers: Optional[dict] = None, arbiter: str = "", send=None,
                           allow_private: bool = False) -> FetchPaidResult:
    """Repeats a request with proof of the escrow that pays for it: after fetch_paid(escrow=True)
    returned payment_pending or raised with a tx_hash (the escrow's id is escrow_created_id(client,
    tx_hash)). method, body and headers as the first request's: the escrow's terms commit to them.
    One escrow buys one response."""
    if send is None:
        hdrs = dict(headers or {})
        if body and "Content-Type" not in hdrs:
            hdrs["Content-Type"] = "application/json"
        send = lambda p: _http(method.upper(), url, body, {**hdrs, "X-PAYMENT": p}, allow_private=allow_private)  # noqa: E731
    proof = escrow_payment_header(client.chain_id, invoice, escrow_id, tx_hash)
    attempt = 0
    while True:
        try:
            resp = _after_payment(tx_hash, lambda: send(proof))
        except PaymentError as e:
            e.escrow_id = escrow_id
            raise
        if resp.status != 402:
            return FetchPaidResult("paid", resp, SCHEME_ESCROW, tx_hash or None, invoice, escrow_id=escrow_id, arbiter=arbiter or None)
        try:
            pr = json.loads(resp.body)
        except ValueError:
            pr = {}
        pr = pr if isinstance(pr, dict) else {}
        reason = pr.get("error") or ""
        # The seller's node may not have the escrow's block yet: the same proof stays good.
        if reason == ERR_ESCROW_NOT_OPEN and attempt < _PROOF_RETRIES:
            attempt += 1
            time.sleep(_PROOF_RETRY_SECONDS)
            continue
        raise _refused(reason, pr.get("message", ""), escrow_id, tx_hash, arbiter)


def _fetch_escrow(client, key: Key, url: str, method: str, body: bytes, req: Optional[dict], asset, maximum: int, send,
                  escrow_arbiter: str, confirm_timeout: float, keys=None, clock=time.time, allow_unsigned: bool = False) -> FetchPaidResult:
    """fetch_paid's escrow path, from the 402's aether-escrow offer (req) on: nothing is locked until
    the offer, its price, its arbiter and its signed form all check out."""
    if not req:
        raise PaymentError("PAYMENT_UNSUPPORTED", f"the service doesn't offer escrowed calls ({SCHEME_ESCROW}) in {asset.symbol} on "
                                                  f"{client.chain_id}. Nothing was paid: call fetch_paid without escrow to pay it directly")
    try:
        offer = read_escrow_offer(req)
    except ValueError as e:
        raise PaymentError("PAYMENT_UNSUPPORTED", f"the service's escrow offer is unusable ({e}). Nothing was paid") from None
    if offer.price > maximum:
        raise PaymentError("PRICE_EXCEEDS_MAX", f"the server asks {format_amount(asset, offer.price)} ({offer.price}{asset.base_unit}); "
                                                f"max_amount is {format_amount(asset, maximum)}. Nothing was paid")
    arbiter = pick_arbiter(offer, client.chain_id, (escrow_arbiter or "").strip())
    # The seller's signed offer is its consent to the arbiter: one that doesn't check out would be
    # useless in a dispute, so it is refused before anything is locked. An offer with none at all is
    # refused too, unless the caller opts in: the arbiter rules on a "the answer is bad" claim only
    # where the seller agreed to it.
    if not offer.signed_offer and not allow_unsigned:
        raise PaymentError("ESCROW_OFFER_UNSIGNED", "the service's escrow offer isn't signed (no extra.signedOffer): nothing shows the "
                                                    "seller agreed to the arbiter, so a dispute may have nothing to rule on. Nothing was "
                                                    "paid: pay without escrow, or pass allow_unsigned_escrow to lock the price all the "
                                                    "same (for devnets)")
    problem = check_signed_offer(offer, client.chain_id, keys)
    if problem:
        raise PaymentError("PAYMENT_UNSUPPORTED", f"the service's signed escrow offer doesn't check out ({problem}). Nothing was paid")
    if key.address in (offer.pay_to, arbiter):
        raise PaymentError("PAYMENT_UNSUPPORTED", "this account is the offer's payee or arbiter: it can't also be the call's buyer. Nothing was paid")

    terms = call_terms(offer.invoice, method, hash_hex(body))
    expires_at = offer.expires_at(clock())
    msg = create_escrow_msg(key.address, offer.pay_to, offer.price, offer.denom, expires_at, "release", terms, arbiter)
    sent = client.sign_and_broadcast(key, [msg])
    if sent.status == "failed":
        raise PaymentError("TX_REJECTED", f"the escrow was rejected: {sent.log}", sent.hash)
    conf = client.wait_for_transaction(sent.hash, timeout=confirm_timeout)
    if conf.status == "failed":
        raise PaymentError("TX_FAILED", f"the escrow failed on chain: {conf.log}", sent.hash)
    base = dict(scheme=SCHEME_ESCROW, tx_hash=sent.hash, invoice=offer.invoice, arbiter=arbiter, dispute_until=expires_at,
                signed_offer=offer.signed_offer or None, **_amounts(asset, amount=offer.price))
    if conf.status == "pending":
        # Signed but not in a block yet: present_escrow_payment finishes it, without locking twice.
        return FetchPaidResult("payment_pending", **base)
    escrow_id = _after_payment(sent.hash, lambda: escrow_created_id(client, sent.hash))
    if escrow_id is None:
        return FetchPaidResult("payment_pending", **base)
    try:
        base["call_url"] = call_record_url(url, offer.call_url, escrow_id)
    except ValueError:
        pass  # a callUrl on another host: the record isn't read from wherever an offer points
    def present():
        return present_escrow_payment(client, url, offer.invoice, escrow_id, sent.hash, arbiter=arbiter, send=send)

    r = present()
    # An answer the seller's paywall withheld for breaking its promise uses up nothing: the escrow is
    # presented once more.
    response = present_again(r.response, lambda: present().response)
    parts = urllib.parse.urlsplit(url)
    return _note_promise(_with_receipt(
        FetchPaidResult(r.status, response, escrow_id=escrow_id, **base), network=client.chain_id,
        pay_to=offer.pay_to, payer=key.address, scheme=SCHEME_ESCROW, payment=str(escrow_id), amount=offer.price,
        denom=asset.denom, method=method, host=_signing_host(url), path=urllib.parse.unquote(parts.path or "/"),
        request_body=body))


# --- after the call ---

@dataclass
class CallEscrowSettled:
    status: str  # confirmed | pending (signed, not in a block yet: wait_for_transaction(tx_hash))
    tx_hash: str
    escrow_id: int


def _open_call_escrow(client, escrow_id: int):
    """The open escrow of a call; PaymentError if it is settled or isn't an escrowed call."""
    e = get_escrow(client, escrow_id)
    if e is None:
        o = None
        try:
            o = escrow_outcome(client, escrow_id)
        except Exception:  # noqa: BLE001
            pass
        how = "it is settled already, or never existed" if o is None else \
            f"it was {'released' if o.released else 'refunded'} by {o.by}"
        raise PaymentError("ESCROW_NOT_FOUND", f"escrow {escrow_id} isn't open: {how}")
    if not is_call_terms(e.terms):
        raise PaymentError("ESCROW_NOT_ALLOWED", f"escrow {escrow_id} isn't an escrowed call (its terms are {e.terms!r})")
    return e


def release_call_escrow(client, key: Key, escrow_id: int, *, confirm_timeout: float = 90) -> CallEscrowSettled:
    """Pays the seller of an escrowed call now, instead of at the deadline: the buyer's early release
    once the answer is good (optional). Refuses an escrow whose terms aren't a call's: a hire or
    another escrow is released with release_escrow_msg."""
    escrow_id = int(escrow_id)
    e = _open_call_escrow(client, escrow_id)
    if key.address not in (e.payer, e.arbiter):
        raise PaymentError("ESCROW_NOT_ALLOWED", f"only escrow {escrow_id}'s payer ({e.payer}) or arbiter releases it")
    sent = client.sign_and_broadcast(key, [release_escrow_msg(key.address, escrow_id)])
    if sent.status == "failed":
        raise PaymentError("TX_REJECTED", f"the release was rejected: {sent.log}", sent.hash)
    conf = client.wait_for_transaction(sent.hash, timeout=confirm_timeout)
    if conf.status == "failed":
        raise PaymentError("TX_FAILED", f"the release failed on chain: {conf.log}", sent.hash)
    return CallEscrowSettled(conf.status, sent.hash, escrow_id)


@dataclass
class EscrowedCall:
    """A seller's record of an escrowed call. Apart from the receipt's signature it is the seller's
    word; body is untrusted data from the server."""
    escrow_id: int
    url: str  # where the record was read
    call: Optional[dict] = None  # the record (None: the seller has none)
    receipt: Optional[ReceiptCheck] = None  # the seller's signed receipt, and whether it is this call's
    body: Optional[bytes] = None  # the stored response: only for the call's payer or arbiter
    body_matches_receipt: Optional[bool] = None  # whether it hashes to the receipt's responseHash: False is grounds for a refund
    message: str = ""


def get_escrowed_call(client, key: Optional[Key], url: str, escrow_id: int, *, call_url: str = "", keys=None,
                      allow_private: bool = False, clock=time.time) -> EscrowedCall:
    """Reads the seller's record of the call paid by escrow_id. url is the URL that was bought, or the
    record's own URL (FetchPaidResult.call_url); call_url is the offer's callUrl, if it named one.
    When key's account is the record's payer or arbiter, the read is repeated signed
    (X-AETHER-CALL-AUTH) for the stored response. Raises ValueError for a URL that isn't the
    service's, PaymentError for an answer that isn't a call record."""
    escrow_id = int(escrow_id)
    target = url.strip()
    if not target.endswith(CALL_PATH_PREFIX + str(escrow_id)):
        target = call_record_url(target, call_url, escrow_id)
    out = EscrowedCall(escrow_id, target)

    def read(auth: str = ""):
        resp = _http("GET", target, b"", {HEADER_CALL_AUTH: auth} if auth else {}, allow_private=allow_private)
        view = None
        if resp.status == 200 and len(resp.body) <= _MAX_RECORD and not resp.truncated:
            try:
                view = json.loads(resp.body)
            except ValueError:
                pass
        ok = isinstance(view, dict) and view.get("escrowId") == escrow_id
        return resp.status, view if ok else None

    status, view = read()
    if status == 404:
        out.message = (f"the service has no record of a call paid by escrow {escrow_id}: it never served it, or no longer keeps it. "
                       "An arbiter refunds an escrow the seller signed no receipt for")
        return out
    if view is None:
        raise PaymentError("HTTP_ERROR", f"{target} answered HTTP {status}, not a call record")
    # The signed read: only the call's payer or arbiter gets the response.
    if key is not None and key.address in (view.get("payer"), view.get("arbiter")) and isinstance(view.get("payTo"), str):
        try:
            _, signed = read(call_auth_header(key, client.chain_id, view["payTo"], escrow_id, int(clock())))
        except Exception:  # noqa: BLE001
            signed = None
        if signed is not None:
            view = signed
    response = view.pop("response", None)
    out.call = view
    header = view.get("receipt")
    if header:
        receipt = decode_receipt(header) if isinstance(header, str) else None
        if receipt is None:
            out.receipt = ReceiptCheck(None, False, "the receipt is unreadable")
        else:
            problem = check_call_receipt(receipt, network=client.chain_id, escrow_id=escrow_id, payer=view.get("payer"),
                                         payee=view.get("payTo"), terms=view.get("terms") or "", invoice=view.get("invoice") or "",
                                         keys=keys)
            out.receipt = ReceiptCheck(receipt, problem is None, problem)
    if response is not None:
        try:
            out.body = base64.b64decode(response, validate=True)
        except (ValueError, TypeError):
            raise PaymentError("HTTP_ERROR", "the stored response isn't base64") from None
        if out.receipt is not None and out.receipt.receipt is not None:
            out.body_matches_receipt = hash_hex(out.body) == out.receipt.receipt.get("responseHash")
    elif view.get("responseStored"):
        out.message = "the service keeps the response and gives it only to the call's payer or arbiter; this key is neither"
    else:
        out.message = "the service no longer keeps this call's response (its escrow is settled), or never stored it"
    return out


def dispute_request(key: Key, network: str, arbiter: str, escrow_id: int, *, claim: str = "", detail: str = "",
                    receipt: str = "", offer: str = "", method: str = "", request_hash: str = "", request: str = "",
                    timestamp: Optional[int] = None) -> dict:
    """The body of a ruling request to an escrowed call's arbiter. Only escrowId is required: receipt
    is the buyer's X-PAYMENT-RECEIPT header, offer the 402's signed offer, method and request_hash
    (or request, the body itself) tie the offer to the escrow where there is no receipt. With a claim
    ("nothing" or "bad", detail up to 2000 bytes) the buyer's signature over it goes in auth; without
    one the arbiter rules only on the record."""
    if claim and claim not in (CLAIM_NOTHING, CLAIM_BAD):
        raise ValueError(f'claim is "{CLAIM_NOTHING}", "{CLAIM_BAD}" or left out')
    if detail and not claim:
        raise ValueError("detail goes with a claim")
    body = {"escrowId": int(escrow_id)}
    for k, v in (("receipt", receipt), ("offer", offer), ("method", method), ("requestHash", request_hash), ("request", request)):
        if v:
            body[k] = v
    if claim:
        body["claim"] = claim
        body["auth"] = call_claim_header(key, network, arbiter, escrow_id, claim, detail, int(time.time()) if timestamp is None else timestamp)
        if detail:
            body["detail"] = detail
    return body


@dataclass
class DisputeResult:
    escrow_id: int
    arbiter: str
    status: int  # the arbiter's HTTP status: 200 or 202 a ruling (or, check_only, how it would rule), anything else why not
    body: bytes  # the ruling or the refusal: untrusted data
    paid: Optional[FetchPaidResult] = None  # the paid request (None for check_only)


def dispute_call(client, key: Key, escrow_id: int, *, max_amount: str = "", claim: str = "", detail: str = "",
                 arbiter_url: str = "", receipt: str = "", offer: str = "", method: str = "", request_hash: str = "",
                 request: str = "", check_only: bool = False, confirm_timeout: float = 150,
                 allow_private: bool = False) -> DisputeResult:
    """Asks an escrowed call's arbiter for a ruling, before the escrow's deadline. The buyer's to do:
    key must be the escrow's payer. arbiter_url may be left out for an arbiter this network's
    operators run. The ruling is paid for like any paid API (max_amount, with its unit: the
    arbiter's fee is its own and can be more than the call cost); check_only asks <arbiter_url>/check,
    free, how it would rule and pays nothing. A claim's signature is good for five minutes."""
    from .paywall import fetch_paid
    escrow_id = int(escrow_id)
    if not check_only and not max_amount:
        raise ValueError("max_amount is required: the most to pay the arbiter for the ruling")
    e = _open_call_escrow(client, escrow_id)
    if not e.arbiter:
        raise PaymentError("ESCROW_NOT_ALLOWED", f"escrow {escrow_id} names no arbiter")
    if key.address != e.payer:
        raise PaymentError("ESCROW_NOT_ALLOWED", f"a call is its buyer's to dispute: escrow {escrow_id}'s payer is {e.payer}, and this key is {key.address}")
    target = (arbiter_url or "").strip().rstrip("/")
    if not target:
        known = known_arbiter_of(client.chain_id, e.arbiter)
        if not known:
            raise ValueError(f"arbiter_url is required: escrow {escrow_id}'s arbiter ({e.arbiter}) isn't one this network's operators "
                             "run, so where it takes requests isn't known")
        target = known["url"].rstrip("/")
    payload = json.dumps(dispute_request(key, client.chain_id, e.arbiter, escrow_id, claim=claim, detail=detail, receipt=receipt,
                                         offer=offer, method=method, request_hash=request_hash, request=request),
                         separators=(",", ":"), sort_keys=True).encode()
    if check_only:
        resp = _http("POST", target + "/check", payload, {"Content-Type": "application/json"}, allow_private=allow_private)
        return DisputeResult(escrow_id, e.arbiter, resp.status, resp.body)
    paid = fetch_paid(client, key, target, max_amount=max_amount, method="POST", body=payload, confirm_timeout=confirm_timeout,
                      allow_private=allow_private)
    resp = paid.response
    return DisputeResult(escrow_id, e.arbiter, resp.status if resp else 0, resp.body if resp else b"", paid)


def receipt_of(result: FetchPaidResult) -> str:
    """The X-PAYMENT-RECEIPT header of a paid response, byte for byte ("" if it carried none): what a
    buyer keeps of a call for dispute_call's receipt."""
    return (result.response and _get_header(result.response.headers, RECEIPT_HEADER)) or ""
