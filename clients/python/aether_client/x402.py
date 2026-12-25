"""The standard x402 (v2) "exact" scheme on Aether, for the x402 Python SDK's
x402Client (or any client with the same interface)::

    from x402 import x402Client
    from aether_client import AetherClient, Key
    from aether_client.x402 import ExactAetherScheme

    client = x402Client()
    client.register("cosmos:aether-1", ExactAetherScheme(AetherClient(rpc), key))

The payment is a signed bank send of exactly the amount to payTo, which the
resource server's facilitator checks and broadcasts (see the Go package x402
and cmd/facilitator). It needs nothing from the x402 package at run time:
requirements may be its PaymentRequirements or a plain dict in the wire's
camelCase. Same rules as the TypeScript ExactAetherScheme.
"""

import base64
import hashlib
import json
import re
import time
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Dict, Mapping, Optional

from .client import AetherClient
from .keys import Key, is_address
from .paywall import HttpResponse, PaymentError
from .receipt import check_receipt, inspect_receipt, receipt_header
from .safe_http import PrivateAddressError, build_opener
from .tx import DEFAULT_GAS_LIMIT, build_send, grant_send_msg

_AMOUNT = re.compile(r"[1-9][0-9]*")
_DENOM = re.compile(r"[a-zA-Z][a-zA-Z0-9/:._-]{2,127}")


def x402_network(chain_id: str) -> str:
    """The CAIP-2 network of an Aether chain: "cosmos:aether-1" for mainnet."""
    return f"cosmos:{chain_id}"


def _field(req: Any, snake: str, camel: Optional[str] = None) -> Any:
    """A requirements field, from the SDK's model (snake_case attributes) or a wire dict (camelCase keys)."""
    if isinstance(req, Mapping):
        if camel is not None and camel in req:
            return req[camel]
        return req.get(snake)
    return getattr(req, snake, None)


EXACT_MIN_TIMEOUT_SECONDS = 60
"""The shortest window a payment is given (seconds, counted as blocks)."""
EXACT_MAX_TIMEOUT_SECONDS = 600
"""The longest."""
EXACT_TIMEOUT_MARGIN_BLOCKS = 20
"""Blocks added for a tip a few blocks behind."""


def exact_timeout_height(latest: int, max_timeout_seconds: Optional[int]) -> int:
    """The timeout_height an exact payment on Aether carries, so a server (or anyone it leaked to)
    can't hold it and broadcast it much later: latest + clamp(max_timeout_seconds, 60, 600) + 20. It
    counts a block a second, faster than Aether's, so it never expires before the server's deadline.
    Same as the Go x402.ExactTimeoutHeight (clients/testdata/x402exact.json)."""
    try:
        s = int(max_timeout_seconds or 0)
    except (TypeError, ValueError):
        s = 0
    s = min(max(s, EXACT_MIN_TIMEOUT_SECONDS), EXACT_MAX_TIMEOUT_SECONDS)
    return max(int(latest), 0) + s + EXACT_TIMEOUT_MARGIN_BLOCKS


def extra_fee_granter(extra: Mapping[str, Any]) -> str:
    """extra.feeGranter when the offer sponsors fees (x/feegrant); otherwise ""."""
    g = extra.get("feeGranter")
    if g is None or g == "":
        return ""
    if not isinstance(g, str) or not is_address(g):
        raise ValueError(f'feeGranter "{g}" isn\'t an Aether address')
    return g


def _extra_uint(extra: Mapping[str, Any], key: str) -> Optional[int]:
    v = extra.get(key)
    if v is None or v == "":
        return None
    if isinstance(v, bool):
        raise ValueError(f'{key} "{v}" isn\'t a non-negative integer')
    if isinstance(v, int) and v >= 0:
        return v
    if isinstance(v, str) and v.isdigit():
        return int(v)
    raise ValueError(f'{key} "{v}" isn\'t a non-negative integer')


_UNSET: Any = object()


