"""The x402 v2 discovery API (GET /discovery/resources and /discovery/search).
aether-1's explorer serves it from the on-chain service directory."""

import json
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Dict, List, Optional

from .networks import MAINNET
from .safe_http import PrivateAddressError, build_opener

DISCOVERY_HOST = "https://explorer.aethchain.org"


def _url(host: str, path: str, params: Dict[str, Any]) -> str:
    base = host if "/discovery/" in host else host.rstrip("/") + path
    q = {k: v for k, v in params.items() if v is not None and v != ""}
    if not q:
        return base
    sep = "&" if urllib.parse.urlsplit(base).query else "?"
    return base + sep + urllib.parse.urlencode(q)


def _get_json(url: str, allow_private: bool = False) -> Any:
    req = urllib.request.Request(url, method="GET", headers={"Accept": "application/json"})
    try:
        with build_opener(allow_private).open(req, timeout=30) as resp:
            status, raw = resp.status, resp.read()
    except urllib.error.HTTPError as e:
        raise ValueError(f"discovery {url}: HTTP {e.code}") from None
    except urllib.error.URLError as e:
        if isinstance(e.reason, PrivateAddressError):
            raise ValueError(f"{e.reason} ({urllib.parse.urlsplit(url).hostname}); allow_private=True permits it") from None
        raise
    if status != 200:
        raise ValueError(f"discovery {url}: HTTP {status}")
    try:
        body = json.loads(raw)
    except ValueError as e:
        raise ValueError(f"discovery {url}: the response isn't JSON") from e
    if not isinstance(body, dict):
        raise ValueError(f"discovery {url}: the response isn't a JSON object")
    return body


def discover_resources(host: Optional[str] = None, *, type: Optional[str] = None, pay_to: Optional[str] = None,
                       scheme: Optional[str] = None, network: Optional[str] = None, extensions: Optional[str] = None,
                       limit: Optional[int] = None, offset: Optional[int] = None,
                       allow_private: bool = False) -> Dict[str, Any]:
    """Lists paid resources from GET /discovery/resources. Filters network
    (CAIP-2, e.g. "cosmos:aether-1") and pay_to keep only matching accepts."""
    url = _url(host or DISCOVERY_HOST, "/discovery/resources", {
        "type": type, "payTo": pay_to, "scheme": scheme, "network": network,
        "extensions": extensions, "limit": limit, "offset": offset,
    })
    body = _get_json(url, allow_private)
    if body.get("x402Version") != 2:
        raise ValueError(f"discovery {url}: x402Version {body.get('x402Version')!r} isn't 2")
    if not isinstance(body.get("items"), list):
        raise ValueError(f"discovery {url}: items is missing")
    body.setdefault("pagination", {"limit": len(body["items"]), "offset": 0, "total": len(body["items"])})
    return body


def discover_search(query: str, host: Optional[str] = None, *, type: Optional[str] = None, pay_to: Optional[str] = None,
                    scheme: Optional[str] = None, network: Optional[str] = None, extensions: Optional[str] = None,
                    limit: Optional[int] = None, offset: Optional[int] = None, cursor: Optional[str] = None,
                    allow_private: bool = False) -> Dict[str, Any]:
    """Substring search: GET /discovery/search?query=. The response uses resources."""
    if not query:
        raise ValueError("query is required")
    url = _url(host or DISCOVERY_HOST, "/discovery/search", {
        "query": query, "type": type, "payTo": pay_to, "scheme": scheme, "network": network,
        "extensions": extensions, "limit": limit, "offset": offset, "cursor": cursor,
    })
    body = _get_json(url, allow_private)
    if body.get("x402Version") != 2:
        raise ValueError(f"discovery {url}: x402Version {body.get('x402Version')!r} isn't 2")
    if not isinstance(body.get("resources"), list):
        raise ValueError(f"discovery {url}: resources is missing")
    return body


def exact_accept(item: Dict[str, Any], network: Optional[str] = None) -> Optional[Dict[str, Any]]:
    """The first exact offer on network in a discovered resource, if any."""
    want = network or f"cosmos:{MAINNET.chain_id}"
    for a in item.get("accepts") or []:
        if a.get("scheme") == "exact" and a.get("network") == want:
            return a
    return None
