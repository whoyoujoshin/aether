"""x/escrow from a client: the messages a hire and its settlement sign, the
open-escrow query, and how a settled escrow ended (from its events), as the
Go wallet package reads them. The same as the TypeScript client's escrow.ts."""

import calendar
import re
from dataclasses import dataclass
from typing import List, Optional, Tuple

from .keys import address_bytes
from .proto import Writer, first, read_fields
from .rpc import RpcError

MSG_CREATE_ESCROW_TYPE_URL = "/aether.escrow.v1.MsgCreateEscrow"
MSG_RELEASE_ESCROW_TYPE_URL = "/aether.escrow.v1.MsgReleaseEscrow"
MSG_REFUND_ESCROW_TYPE_URL = "/aether.escrow.v1.MsgRefundEscrow"
ESCROW_QUERY_PATH = "/aether.escrow.v1.Query/Escrow"

_ON_EXPIRY_CODE = {"refund": 1, "release": 2}
_ON_EXPIRY_NAME = {0: "ON_EXPIRY_UNSPECIFIED", 1: "ON_EXPIRY_REFUND", 2: "ON_EXPIRY_RELEASE"}


def on_expiry_of(name: str) -> str:
    """"release"/"refund" for an on_expiry name; anything else lowercased, as Go's jobs package does."""
    return {"ON_EXPIRY_RELEASE": "release", "ON_EXPIRY_REFUND": "refund"}.get(name, name.lower())


def _coin(denom: str, amount: int) -> bytes:
    return Writer().string(1, denom).string(2, str(amount)).finish()


def create_escrow_msg(payer: str, payee: str, amount: int, denom: str, expires_at: int, on_expiry: str, terms: str,
                      arbiter: str = "") -> Tuple[str, bytes]:
    """MsgCreateEscrow: payer locks amount (base units of denom) for payee until expires_at (Unix seconds)."""
    address_bytes(payer)
    address_bytes(payee)
    if arbiter:
        address_bytes(arbiter)
    if payer == payee:
        raise ValueError("an escrow can't pay its own payer")
    if arbiter and arbiter in (payer, payee):
        raise ValueError("the arbiter must be neither payer nor payee")
    if amount <= 0:
        raise ValueError("an escrow needs a positive amount")
    if expires_at <= 0:
        raise ValueError("expires_at is a Unix time in seconds")
    code = _ON_EXPIRY_CODE.get(on_expiry)
    if not code:
        raise ValueError(f'on_expiry is "release" or "refund", not "{on_expiry}"')
    w = Writer().string(1, payer).string(2, payee).string(3, arbiter).message(4, _coin(denom, amount))
    w.uint64(5, expires_at).uint64(6, code).string(7, terms)
    return MSG_CREATE_ESCROW_TYPE_URL, w.finish()


def release_escrow_msg(sender: str, escrow_id: int) -> Tuple[str, bytes]:
    """MsgReleaseEscrow: the payer or the arbiter pays the payee now."""
    address_bytes(sender)
    return MSG_RELEASE_ESCROW_TYPE_URL, Writer().string(1, sender).uint64(2, escrow_id).finish()


def refund_escrow_msg(sender: str, escrow_id: int) -> Tuple[str, bytes]:
    """MsgRefundEscrow: the payee or the arbiter sends it back to the payer now."""
    address_bytes(sender)
    return MSG_REFUND_ESCROW_TYPE_URL, Writer().string(1, sender).uint64(2, escrow_id).finish()


@dataclass
class Escrow:
    """An open escrow, as the Escrow query returns it."""
    id: int
    payer: str
    payee: str
    arbiter: str
    amount: List[Tuple[str, int]]  # (denom, base units)
    expires_at: int
    on_expiry: str  # "release", "refund", or the name lowercased
    terms: str
    created_height: int