class ExactAetherScheme:
    """The x402 "exact" scheme on Aether, as a client: it pays a 402 by signing a send of exactly what
    the requirement asks, from key's account. The account pays the transaction's fee (zero on the
    testnet) and must exist on chain. Payments from one key go one at a time: each is signed for the
    account's next sequence, so a second one built before the first is in a block is refused by the
    facilitator. Each payment expires shortly after the requirement's maxTimeoutSeconds
    (exact_timeout_height).

    max_amount caps one payment per asset, in base units ({"uaeth": 1_000_000}); unlisted assets are
    uncapped here, and x402Client's spend controls apply too. fee, if given, is paid exactly as
    (amount, denom), or None for no fee, instead of asking the node (whose automatic price is capped
    at MAX_AUTO_GAS_PRICE)."""

    scheme = "exact"

    def __init__(self, client: AetherClient, key: Key, gas_limit: int = DEFAULT_GAS_LIMIT,
                 max_amount: Optional[Dict[str, int]] = None, fee: Any = _UNSET):
        self.fee = fee
        self.client = client
        self.key = key
        self.gas_limit = gas_limit
        self.max_amount = dict(max_amount or {})

    def find_default_asset(self, asset: str, network: str) -> Optional[Dict[str, Any]]:
        """USDC, for x402Client's USD spend caps, when the client knows it."""
        if network != x402_network(self.client.chain_id):
            return None
        a = self.client.assets.by_denom(asset)
        if a is None or a.symbol != "USDC":
            return None
        return {"asset": a.denom, "decimals": a.decimals, "symbol": a.symbol}

    def create_payment_payload(self, requirements: Any, context: Any = None) -> Dict[str, Any]:
        """The inner payload, {"transaction": <base64 TxRaw>}, which x402Client wraps into a PaymentPayload."""
        scheme = _field(requirements, "scheme")
        if scheme != self.scheme:
            raise ValueError(f'scheme "{scheme}" isn\'t exact')
        network = str(_field(requirements, "network"))
        want = x402_network(self.client.chain_id)
        if network != want:
            raise ValueError(f'network "{network}": this client pays on {want}. On a devnet pass chain_id '
                             '(AetherClient(rpc, chain_id)) or AetherClient.from_node(rpc) so the client matches the node\'s chain')
        amount_s = str(_field(requirements, "amount"))
        if not _AMOUNT.fullmatch(amount_s):
            raise ValueError(f'amount "{amount_s}" isn\'t a positive integer in base units')
        asset = str(_field(requirements, "asset"))
        if not _DENOM.fullmatch(asset):
            raise ValueError(f'asset "{asset}" isn\'t a denom')
        pay_to = str(_field(requirements, "pay_to", "payTo"))
        if not is_address(pay_to):
            raise ValueError(f'payTo "{pay_to}" isn\'t an Aether address')

        amount = int(amount_s)
        cap = self.max_amount.get(asset)
        if cap is not None and amount > cap:
            raise ValueError(f"{amount}{asset} is over this client's limit of {cap}{asset}")
        spend_cap = _field(context, "max_amount_per_payment", "maxAmountPerPayment") if context is not None else None
        if spend_cap is not None and amount > int(spend_cap):
            raise ValueError(f"{amount}{asset} is over the spend limit of {spend_cap}")

        info = self.client.account_info(self.key.address)
        if info is None:
            raise ValueError(f"account {self.key.address} doesn't exist on chain yet: fund it first")
        account_number, sequence = info
        extra = _field(requirements, "extra") or {}
        if not isinstance(extra, Mapping):
            extra = {}
        gas_limit = self.gas_limit
        advertised_gas = _extra_uint(extra, "maxGas")
        if advertised_gas is not None and advertised_gas < gas_limit:
            gas_limit = advertised_gas
        # The exact scheme's fee is in uaeth (the facilitator's feeDenom).
        fee = self.client.fee(gas_limit, "uaeth") if self.fee is _UNSET else self.fee
        advertised_fee = _extra_uint(extra, "maxFee")
        if fee and advertised_fee is not None and fee[0] > advertised_fee:
            raise ValueError(f"fee {fee[0]}{fee[1]} is over the offer's sponsored-fee cap of {advertised_fee}uaeth")
        fee_granter = extra_fee_granter(extra)
        timeout = exact_timeout_height(self.client.latest_height(),
                                       _field(requirements, "max_timeout_seconds", "maxTimeoutSeconds"))
        signed = build_send(self.key, chain_id=self.client.chain_id, account_number=account_number, sequence=sequence,
                            to=pay_to, amount_uaeth=amount, denom=asset, gas_limit=gas_limit,
                            fee=fee, timeout_height=timeout, fee_granter=fee_granter)
        return {"transaction": base64.b64encode(signed.tx_bytes).decode()}


