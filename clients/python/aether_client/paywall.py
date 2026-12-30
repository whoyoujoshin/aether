"""Buying from paid APIs (x402 wire format; package paywall on the Go side).

aether-memo: pay the quoted invoice (memo = invoice), wait for the block,
repeat the request with proof. aether-prepaid (bots): deposit once, then sign
each request with the account's key; the seller deducts the price instantly.
aether-pull (bots): grant the seller a capped, expiring allowance on chain,
then sign each request; the seller collects what's owed from your account in
batches, so nothing is deposited with it.
aether-escrow (escrow_call): the price of one call is locked in an escrow an
arbiter can refund until the seller's dispute window ends.
Response bodies come from the seller: untrusted.
"""

import base64
import hashlib
import json
import os
import time
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass
from typing import Optional

from .amount import DENOM, Asset, format_amount, parse_uaeth
from .client import AetherClient
from .tx import grant_send_msg
from .keys import Key
from .promise import is_promise_broken
from .receipt import RECEIPT_HEADER, ReceiptCheck, check_receipt, decode_receipt
from .retrieve import NotKept, paid_record_url, purchase_id, retrieve_paid
from .safe_http import NoRedirect, PrivateAddressError, build_opener

SCHEME_MEMO = "aether-memo"
SCHEME_PREPAID = "aether-prepaid"
SCHEME_PULL = "aether-pull"
SCHEME_ESCROW = "aether-escrow"
DEPOSIT_MEMO_PREFIX = "prepaid:"


def deposit_memo(service: str, account: str) -> str:
    """The memo of an aether-prepaid deposit crediting account at service:
    "prepaid:<service>:<account>". It names the service, since several paywalls
    with their own ledgers may share a payee (GHSA-xm9h-23fw-7c6c)."""
    return f"{DEPOSIT_MEMO_PREFIX}{service}:{account}"


def service_slug(name: str) -> str:
    """A display name as a prepaid service name, as Go's paywall.ServiceSlug
    ("Aether block clock" -> "aether-block-clock")."""
    out, dash = [], False
    for c in name.lower():
        if not (("a" <= c <= "z") or ("0" <= c <= "9") or c in "._"):
            dash = bool(out)
            continue
        if dash:
            out.append("-")
            dash = False
        out.append(c)
    s = "".join(out)
    return s[:64].rstrip("-") if len(s) > 64 else s


def _deposit_memo_from(req: dict, account: str) -> str:
    """The deposit memo a seller's 402 asks for, filled in for account;
    "prepaid:" + account from a seller that names none."""
    t = req.get("extra", {}).get("depositMemo") or ""
    if not t:
        return DEPOSIT_MEMO_PREFIX + account
    if not t.startswith(DEPOSIT_MEMO_PREFIX) or not t.endswith("<address>") or t.count("<address>") != 1:
        raise PaymentError("PAYMENT_UNSUPPORTED", f"the server's depositMemo {t!r} isn't \"prepaid:...<address>\". Nothing was paid")
    memo = t[:-len("<address>")] + account
    if len(memo) > 256:
        raise PaymentError("PAYMENT_UNSUPPORTED", "the server's depositMemo is too long for a memo. Nothing was paid")
    return memo


def memo_for(invoice: str) -> str:
    """The memo an aether-memo payment of invoice carries: its SHA-256,
    lowercase hex. The invoice itself never goes on chain, where anyone could
    present it first (GHSA-pvjr-prhw-f4xf)."""
    return hashlib.sha256(invoice.encode()).hexdigest()
PULL_GRANT_SECONDS = 7 * 86_400  # how long an allowance fetch_paid grants lasts
_SIGNING_DOMAIN = "aether-prepaid-request/v1\n"
_PULL_SIGNING_DOMAIN = "aether-pull-request/v1\n"