def decode_escrow(b: bytes) -> Escrow:
    fields = list(read_fields(b))

    def get(n, default=None):
        return next((v for f, _, v in fields if f == n), default)

    coins = []
    for f, _, v in fields:
        if f == 5:
            coins.append(((first(v, 1) or b"").decode(), int((first(v, 2) or b"0").decode() or 0)))
    expires = get(6, 0)
    if expires >= 1 << 63:
        expires -= 1 << 64
    return Escrow(get(1, 0), (get(2) or b"").decode(), (get(3) or b"").decode(), (get(4) or b"").decode(), coins,
                  expires, on_expiry_of(_ON_EXPIRY_NAME.get(get(7, 0), "")), (get(8) or b"").decode(), get(9, 0))


def get_escrow(client, escrow_id: int) -> Optional[Escrow]:
    """The open escrow with this id, or None once it is settled (or if it never existed)."""
    try:
        resp = client.rpc.abci_query(ESCROW_QUERY_PATH, Writer().uint64(1, escrow_id).finish())
    except RpcError as e:
        if re.search(r"not open|not found", str(e), re.I):
            return None
        raise
    inner = first(resp, 1)
    return decode_escrow(inner) if inner else None


@dataclass
class EscrowCreated:
    """One escrow_created event, from its transaction (as Go's wallet.EscrowCreated)."""
    id: int
    payer: str
    payee: str
    arbiter: str
    amount: str  # coins, e.g. "2000000uaeth"
    expires_at: int
    on_expiry: str  # the enum's name, e.g. "ON_EXPIRY_RELEASE"
    terms: str
    tx_hash: str
    height: int


def _attrs(e) -> dict:
    return {a.get("key"): a.get("value") for a in e.get("attributes") or []}


def escrows_created_with_terms(client, substr: str, since_height: int = 1, max_results: int = 20000) -> List[EscrowCreated]:
    """Every escrow created at or above since_height whose terms contain substr (letters, digits and ":-_"
    only), oldest first, reading every page."""
    if not re.fullmatch(r"[A-Za-z0-9:_-]+", substr):
        raise ValueError(f'terms filter "{substr}" may hold only letters, digits and ":-_"')
    query = f"escrow_created.terms CONTAINS '{substr}' AND tx.height>={max(1, since_height)}"
    out, page = [], 1
    while True:
        txs, total = client.rpc.tx_search(query, page, 100)
        for t in txs:
            if t.code:
                continue
            for e in t.events:
                if e.get("type") != "escrow_created":
                    continue
                a = _attrs(e)
                if not re.fullmatch(r"[0-9]+", a.get("id") or "") or substr not in (a.get("terms") or ""):
                    continue
                try:
                    expires = int(a.get("expires_at") or 0)
                except ValueError:
                    expires = 0
                out.append(EscrowCreated(int(a["id"]), a.get("payer") or "", a.get("payee") or "", a.get("arbiter") or "",
                                         a.get("amount") or "", expires, a.get("on_expiry") or "", a.get("terms") or "",
                                         t.hash, t.height))
        if len(out) >= max_results:
            raise ValueError(f"more than {max_results} escrows since height {since_height}")
        if len(txs) < 100 or page * 100 >= total:
            return out
        page += 1


def bond_takes(client, since_height: int = 1, max_results: int = 20000) -> List[dict]:
    """Every escrow_bond_taken event at or above since_height (an arbiter's refund of a hire paid from the seller's
    bonds), oldest first, reading every page (Go's wallet.BondTakes), as {"bondId", "hireId", "seller", "buyer",
    "arbiter", "amount", "txHash", "height"}."""
    query = f"escrow_bond_taken.seller CONTAINS 'aether1' AND tx.height>={max(1, since_height)}"
    out, page = [], 1
    while True:
        txs, total = client.rpc.tx_search(query, page, 100)
        for t in txs:
            if t.code:
                continue
            for e in t.events:
                if e.get("type") != "escrow_bond_taken":
                    continue
                a = _attrs(e)
                if not re.fullmatch(r"[0-9]+", a.get("id") or "") or not re.fullmatch(r"[0-9]+", a.get("hire_id") or ""):
                    continue
                out.append({"bondId": int(a["id"]), "hireId": int(a["hire_id"]), "seller": a.get("seller") or "",
                            "buyer": a.get("buyer") or "", "arbiter": a.get("arbiter") or "",
                            "amount": a.get("amount") or "", "txHash": t.hash, "height": t.height})
        if len(out) >= max_results:
            raise ValueError(f"more than {max_results} bond takes since height {since_height}")
        if len(txs) < 100 or page * 100 >= total:
            return out
        page += 1