UPTO_SIGNING_DOMAIN = "aether-x402-upto/v1\n"


def upto_signing_message(*, network, pay_to, asset, amount, max_amount, nonce, valid_after, deadline,
                         request_id, host, method, path, body: bytes = b"") -> bytes:
    """The bytes an upto voucher signs. Same as Go x402.UptoSigningMessage."""
    lines = [network, pay_to, asset, str(amount), str(max_amount), str(nonce), str(valid_after), str(deadline),
             request_id, host, method, path, hashlib.sha256(body).hexdigest()]
    return (UPTO_SIGNING_DOMAIN + "".join(line + "\n" for line in lines)).encode()


class UptoAetherScheme:
    """The x402 "upto" scheme on Aether: after one on-chain grant, each call is a signed voucher.
    Consecutive calls under one maxAmount do not wait for a block."""

    scheme = "upto"

    def __init__(self, client: AetherClient, key: Key, max_amount: Optional[Dict[str, int]] = None,
                 grant_seconds: int = 7 * 24 * 3600):
        self.client = client
        self.key = key
        self.max_amount = dict(max_amount or {})
        self.grant_seconds = grant_seconds
        self._nonce = 0
        self._bind = {"host": "", "method": "GET", "path": "/", "body": b""}

    def bind(self, host: str, method: str, path: str, body: bytes = b"") -> None:
        """Bind the next voucher to this HTTP request."""
        self._bind = {"host": host, "method": method, "path": path, "body": body}

    def find_default_asset(self, asset: str, network: str) -> Optional[Dict[str, Any]]:
        if network != x402_network(self.client.chain_id):
            return None
        a = self.client.assets.by_denom(asset)
        if a is None or a.symbol != "USDC":
            return None
        return {"asset": a.denom, "decimals": a.decimals, "symbol": a.symbol}

    def ensure_grant(self, requirements: Any) -> Optional[str]:
        extra = _field(requirements, "extra") or {}
        if not isinstance(extra, Mapping):
            extra = {}
        grantee = str(extra.get("grantee") or "")
        max_amount = str(extra.get("maxAmount") or extra.get("max_amount") or "")
        pay_to = str(_field(requirements, "pay_to", "payTo"))
        asset = str(_field(requirements, "asset"))
        if not is_address(grantee) or not _AMOUNT.fullmatch(max_amount):
            raise ValueError("upto offer needs extra.grantee and extra.maxAmount")
        existing = self.client.send_grant(self.key.address, grantee, asset)
        if existing is not None and (existing.unlimited or existing.spend_limit >= int(max_amount)):
            return None
        expiration = int(time.time()) + self.grant_seconds
        sent = self.client.sign_and_broadcast(self.key, [grant_send_msg(self.key.address, grantee, int(max_amount), [pay_to], expiration, asset)])
        return sent.hash

    def create_payment_payload(self, requirements: Any, context: Any = None) -> Dict[str, Any]:
        scheme = _field(requirements, "scheme")
        if scheme != self.scheme:
            raise ValueError(f'scheme "{scheme}" isn\'t upto')
        network = str(_field(requirements, "network"))
        want = x402_network(self.client.chain_id)
        if network != want:
            raise ValueError(f'network "{network}": this client pays on {want}')
        amount_s = str(_field(requirements, "amount"))
        if not _AMOUNT.fullmatch(amount_s):
            raise ValueError(f'amount "{amount_s}" isn\'t a positive integer in base units')
        pay_to = str(_field(requirements, "pay_to", "payTo"))
        if not is_address(pay_to):
            raise ValueError(f'payTo "{pay_to}" isn\'t an Aether address')
        extra = _field(requirements, "extra") or {}
        if not isinstance(extra, Mapping):
            extra = {}
        max_amount = str(extra.get("maxAmount") or extra.get("max_amount") or "")
        if not _AMOUNT.fullmatch(max_amount):
            raise ValueError("upto offer needs extra.maxAmount")
        amount = int(amount_s)
        if amount > int(max_amount):
            raise ValueError(f"{amount} is over the session cap {max_amount}")
        asset = str(_field(requirements, "asset"))
        cap = self.max_amount.get(asset)
        if cap is not None and int(max_amount) > cap:
            raise ValueError(f"session cap {max_amount}{asset} is over this client's limit of {cap}{asset}")
        spend_cap = _field(context, "max_amount_per_payment", "maxAmountPerPayment") if context is not None else None
        if spend_cap is not None and amount > int(spend_cap):
            raise ValueError(f"{amount}{asset} is over the spend limit of {spend_cap}")
        self._nonce += 1
        now = int(time.time())
        timeout = _field(requirements, "max_timeout_seconds", "maxTimeoutSeconds") or 60
        try:
            timeout = max(1, int(timeout))
        except (TypeError, ValueError):
            timeout = 60
        valid_after, deadline = now - 1, now + timeout
        request_id = hashlib.sha256(f"{self.key.address}:{self._nonce}:{now}:{time.time_ns()}".encode()).hexdigest()[:32]
        msg = upto_signing_message(
            network=network, pay_to=pay_to, asset=asset, amount=amount_s, max_amount=max_amount,
            nonce=self._nonce, valid_after=valid_after, deadline=deadline, request_id=request_id,
            host=self._bind["host"], method=self._bind["method"], path=self._bind["path"], body=self._bind["body"],
        )
        sig = self.key.sign(msg)
        return {
            "account": self.key.address,
            "pubKey": base64.b64encode(self.key.public_key).decode(),
            "amount": amount_s,
            "maxAmount": max_amount,
            "nonce": self._nonce,
            "validAfter": valid_after,
            "deadline": deadline,
            "requestId": request_id,
            "signature": base64.b64encode(sig).decode(),
        }