def _message(domain, network, pay_to, host, method, path, body, max_price, timestamp, request_id, deposit_tx) -> bytes:
    lines = [network, pay_to, host, method, path, hashlib.sha256(body).hexdigest(), str(max_price), str(timestamp), request_id, deposit_tx]
    return (domain + "".join(line + "\n" for line in lines)).encode()


def signing_message(*, network, pay_to, host, method, path, body: bytes, max_price: int, timestamp: int,
                    request_id: str, deposit_tx: str = "") -> bytes:
    """The exact bytes an aether-prepaid request signs (matches the Go seller)."""
    return _message(_SIGNING_DOMAIN, network, pay_to, host, method, path, body, max_price, timestamp, request_id, deposit_tx)


def pull_signing_message(*, network, pay_to, host, method, path, body: bytes, max_price: int, timestamp: int,
                         request_id: str, deposit_tx: str = "") -> bytes:
    """The exact bytes an aether-pull request signs: the same fields, no deposit, under its own domain."""
    return _message(_PULL_SIGNING_DOMAIN, network, pay_to, host, method, path, body, max_price, timestamp, request_id, "")


def _header(v) -> str:
    return base64.b64encode(json.dumps(v, separators=(",", ":")).encode()).decode()


def memo_payment_header(network: str, invoice: str, tx_hash: str) -> str:
    return _header({"x402Version": 1, "scheme": SCHEME_MEMO, "network": network, "payload": {"invoice": invoice, "txHash": tx_hash}})


def prepaid_payment_header(key: Key, **fields) -> str:
    sig = key.sign(signing_message(**fields))
    payload = {"account": key.address, "pubKey": base64.b64encode(key.public_key).decode(), "timestamp": fields["timestamp"],
               "requestId": fields["request_id"], "maxPrice": str(fields["max_price"]), "signature": base64.b64encode(sig).decode()}
    if fields.get("deposit_tx"):
        payload["depositTx"] = fields["deposit_tx"]
    return _header({"x402Version": 1, "scheme": SCHEME_PREPAID, "network": fields["network"], "payload": payload})


def pull_payment_header(key: Key, **fields) -> str:
    sig = key.sign(pull_signing_message(**fields))
    payload = {"account": key.address, "pubKey": base64.b64encode(key.public_key).decode(), "timestamp": fields["timestamp"],
               "requestId": fields["request_id"], "maxPrice": str(fields["max_price"]), "signature": base64.b64encode(sig).decode()}
    return _header({"x402Version": 1, "scheme": SCHEME_PULL, "network": fields["network"], "payload": payload})


class PaymentError(Exception):
    def __init__(self, code: str, message: str, tx_hash: Optional[str] = None):
        super().__init__(message)
        self.code, self.tx_hash = code, tx_hash


@dataclass
class HttpResponse:
    status: int
    headers: dict
    body: bytes
    truncated: bool = False


@dataclass
class FetchPaidResult:
    status: str  # ok | paid | payment_pending
    response: Optional[HttpResponse] = None
    scheme: Optional[str] = None
    tx_hash: Optional[str] = None  # memo payment, or a prepaid deposit
    invoice: Optional[str] = None
    amount_uaeth: Optional[int] = None
    balance_uaeth: Optional[int] = None  # prepaid: left with the seller
    receipt: Optional[ReceiptCheck] = None  # the seller's signed receipt, if it gives them, and whether it matches
    owed_uaeth: Optional[int] = None  # pull: owed to the seller, not yet collected
    allowance_uaeth: Optional[int] = None  # pull: what the allowance still covers beyond that (None if unlimited)
    grant_tx_hash: Optional[str] = None  # pull: an allowance granted by this call
    # The asset paid in; amount, balance, owed and allowance are in its base units. The *_uaeth
    # fields above are the same amounts, set only when the asset is AETH.
    asset: Optional[Asset] = None
    amount: Optional[int] = None
    balance: Optional[int] = None
    owed: Optional[int] = None
    allowance: Optional[int] = None
    # An escrowed call (aether-escrow): tx_hash created the escrow, which pays the seller at
    # dispute_until (unix seconds) unless arbiter refunds it first. call_url is the seller's record
    # of the call; signed_offer its signed consent to the arbiter, kept for a dispute.
    escrow_id: Optional[int] = None
    arbiter: Optional[str] = None
    dispute_until: Optional[int] = None
    call_url: Optional[str] = None
    signed_offer: Optional[str] = None
    # The seller had already answered this payment (an earlier reply was lost): response is that
    # answer, read again from the copy the seller keeps for its buyer (aether_client.retrieve).
    retrieved: bool = False
    # Set when response is the seller's 502 promise_broken, twice: its answer broke the promise in its
    # signed offer (this is why: "stale", "empty", ...), so its paywall served neither. Nothing was
    # delivered and the payment is not used up: present it again later (present_payment, or
    # present_escrow_payment) without paying again.
    promise_broken: Optional[str] = None