def escrow_created_id(client, tx_hash: str) -> Optional[int]:
    """The id of the escrow a confirmed MsgCreateEscrow transaction created, or None if it isn't in a block (yet)."""
    t = client.rpc.tx(tx_hash)
    if t is None:
        return None
    for e in t.events:
        if e.get("type") == "escrow_created":
            i = _attrs(e).get("id") or ""
            if re.fullmatch(r"[0-9]+", i):
                return int(i)
    raise ValueError(f"transaction {tx_hash} created no escrow")


@dataclass
class EscrowOutcome:
    """How a settled escrow ended (as Go's wallet.EscrowOutcome)."""
    id: int
    released: bool  # to the payee; False: refunded to the payer
    by: str  # who settled it, or "expiry"
    tx_hash: str = ""  # empty when settled at its deadline
    height: int = 0
    payer: str = ""
    payee: str = ""
    amount: str = ""


def _block_time(client) -> float:
    s = client.rpc.call("status")["sync_info"]["latest_block_time"]
    m = re.match(r"(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(\.\d+)?Z", s)
    if not m:
        raise ValueError(f"unreadable block time {s!r}")
    y, mo, d, h, mi, se = (int(x) for x in m.groups()[:6])
    return calendar.timegm((y, mo, d, h, mi, se, 0, 0, 0)) + float(m.group(7) or 0)


def escrow_outcome(client, escrow_id: int) -> Optional[EscrowOutcome]:
    """How escrow escrow_id was settled, or None if none of that is on chain (it is still open, or the node
    lags). Settled at its deadline, nothing is signed: its creation event's deadline and outcome, with the
    latest block's time, say so."""
    want = str(int(escrow_id))
    for kind in ("escrow_released", "escrow_refunded"):
        txs, _ = client.rpc.tx_search(f"{kind}.id='{want}'", 1, 1)
        for t in txs:
            for e in t.events:
                a = _attrs(e)
                if e.get("type") == kind and a.get("id") == want:
                    return EscrowOutcome(int(want), kind == "escrow_released", a.get("by") or "", t.hash, t.height,
                                         a.get("payer") or "", a.get("payee") or "", a.get("amount") or "")
    txs, _ = client.rpc.tx_search(f"escrow_created.id='{want}'", 1, 1)
    for t in txs:
        for e in t.events:
            a = _attrs(e)
            if e.get("type") != "escrow_created" or a.get("id") != want:
                continue
            try:
                expires = int(a.get("expires_at"))
            except (TypeError, ValueError):
                raise ValueError(f"escrow {want}'s creation event has no deadline") from None
            if _block_time(client) < expires:
                return None  # not due
            return EscrowOutcome(int(want), a.get("on_expiry") == "ON_EXPIRY_RELEASE", "expiry", "", 0,
                                 a.get("payer") or "", a.get("payee") or "", a.get("amount") or "")
    return None


def escrow_state(client, escrow_id: int) -> dict:
    """Where an escrow's money is now (as Go's jobs.EscrowState): {"status": "open" | "released" |
    "refunded" | "unknown", "by"?, "txHash"?}."""
    if get_escrow(client, escrow_id):
        return {"status": "open"}
    o = escrow_outcome(client, escrow_id)
    if o is None:
        return {"status": "unknown"}  # settled moments ago, or the node lags
    st = {"status": "released" if o.released else "refunded", "by": o.by}
    if o.tx_hash:
        st["txHash"] = o.tx_hash
    return st