HEADER_PAYMENT_REQUIRED = "PAYMENT-REQUIRED"
HEADER_PAYMENT_SIGNATURE = "PAYMENT-SIGNATURE"
HEADER_PAYMENT_RESPONSE = "PAYMENT-RESPONSE"
_MAX_RESPONSE = 10 << 20


def _header_get(headers, name: str) -> Optional[str]:
    if not headers:
        return None
    for k, v in headers.items():
        key = k.decode() if isinstance(k, bytes) else str(k)
        if key.lower() == name.lower():
            return v.decode() if isinstance(v, bytes) else v
    return None


def _decode_header(s: str) -> Any:
    return json.loads(base64.b64decode(s, validate=True))


def _encode_header(v: Any) -> str:
    return base64.b64encode(json.dumps(v, separators=(",", ":")).encode()).decode()


def parse_payment_required(headers, body: bytes) -> Dict[str, Any]:
    """Reads a 402's PAYMENT-REQUIRED header, or its JSON body when the header is absent."""
    raw = _header_get(headers, HEADER_PAYMENT_REQUIRED)
    if raw:
        try:
            parsed = _decode_header(raw)
        except (ValueError, TypeError) as e:
            raise PaymentError("PAYMENT_UNSUPPORTED", "the PAYMENT-REQUIRED header isn't base64 JSON") from e
    else:
        try:
            parsed = json.loads(body)
        except ValueError as e:
            raise PaymentError("PAYMENT_UNSUPPORTED",
                               "the server asked for payment (HTTP 402) but sent no x402 v2 PAYMENT-REQUIRED") from e
    if not isinstance(parsed, dict) or parsed.get("x402Version") != 2 or not isinstance(parsed.get("accepts"), list):
        raise PaymentError("PAYMENT_UNSUPPORTED", "the 402 isn't an x402 v2 PaymentRequired")
    return parsed


def _http(method: str, url: str, body: bytes, headers: dict, allow_private: bool) -> HttpResponse:
    if urllib.parse.urlsplit(url).scheme not in ("http", "https"):
        raise PaymentError("INVALID_ARGUMENT", f"{url!r} is not an http(s) URL")
    req = urllib.request.Request(url, data=body or None, method=method, headers=headers)
    try:
        with build_opener(allow_private).open(req, timeout=30) as r:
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