PROMISE_RETRY_SECONDS = 2.0  # the wait before presenting a payment once more after a promise_broken answer


def present_again(resp: "HttpResponse", again, wait: Optional[float] = None) -> "HttpResponse":
    """The one free retry: resp is what the seller answered to a payment. If its paywall withheld an
    answer that broke the seller's signed promise (a 502 promise_broken, which uses up nothing),
    again() presents the same proof once more, and that answer is returned if it is one."""
    if is_promise_broken(resp.status, resp.body) is None:
        return resp
    time.sleep(PROMISE_RETRY_SECONDS if wait is None else wait)
    try:
        nxt = again()
    except Exception:  # noqa: BLE001 - the first answer stands
        return resp
    return resp if nxt.status == 402 else nxt


def _note_promise(r: "FetchPaidResult") -> "FetchPaidResult":
    """Marks a result whose response is still a promise_broken answer."""
    if r.response is not None:
        r.promise_broken = is_promise_broken(r.response.status, r.response.body)
    return r


def retrieve_kept(client: AetherClient, key: Key, url: str, refusal, pay_to: str, scheme: str, payment: str,
                  allow_private: bool = False) -> Optional["HttpResponse"]:
    """Reads again, from the seller's kept copy, the response a payment already bought: for a refusal
    that says the payment was redeemed (the first reply was lost on the way). refusal is that 402's
    decoded body. The request is signed with key; the seller gives the response to its payer only.
    None if the seller keeps none, or it can't be read."""
    accepts = refusal.get("accepts") if isinstance(refusal, dict) else None
    where = None
    for a in accepts if isinstance(accepts, list) else []:
        extra = a.get("extra") if isinstance(a, dict) else None
        if isinstance(extra, dict) and a.get("payTo") == pay_to and isinstance(extra.get("retrievePath"), str) and extra["retrievePath"]:
            where = extra
            break
    if where is None:
        return None
    purchase = purchase_id(client.chain_id, pay_to, scheme, key.address, payment)
    try:
        named = where.get("retrieveUrl")
        target = paid_record_url(url, named if isinstance(named, str) else "", purchase)
        got = retrieve_paid(target, key, client.chain_id, pay_to, purchase, allow_private=allow_private)
    except (NotKept, ValueError, OSError, PaymentError):
        return None
    headers = {}
    if got.content_type:
        headers["Content-Type"] = got.content_type
    if got.receipt:
        headers[RECEIPT_HEADER] = got.receipt
    return HttpResponse(got.status, headers, got.body)


def _amounts(asset: Asset, **amounts) -> dict:
    """A result's amounts in asset, with the uaeth-named copies for AETH."""
    out = {"asset": asset}
    for k, v in amounts.items():
        if v is None:
            continue
        out[k] = v
        if asset.denom == DENOM:
            out[f"{k}_uaeth"] = v
    return out


_NoRedirect = NoRedirect  # a redirect would send the payment proof elsewhere

