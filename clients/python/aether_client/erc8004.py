"""A seller's ERC-8004 agent, as Base reports it (docs/ERC-8004.md): the same reading as Go's package erc8004
Reader, for get_job's sellerAgents. An Aether account claims an agent with a memo to the job board
("erc8004:<EVM chain id>:<agentId>"); the agent vouches for the account only if its registration file lists it as
its "aether" service. Checked against clients/testdata/erc8004.json."""

from __future__ import annotations

import base64
import json
import re
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from typing import Callable, Dict, List, Optional

BASE_CHAIN_ID = 8453
# The ERC-8004 registries (the same addresses on every mainnet).
IDENTITY_REGISTRY = "0x8004A169FB4a3325136EB29fA0ceB6D2e539a432"
REPUTATION_REGISTRY = "0x8004BAa17C55a88189AE136b182e5fdA19dE9b63"
# Aether's reporter: posts job outcomes read from Aether as feedback (cmd/erc8004attest).
AETHER_REPORTER = "0x912D1E390B04Ed0bCD1CEc59E3935F4169fbb2f7"
AETHER_TAG = "aether-job"
DEFAULT_BASE_RPC = "https://mainnet.base.org"

LINK_PREFIX = "erc8004:"
_LINK_RE = re.compile(r"^erc8004:([1-9][0-9]{0,18}):(none|0|[1-9][0-9]{0,76})$")
_ACTION_AMOUNT = 1  # uaeth, as jobs.ACTION_AMOUNT
_MAX_REGISTRATION = 64 << 10

# --- keccak-256 (Ethereum's, not hashlib's sha3_256) ---

_RC = [0x0000000000000001, 0x0000000000008082, 0x800000000000808A, 0x8000000080008000, 0x000000000000808B,
       0x0000000080000001, 0x8000000080008081, 0x8000000000008009, 0x000000000000008A, 0x0000000000000088,
       0x0000000080008009, 0x000000008000000A, 0x000000008000808B, 0x800000000000008B, 0x8000000000008089,
       0x8000000000008003, 0x8000000000008002, 0x8000000000000080, 0x000000000000800A, 0x800000008000000A,
       0x8000000080008081, 0x8000000000008080, 0x0000000080000001, 0x8000000080008008]
_ROT = [[0, 36, 3, 41, 18], [1, 44, 10, 45, 2], [62, 6, 43, 15, 61], [28, 55, 25, 21, 56], [27, 20, 39, 8, 14]]
_M = (1 << 64) - 1


def _rol(x: int, n: int) -> int:
    return ((x << n) | (x >> (64 - n))) & _M if n else x


def _keccak_f(a: List[List[int]]) -> None:
    for rc in _RC:
        c = [a[x][0] ^ a[x][1] ^ a[x][2] ^ a[x][3] ^ a[x][4] for x in range(5)]
        d = [c[(x - 1) % 5] ^ _rol(c[(x + 1) % 5], 1) for x in range(5)]
        for x in range(5):
            for y in range(5):
                a[x][y] ^= d[x]
        b = [[0] * 5 for _ in range(5)]
        for x in range(5):
            for y in range(5):
                b[y][(2 * x + 3 * y) % 5] = _rol(a[x][y], _ROT[x][y])
        for x in range(5):
            for y in range(5):
                a[x][y] = b[x][y] ^ (~b[(x + 1) % 5][y] & b[(x + 2) % 5][y])
        a[0][0] ^= rc