def fetch_exact(client: AetherClient, key: Key, url: str, *, max_amount: str, method: str = "GET",
                body: bytes = b"", headers: Optional[dict] = None, allow_private: bool = False,
                retries: int = 8):
    """Pays a standard x402 v2 402 (exact on cosmos:<chain_id>) with no x402
    package dependency: signs a send of exactly the price, retries with
    PAYMENT-SIGNATURE, and inspects the seller's X-PAYMENT-RECEIPT."""
    asset, maximum = client.assets.parse(max_amount)
    method = method.upper()
    hdrs = dict(headers or {})
    if body and "Content-Type" not in hdrs:
        hdrs["Content-Type"] = "application/json"

    def send(payment: Optional[str] = None) -> HttpResponse:
        h = dict(hdrs)
        if payment:
            h[HEADER_PAYMENT_SIGNATURE] = payment
        return _http(method, url, body, h, allow_private)

    first = send()
    if first.status != 402:
        return {"status": "ok", "response": first}
    required = parse_payment_required(first.headers, first.body)
    network = x402_network(client.chain_id)
    req = next((a for a in required["accepts"] if a.get("scheme") == "exact" and a.get("network") == network
                and a.get("asset") == asset.denom), None)
    if req is None:
        other = next((a for a in required["accepts"] if a.get("scheme") == "exact" and a.get("asset") == asset.denom), None)
        if other:
            raise PaymentError("PAYMENT_UNSUPPORTED",
                               f"the 402 offers exact on {other.get('network')}, but this client pays on {network}. "
                               "On a devnet pass chain_id or AetherClient.from_node(rpc)")
        raise PaymentError("PAYMENT_UNSUPPORTED", f"the server doesn't accept exact payments in {asset.denom} on {network}")
    amount_s = str(req.get("amount", ""))
    if not _AMOUNT.fullmatch(amount_s):
        raise PaymentError("PAYMENT_UNSUPPORTED", f'amount "{amount_s}" isn\'t a positive integer')
    price = int(amount_s)
    if price > maximum:
        raise PaymentError("PRICE_EXCEEDS_MAX", f"{amount_s}{req.get('asset')} is over max_amount {max_amount}. Nothing was paid")

    created = ExactAetherScheme(client, key).create_payment_payload(req)
    signature = _encode_header({"x402Version": 2, "resource": required.get("resource"), "accepted": req, "payload": created})
    paid = None
    for attempt in range(retries + 1):
        paid = send(signature)
        if paid.status != 402:
            break
        try:
            reason = parse_payment_required(paid.headers, paid.body).get("error") or ""
        except PaymentError:
            reason = ""
        if not re.search(r"not.?confirmed|pending|timeout", reason, re.I) or attempt == retries:
            raise PaymentError("PAYMENT_REJECTED", f"the server refused the payment ({reason or f'HTTP {paid.status}'})")
        time.sleep(3)
    settlement = None
    settle_header = _header_get(paid.headers, HEADER_PAYMENT_RESPONSE)
    if settle_header:
        try:
            settlement = _decode_header(settle_header)
        except (ValueError, TypeError):
            settlement = None
    tx_hash = settlement.get("transaction") if isinstance(settlement, dict) else None
    header = receipt_header(paid.headers)
    receipt = None
    if header:
        inspected = inspect_receipt(header)
        if inspected.receipt and inspected.verified:
            path = urllib.parse.unquote(urllib.parse.urlsplit(url).path or "/")
            problem = check_receipt(inspected.receipt, network=client.chain_id, pay_to=req["payTo"], payer=key.address,
                                    scheme="exact", payment=tx_hash or inspected.receipt.get("payment", ""),
                                    amount=price, method=method, host=urllib.parse.urlsplit(url).netloc, path=path,
                                    request_body=body, status=paid.status,
                                    response_body=None if paid.truncated else paid.body, denom=asset.denom)
            inspected.verified = problem is None
            inspected.problem = problem
        receipt = inspected
    return {"status": "paid", "response": paid, "scheme": "exact", "tx_hash": tx_hash, "amount": price,
            "receipt": receipt, "settlement": settlement}