# Neither follows redirects. The default refuses internal addresses on the
# address actually dialed (aether_client.safe_http); allow_private dials anything.
_openers = {False: build_opener(False), True: build_opener(True)}


_MAX_RESPONSE = 10 << 20


def _http(method: str, url: str, body: bytes, headers: dict, timeout: float = 30, allow_private: bool = False) -> HttpResponse:
    """One request, no redirects. Unless allow_private, only public addresses
    are dialed: an internal one raises PaymentError PRIVATE_ADDRESS."""
    if urllib.parse.urlsplit(url).scheme not in ("http", "https"):
        raise PaymentError("INVALID_ARGUMENT", f"{url!r} is not an http(s) URL")
    req = urllib.request.Request(url, data=body or None, method=method, headers=headers)
    try:
        with _openers[bool(allow_private)].open(req, timeout=timeout) as r:
            status, hdrs, data = r.status, dict(r.headers), r.read(_MAX_RESPONSE + 1)
    except urllib.error.HTTPError as e:
        status, hdrs, data = e.code, dict(e.headers), e.read(_MAX_RESPONSE + 1)
    except urllib.error.URLError as e:
        if isinstance(e.reason, PrivateAddressError):
            raise PaymentError(PrivateAddressError.code, f"{e.reason} ({urllib.parse.urlsplit(url).hostname}); "
                                                         "allow_private=True permits it, for local devnets") from None
        raise
    truncated = len(data) > _MAX_RESPONSE
    return HttpResponse(status, hdrs, data[:_MAX_RESPONSE], truncated)


def _get_header(headers: dict, name: str) -> Optional[str]:
    for k, v in headers.items():
        if k.lower() == name.lower():
            return v
    return None


def _with_receipt(r: "FetchPaidResult", **want) -> "FetchPaidResult":
    """Checks a paid response's receipt against the purchase."""
    header = r.response and _get_header(r.response.headers, RECEIPT_HEADER)
    if not header:
        return r
    receipt = decode_receipt(header)
    if receipt is None:
        r.receipt = ReceiptCheck(None, False, "the receipt is unreadable")
        return r
    body = None if r.response.truncated else r.response.body
    problem = check_receipt(receipt, status=r.response.status, response_body=body, **want)
    r.receipt = ReceiptCheck(receipt, problem is None, problem)
    return r


def _after_payment(tx_hash: str, request):
    """Runs a request made after a payment, deposit or allowance went out: a
    failure keeps the tx hash, so the caller knows money moved."""
    try:
        return request()
    except PaymentError as e:
        if e.tx_hash:
            raise
        raise PaymentError(e.code, str(e), tx_hash) from e
    except Exception as e:  # noqa: BLE001
        raise PaymentError("REQUEST_FAILED", f"paid, but the request failed: {e}", tx_hash) from e


def _signing_host(url: str) -> str:
    # urllib sends the URL's host[:port] as written; the seller verifies against it.
    return urllib.parse.urlsplit(url).netloc