def keccak256(data: bytes) -> bytes:
    rate = 136
    msg = bytearray(data) + b"\x01"
    msg += b"\x00" * (-len(msg) % rate)
    msg[-1] |= 0x80
    a = [[0] * 5 for _ in range(5)]
    for off in range(0, len(msg), rate):
        block = msg[off:off + rate]
        for i in range(rate // 8):
            a[i % 5][i // 5] ^= int.from_bytes(block[8 * i:8 * i + 8], "little")
        _keccak_f(a)
    return b"".join(a[i % 5][i // 5].to_bytes(8, "little") for i in range(4))


# --- link memos ---

def link_memo(chain_id: int, agent_id: str) -> str:
    """The memo linking the sender to agent_id on chain_id ("none" removes a link)."""
    return f"{LINK_PREFIX}{chain_id}:{agent_id}"


def parse_links(payments: List[dict]) -> Dict[str, List[dict]]:
    """Each account's latest link per chain from the board's payments (oldest first), keyed by account."""
    latest: Dict[str, Dict[int, dict]] = {}
    removed: Dict[str, Dict[int, int]] = {}
    for p in payments:
        memo = p.get("memo", "")
        if not memo.startswith(LINK_PREFIX) or p.get("code", 0) != 0 or int(p.get("amountUaeth", 0)) < _ACTION_AMOUNT:
            continue
        m = _LINK_RE.match(memo)
        if not m:
            continue
        chain, sender, height = int(m.group(1)), p["from"], p["height"]
        mine, gone = latest.setdefault(sender, {}), removed.setdefault(sender, {})
        prev = mine.get(chain)
        if prev and prev["height"] > height:
            continue
        if m.group(2) == "none":
            mine.pop(chain, None)
            gone[chain] = height
            continue
        if chain in gone and gone[chain] > height:
            continue
        mine[chain] = {"account": sender, "chainId": chain, "agentId": m.group(2), "txHash": p["hash"], "height": height}
    return {acct: sorted(by.values(), key=lambda l: l["chainId"]) for acct, by in latest.items() if by}


def parse_link_memo(memo: str):
    """A link memo's (chain id, agentId) ("none" for an unlink), or None."""
    m = _LINK_RE.match(memo)
    return (int(m.group(1)), m.group(2)) if m else None


def last_link_memo(payments: List[dict], account: str, chain_id: int) -> str:
    """The hash of account's latest link memo for chain_id that counts, an unlink included ("" if none)."""
    last, height = "", -1
    for p in payments:
        if p.get("from") != account or p.get("code", 0) != 0 or int(p.get("amountUaeth", 0)) < _ACTION_AMOUNT:
            continue
        lk = parse_link_memo(p.get("memo", ""))
        if lk and lk[0] == chain_id and p["height"] >= height:
            last, height = p["hash"], p["height"]
    return last


def link_on(links: Dict[str, List[dict]], account: str, chain_id: int) -> Optional[dict]:
    return next((l for l in links.get(account, []) if l["chainId"] == chain_id), None)


# --- ABI ---

def _word(n: int) -> str:
    return format(n, "064x")


def _selector(sig: str) -> str:
    return keccak256(sig.encode()).hex()[:8]


def _address_word(a: str) -> str:
    if not re.fullmatch(r"0x[0-9a-fA-F]{40}", a):
        raise ValueError(f"not an EVM address: {a}")
    return a[2:].lower().rjust(64, "0")


def _string_tail(s: str) -> str:
    b = s.encode().hex()
    return _word(len(b) // 2) + b.ljust(-(-len(b) // 64) * 64, "0")


def token_uri_call(agent_id: int) -> str:
    """eth_call data (hex, no 0x) reading an agent's registration URI."""
    return _selector("tokenURI(uint256)") + _word(agent_id)


def get_clients_call(agent_id: int) -> str:
    return _selector("getClients(uint256)") + _word(agent_id)


def get_summary_call(agent_id: int, clients: List[str], tag1: str, tag2: str) -> str:
    lst = _word(len(clients)) + "".join(_address_word(c) for c in clients)
    t1, t2 = _string_tail(tag1), _string_tail(tag2)
    head = 4 * 32
    return (_selector("getSummary(uint256,address[],string,string)") + _word(agent_id) + _word(head)
            + _word(head + len(lst) // 2) + _word(head + len(lst) // 2 + len(t1) // 2) + lst + t1 + t2)


def _bytes(h: str) -> bytes:
    return bytes.fromhex(h[2:] if h.startswith("0x") else h)


def _at(b: bytes, o: int) -> int:
    if o + 32 > len(b):
        raise ValueError("ABI return too short")
    return int.from_bytes(b[o:o + 32], "big")


def _offset(b: bytes, o: int) -> int:
    v = _at(b, o)
    if v > len(b):
        raise ValueError("bad ABI offset")
    return v


def decode_string(h: str) -> str:
    b = _bytes(h)
    o = _offset(b, 0)
    n = _offset(b, o)
    if o + 32 + n > len(b):
        raise ValueError("bad string length")
    return b[o + 32:o + 32 + n].decode()


def decode_address_list(h: str) -> List[str]:
    b = _bytes(h)
    o = _offset(b, 0)
    n = _offset(b, o)
    if o + 32 + 32 * n > len(b):
        raise ValueError("bad array length")
    return ["0x" + b[o + 32 + 32 * i + 12:o + 64 + 32 * i].hex() for i in range(n)]


def decode_summary(h: str):
    """getSummary's (uint64 count, int128 value, uint8 decimals)."""
    b = _bytes(h)
    if len(b) != 96:
        raise ValueError(f"getSummary returned {len(b)} bytes")
    count, value, decimals = _at(b, 0), _at(b, 32), _at(b, 64)
    if b[32] >= 0x80:
        value -= 1 << 256
    if count >= 1 << 64 or decimals > 18:
        raise ValueError("getSummary out of range")
    return count, value, decimals


def format_decimal(value: int, decimals: int) -> str:
    """value with decimals places, without trailing zeros: (6667, 2) -> "66.67"."""
    neg = value < 0
    s = str(abs(value))
    if decimals > 0:
        s = s.rjust(decimals + 1, "0")
        whole, frac = s[:-decimals], s[-decimals:].rstrip("0")
        s = f"{whole}.{frac}" if frac else whole
    return "-" + s if neg else s


# --- registration files ---

def lists_aether_account(reg: dict, account: str) -> bool:
    """Whether a registration names account as its Aether service: the EVM half of a link."""
    entries = []
    for k in ("services", "endpoints"):
        if isinstance(reg.get(k), list):
            entries += reg[k]
    for s in entries:
        if isinstance(s, dict) and isinstance(s.get("name"), str) and isinstance(s.get("endpoint"), str):
            if s["name"].strip().lower() == "aether" and s["endpoint"].strip() == account:
                return True
    return False


def _http_get(url: str, timeout: float) -> bytes:
    req = urllib.request.Request(url, headers={"user-agent": "aether-client"})
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        if resp.status != 200:
            raise ValueError(f"{url} answered {resp.status}")
        return resp.read(_MAX_REGISTRATION + 1)


def fetch_registration(uri: str, http_get: Callable[[str, float], bytes] = _http_get, timeout: float = 10) -> dict:
    """Reads a registration file from an https URL or a data:application/json URI; other schemes are refused."""
    if uri.startswith("data:"):
        meta, sep, data = uri[5:].partition(",")
        if not sep or not meta.startswith("application/json"):
            raise ValueError("data URI isn't application/json")
        raw = base64.b64decode(data, validate=True) if meta.endswith(";base64") else urllib.parse.unquote(data).encode()
    elif uri.startswith("https://"):
        raw = http_get(uri, timeout)
    else:
        raise ValueError(f"registration URI {uri[:80]!r}: only https and data URIs are read")
    if len(raw) > _MAX_REGISTRATION:
        raise ValueError("registration file over 64 KB")
    reg = json.loads(raw)
    if not isinstance(reg, dict):
        raise ValueError("registration file isn't a JSON object")
    return reg


# --- the reader ---

def _http_post_json(url: str, body: dict, timeout: float) -> dict:
    req = urllib.request.Request(url, data=json.dumps(body).encode(), method="POST",
                                 headers={"content-type": "application/json", "user-agent": "aether-client"})
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        return json.loads(resp.read())


class AgentReader:
    """Looks agents up on Base, caching each answer for ttl seconds (a failed read for 60)."""

    def __init__(self, rpc: str = DEFAULT_BASE_RPC, ttl: float = 600, http_post=_http_post_json, http_get=_http_get,
                 clock: Callable[[], float] = time.monotonic):
        self.rpc, self.ttl = rpc, ttl
        self._post, self._get, self._clock = http_post, http_get, clock
        self._cache: Dict[str, tuple] = {}
        self._lock = threading.Lock()
        self._id = 0

    def agent(self, account: str, agent_id: str, link_tx: str) -> dict:
        """account's claim to agent_id (made in link_tx): linked, problem, name, feedbackGivers, aetherOutcomes."""
        key = f"{account}|{agent_id}"
        with self._lock:
            c = self._cache.get(key)
            if c and self._clock() - c[1] < (self.ttl if c[2] else 60):
                return {**c[0], "linkTx": link_tx}
        info, ok = self._read(account, agent_id)
        with self._lock:
            self._cache[key] = (info, self._clock(), ok)
        return {**info, "linkTx": link_tx}

    def check(self, account: str, agent_id: str) -> dict:
        """account's claim to agent_id read now, bypassing (and refreshing) the cache: for an account about to link."""
        info, ok = self._read(account, agent_id)
        with self._lock:
            self._cache[f"{account}|{agent_id}"] = (info, self._clock(), ok)
        return dict(info)

    def _call(self, to: str, data: str) -> str:
        self._id += 1
        r = self._post(self.rpc, {"jsonrpc": "2.0", "id": self._id, "method": "eth_call",
                                  "params": [{"to": to, "data": "0x" + data}, "latest"]}, 15)
        if r.get("error"):
            raise ValueError(f"rpc error {r['error'].get('code')}: {r['error'].get('message')}")
        if not isinstance(r.get("result"), str):
            raise ValueError("Base RPC gave no result")
        return r["result"]

    def _read(self, account: str, agent_ids: str):
        info = {"chainId": BASE_CHAIN_ID, "agentId": agent_ids, "linkTx": "", "linked": False}
        if not re.fullmatch(r"0|[1-9][0-9]{0,76}", agent_ids):
            return {**info, "problem": "bad agentId"}, True
        agent_id = int(agent_ids)
        try:
            uri = decode_string(self._call(IDENTITY_REGISTRY, token_uri_call(agent_id)))
        except Exception as e:  # noqa: BLE001 - reported as the agent's problem
            if "revert" in str(e):
                return {**info, "problem": f"no such agent on chain {BASE_CHAIN_ID}"}, True
            return {**info, "problem": f"couldn't read the registry: {e}"}, False
        try:
            reg = fetch_registration(uri, self._get)
        except Exception as e:  # noqa: BLE001
            return {**info, "problem": f"couldn't read the agent's registration: {e}"}, False
        name = reg.get("name").strip() if isinstance(reg.get("name"), str) else ""
        if name:
            info["name"] = name[:80] + "…" if len(name) > 80 else name
        info["linked"] = lists_aether_account(reg, account)
        if not info["linked"]:
            info["problem"] = "the agent's registration doesn't list this account as its aether service: the link is one-sided"
        try:
            info["feedbackGivers"] = len(decode_address_list(self._call(REPUTATION_REGISTRY, get_clients_call(agent_id))))
        except Exception:  # noqa: BLE001 - left out
            pass
        try:
            n, v, d = decode_summary(self._call(REPUTATION_REGISTRY, get_summary_call(agent_id, [AETHER_REPORTER], AETHER_TAG, "")))
            if n > 0:
                info["aetherOutcomes"] = {"count": n, "average": format_decimal(v, d)}
        except Exception:  # noqa: BLE001
            pass
        return info, True
