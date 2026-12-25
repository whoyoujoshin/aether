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
import re
import time
from typing import Any, Dict, Mapping, Optional

from .client import AetherClient
from .keys import Key, is_address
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
            raise ValueError(f'network "{network}": this client pays on {want}')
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
        # The exact scheme's fee is in uaeth (the facilitator's feeDenom).
        fee = self.client.fee(self.gas_limit, "uaeth") if self.fee is _UNSET else self.fee
        timeout = exact_timeout_height(self.client.latest_height(),
                                       _field(requirements, "max_timeout_seconds", "maxTimeoutSeconds"))
        signed = build_send(self.key, chain_id=self.client.chain_id, account_number=account_number, sequence=sequence,
                            to=pay_to, amount_uaeth=amount, denom=asset, gas_limit=self.gas_limit,
                            fee=fee, timeout_height=timeout)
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