def fetch_paid(client: AetherClient, key: Key, url: str, *, max_amount: str, prepay: Optional[str] = None,
               pull_allowance: Optional[str] = None, method: str = "GET", body: bytes = b"", headers: Optional[dict] = None,
               request_id: Optional[str] = None, confirm_timeout: float = 150, allow_private: bool = False,
               escrow: bool = False, escrow_arbiter: str = "", keys=None, allow_unsigned_escrow: bool = False) -> FetchPaidResult:
    """Requests url; if it answers 402 with an Aether payment option, pays and
    returns the response. If this returns payment_pending (or raises with a
    tx_hash), the payment was made: finish with present_payment, don't pay again.

    max_amount is in the asset the service charges: "0.05 AETH", or "0.10 USDC"
    with a client that has a usdc_channel. A higher quote, or one in another
    asset, is refused unpaid. prepay and pull_allowance are in the same asset.

    pull_allowance ("1 AETH"), preferred over prepay: if the seller offers
    aether-pull, grant it an on-chain allowance of this much (payable only to
    it, for 7 days, revocable) when it has none or it runs low, then pay each
    request instantly by signature. The seller collects what you owe later.

    escrow=True pays through an escrowed call, if the service offers aether-escrow:
    the price is locked in an escrow instead of sent, the seller is paid when its
    dispute window ends, and until then the arbiter can refund it (dispute_call).
    escrow_arbiter names the arbiter, one of those the service accepts; left out,
    the service's arbiter that this network's operators run, and a service that
    accepts only others is refused (ARBITER_NOT_KNOWN). The result carries
    escrow_id, arbiter, dispute_until, call_url and signed_offer. keys (an object
    with account_pub_key, e.g. the client) checks the seller's signed offer by the
    key stored on chain; omitted, by the key its address hashes from.

    url may come from anyone (a model, a listing), so by default only public
    addresses are dialed: loopback, private, link-local (cloud metadata), CGNAT
    and other internal addresses are refused with PaymentError PRIVATE_ADDRESS,
    checked on the address actually connected to. allow_private=True dials
    anything, for local devnets. Redirects are never followed."""
    asset, maximum = client.assets.parse(max_amount)

    def same(field: str, s: str) -> int:
        a, v = client.assets.parse(s)
        if a.denom != asset.denom:
            raise PaymentError("ASSET_MISMATCH", f"{field} is in {a.symbol} but max_amount is in {asset.symbol}: give both in the asset the service charges")
        return v

    if escrow and (prepay or pull_allowance):
        raise PaymentError("INVALID_ARGUMENT", "escrow pays one call at a time: leave out prepay and pull_allowance")
    allowance = same("pull_allowance", pull_allowance) if pull_allowance else None
    deposit = same("prepay", prepay) if prepay else None
    method = method.upper()
    hdrs = dict(headers or {})
    if body and "Content-Type" not in hdrs:
        hdrs["Content-Type"] = "application/json"

    def send(payment: Optional[str] = None) -> HttpResponse:
        h = dict(hdrs)
        if payment:
            h["X-PAYMENT"] = payment
        return _http(method, url, body, h, allow_private=allow_private)

    first = send()
    if first.status != 402:
        return FetchPaidResult("ok", first)
    quote = json.loads(first.body)

    def pick(scheme, denom=asset.denom):
        # Only an offer in max_amount's asset is taken (denom None: any asset).
        for a in quote.get("accepts", []):
            if a.get("scheme") == scheme and a.get("network") == client.chain_id and (denom is None or a.get("asset") == denom):
                return a
        return None

    if escrow:
        from .escrow_call import _fetch_escrow  # it imports this module
        return _fetch_escrow(client, key, url, method, body, pick(SCHEME_ESCROW), asset, maximum, send, escrow_arbiter,
                             confirm_timeout, keys, allow_unsigned=allow_unsigned_escrow)
    pull = pick(SCHEME_PULL)
    if allowance is not None and pull:
        return _fetch_pull(client, key, url, method, body, pull, asset, maximum, allowance, send, request_id, confirm_timeout)
    prepaid = pick(SCHEME_PREPAID)
    if deposit is not None and prepaid:
        return _fetch_prepaid(client, key, url, method, body, prepaid, asset, maximum, deposit, send, request_id, confirm_timeout)

    memo = pick(SCHEME_MEMO)
    if not memo or not memo.get("extra", {}).get("invoice"):
        other = pick(SCHEME_MEMO, None)
        known = other and client.assets.by_denom(other.get("asset", ""))
        if known and str(other.get("maxAmountRequired", "")).isdigit():
            raise PaymentError("ASSET_MISMATCH", f"the server charges {format_amount(known, int(other['maxAmountRequired']))}; max_amount is in "
                                                 f"{asset.symbol}. Nothing was paid: give max_amount in {known.symbol}")
        if other:
            raise PaymentError("PAYMENT_UNSUPPORTED", f"the server charges in {other.get('asset')}, an asset this client doesn't know. Nothing was paid")
        raise PaymentError("PAYMENT_UNSUPPORTED", f"the server doesn't accept {SCHEME_MEMO} payments on {client.chain_id}")
    price = parse_uaeth(memo["maxAmountRequired"])
    if price > maximum:
        raise PaymentError("PRICE_EXCEEDS_MAX", f"the server asks {format_amount(asset, price)}; max_amount is {format_amount(asset, maximum)}. Nothing was paid")
    invoice = memo["extra"]["invoice"]
    # A server that names a memo wants the invoice's hash on chain; one that
    # doesn't predates that and wants the invoice itself.
    tx_memo = memo["extra"].get("memo")
    if tx_memo is None:
        tx_memo = invoice
    elif tx_memo != memo_for(invoice):
        raise PaymentError("PAYMENT_UNSUPPORTED", "the server's memo isn't its invoice's SHA-256. Nothing was paid")
    sent = client.send(key, memo["payTo"], f"{price}{asset.base_unit}", memo=tx_memo)
    if sent.status == "failed":
        raise PaymentError("TX_REJECTED", f"the payment was rejected: {sent.log}", sent.hash)
    conf = client.wait_for_transaction(sent.hash, timeout=confirm_timeout)
    if conf.status == "failed":
        raise PaymentError("TX_FAILED", f"the payment failed on chain: {conf.log}", sent.hash)
    base = dict(scheme=SCHEME_MEMO, tx_hash=sent.hash, invoice=invoice, **_amounts(asset, amount=price))
    if conf.status == "pending":
        return FetchPaidResult("payment_pending", **base)
    r = present_payment(client, url, invoice, sent.hash, send=send, allow_private=allow_private, key=key, pay_to=memo["payTo"])
    parts = urllib.parse.urlsplit(url)
    return _note_promise(_with_receipt(
        FetchPaidResult(r.status, r.response, retrieved=r.retrieved, **base), network=client.chain_id, pay_to=memo["payTo"],
        payer=key.address, scheme=SCHEME_MEMO, payment=sent.hash, amount=price, denom=asset.denom, method=method,
        host=_signing_host(url), path=urllib.parse.unquote(parts.path or "/"), request_body=body))


def present_payment(client: AetherClient, url: str, invoice: str, tx_hash: str, send=None,
                    allow_private: bool = False, key: Optional[Key] = None, pay_to: str = "",
                    promise_retry: Optional[float] = None) -> FetchPaidResult:
    """Repeats a request with proof of an aether-memo payment (e.g. after payment_pending).
    allow_private as fetch_paid's.

    With key and pay_to (the account that paid, and whom): if the seller says the payment was already
    redeemed (an earlier reply was lost) and it keeps paid responses, that response is read again
    from the seller's kept copy, by a request signed with the key, and returned with retrieved set.
    An answer the seller's paywall withheld for breaking its promise (502 promise_broken) is asked
    for once more."""
    send = send or (lambda p: _http("GET", url, b"", {"X-PAYMENT": p}, allow_private=allow_private))
    proof = memo_payment_header(client.chain_id, invoice, tx_hash)
    for attempt in range(5):
        resp = _after_payment(tx_hash, lambda: send(proof))
        if resp.status != 402:
            return _note_promise(FetchPaidResult("paid", present_again(resp, lambda: send(proof), promise_retry)))
        pr = json.loads(resp.body)
        if pr.get("error") == "payment_not_confirmed" and attempt < 4:
            time.sleep(3)
            continue
        if pr.get("error") == "invoice_already_redeemed" and key is not None and pay_to:
            # The reply to an earlier try was lost. A seller that keeps paid responses gives it again
            # to the account that paid.
            kept = retrieve_kept(client, key, url, pr, pay_to, SCHEME_MEMO, tx_hash, allow_private=allow_private)
            if kept is not None:
                return FetchPaidResult("paid", kept, retrieved=True)
        code = "PAYMENT_ALREADY_REDEEMED" if pr.get("error") == "invoice_already_redeemed" else "PAYMENT_REJECTED"
        raise PaymentError(code, f"the server refused the payment ({pr.get('error')}): {pr.get('message', '')}", tx_hash)


def _fetch_prepaid(client, key, url, method, body, req, asset, maximum, prepay, send, request_id, confirm_timeout):
    price = parse_uaeth(req["maxAmountRequired"])
    if price > maximum:
        raise PaymentError("PRICE_EXCEEDS_MAX", f"the server asks {format_amount(asset, price)} per request; max_amount is {format_amount(asset, maximum)}. Nothing was paid")
    min_dep = req.get("extra", {}).get("minDeposit")
    if min_dep and prepay < parse_uaeth(min_dep):
        raise PaymentError("PAYMENT_UNSUPPORTED", f"the minimum deposit is {format_amount(asset, parse_uaeth(min_dep))}")
    parts = urllib.parse.urlsplit(url)
    request_id = request_id or os.urandom(16).hex()

    def attempt(deposit_tx=""):
        return send(prepaid_payment_header(
            key, network=client.chain_id, pay_to=req["payTo"], host=_signing_host(url), method=method,
            path=urllib.parse.unquote(parts.path or "/"), body=body, max_price=price, timestamp=int(time.time()),
            request_id=request_id, deposit_tx=deposit_tx))

    def done(resp, deposit_tx=None):
        balance = None
        s = resp.headers.get("X-Payment-Response") or resp.headers.get("X-PAYMENT-RESPONSE")
        if s:
            balance = int(json.loads(base64.b64decode(s)).get("balance") or 0)
        return _with_receipt(FetchPaidResult("paid", resp, SCHEME_PREPAID, deposit_tx, **_amounts(asset, amount=price, balance=balance)),
                             network=client.chain_id, pay_to=req["payTo"], payer=key.address, scheme=SCHEME_PREPAID,
                             payment=request_id, amount=price, denom=asset.denom, method=method, host=_signing_host(url),
                             path=urllib.parse.unquote(parts.path or "/"), request_body=body)

    resp = attempt()
    if resp.status != 402:
        return done(resp)
    pr = json.loads(resp.body)
    if pr.get("error") != "insufficient_balance":
        code = "PAYMENT_ALREADY_REDEEMED" if pr.get("error") == "invoice_already_redeemed" else "PAYMENT_REJECTED"
        raise PaymentError(code, f"{pr.get('error')}: {pr.get('message', '')}")
    dep = client.send(key, req["payTo"], f"{prepay}{asset.base_unit}", memo=_deposit_memo_from(req, key.address))
    if dep.status == "failed":
        raise PaymentError("TX_REJECTED", f"the deposit was rejected: {dep.log}", dep.hash)
    conf = client.wait_for_transaction(dep.hash, timeout=confirm_timeout)
    if conf.status == "failed":
        raise PaymentError("TX_FAILED", f"the deposit failed on chain: {conf.log}", dep.hash)
    if conf.status == "pending":
        return FetchPaidResult("payment_pending", scheme=SCHEME_PREPAID, tx_hash=dep.hash, **_amounts(asset, amount=prepay))
    for i in range(5):
        resp = _after_payment(dep.hash, lambda: attempt(dep.hash))
        if resp.status != 402:
            return done(resp, dep.hash)
        pr = json.loads(resp.body)
        if pr.get("error") == "payment_not_confirmed" and i < 4:
            time.sleep(3)
            continue
        raise PaymentError("PAYMENT_REJECTED", f"{pr.get('error')}: {pr.get('message', '')}", dep.hash)


_PULL_GRANT_ERRORS = {"no_grant", "grant_too_low", "pull_unpaid"}


def _fetch_pull(client, key, url, method, body, req, asset, maximum, allowance, send, request_id, confirm_timeout):
    price = parse_uaeth(req["maxAmountRequired"])
    if price > maximum:
        raise PaymentError("PRICE_EXCEEDS_MAX", f"the server asks {format_amount(asset, price)} per request; max_amount is {format_amount(asset, maximum)}. Nothing was paid")
    grantee = req.get("extra", {}).get("grantee")
    if not grantee:
        raise PaymentError("PAYMENT_UNSUPPORTED", "the server's aether-pull offer names no grantee")
    if allowance < price:
        raise PaymentError("INVALID_ARGUMENT", f"pull_allowance {format_amount(asset, allowance)} doesn't cover one request ({format_amount(asset, price)})")
    parts = urllib.parse.urlsplit(url)
    path = urllib.parse.unquote(parts.path or "/")
    request_id = request_id or os.urandom(16).hex()
    grant_tx = None

    def attempt():
        return send(pull_payment_header(key, network=client.chain_id, pay_to=req["payTo"], host=_signing_host(url), method=method,
                                        path=path, body=body, max_price=price, timestamp=int(time.time()), request_id=request_id))

    def done(resp):
        s = resp.headers.get("X-Payment-Response") or resp.headers.get("X-PAYMENT-RESPONSE")
        settle = json.loads(base64.b64decode(s)) if s else {}
        r = FetchPaidResult("paid", resp, SCHEME_PULL, grant_tx_hash=grant_tx,
                            **_amounts(asset, amount=price, owed=int(settle["owed"]) if settle.get("owed") else None,
                                       allowance=int(settle["allowance"]) if settle.get("allowance") else None))
        return _with_receipt(r, network=client.chain_id, pay_to=req["payTo"], payer=key.address, scheme=SCHEME_PULL,
                             payment=request_id, amount=price, denom=asset.denom, method=method, host=_signing_host(url), path=path, request_body=body)

    resp = attempt()
    if resp.status != 402:
        return done(resp)
    pr = json.loads(resp.body)
    if pr.get("error") not in _PULL_GRANT_ERRORS:
        code = "PAYMENT_ALREADY_REDEEMED" if pr.get("error") == "invoice_already_redeemed" else "PAYMENT_REJECTED"
        raise PaymentError(code, f"{pr.get('error')}: {pr.get('message', '')}")
    # The new allowance replaces the old one, so it must cover what's owed plus this request.
    offer = next((a for a in pr.get("accepts", []) if a.get("scheme") == SCHEME_PULL and a.get("asset") == asset.denom), {})
    owed = int(offer.get("extra", {}).get("owed") or 0)
    if allowance < owed + price:
        raise PaymentError("INVALID_ARGUMENT", f"you owe this service {format_amount(asset, owed)} not yet collected; pull_allowance must be at least "
                                               f"{format_amount(asset, owed + price)} ({owed + price}{asset.base_unit})")
    # Granting again is harmless: a grant replaces the previous one.
    g = client.sign_and_broadcast(key, [grant_send_msg(key.address, grantee, allowance, [req["payTo"]], int(time.time()) + PULL_GRANT_SECONDS, asset.denom)])
    if g.status == "failed":
        raise PaymentError("TX_REJECTED", f"the allowance was rejected: {g.log}", g.hash)
    grant_tx = g.hash
    conf = client.wait_for_transaction(g.hash, timeout=confirm_timeout)
    if conf.status == "failed":
        raise PaymentError("TX_FAILED", f"the allowance failed on chain: {conf.log}", g.hash)
    if conf.status == "pending":
        return FetchPaidResult("payment_pending", scheme=SCHEME_PULL, tx_hash=g.hash, grant_tx_hash=g.hash, **_amounts(asset, amount=allowance))
    resp = _after_payment(g.hash, attempt)
    if resp.status != 402:
        return done(resp)
    again = json.loads(resp.body)
    raise PaymentError("PAYMENT_REJECTED", f"the server still refuses after granting an allowance: {again.get('error')}: {again.get('message', '')}", g.hash)
