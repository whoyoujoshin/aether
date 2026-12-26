"""Verified receipts (docs/VERIFIED-RECEIPTS.md): what a transaction or the
chain's state proves, read with no trust in the node that served it.

Everything here stands on LightClient.verify_tx (a transaction in a verified
block, and its result) and LightClient.state_snapshot (values proven against
a verified header's app hash). Only what headers commit to is read: a
transaction's own bytes, its result's code and data, and the stores. Events
and logs are in no header and are never used.

Two kinds of error: a LightClientError means the node's evidence doesn't
hold up (or it withheld it); a ReceiptError means the evidence holds and
shows the claim is false ("tx_failed", "underpaid", ...).
"""

import hashlib
import json
import re
from dataclasses import dataclass, field
from typing import List, Optional, Tuple, Union

from .amount import DENOM
from .bonds import parse_bond_terms
from .escrow import (MSG_CREATE_ESCROW_TYPE_URL, MSG_REFUND_ESCROW_TYPE_URL, MSG_RELEASE_ESCROW_TYPE_URL, Escrow,
                     decode_escrow, on_expiry_of)
from .jobs import JOB_BOARD_ADDRESS, POST_PREFIX, TERMS_PREFIX, valid_hash, valid_job_id
from .tendermint import LightClientError
from .tx import MSG_SEND_TYPE_URL
from .tx_proof import TxMessage, bytes_field, fields_of, text_field, uint_field


class ReceiptError(Exception):
    """The evidence is sound and shows the claim is false. code says how:
    "tx_failed", "no_payment", "memo_mismatch", "underpaid",
    "no_escrow_created", "no_settlement", "no_hire", "not_the_job",
    "not_a_post", "not_the_poster", "settled_before_hire", "not_a_party",
    "no_bond", "not_a_bond", "not_the_seller", "malformed"."""

    def __init__(self, code: str, message: str):
        super().__init__(f"{code}: {message}")
        self.code = code


def _refuse(code: str, message: str):
    raise ReceiptError(code, message)


@dataclass
class VerifiedTx:
    """A transaction proven to be in a block, with the part of its result
    headers commit to."""
    hash: str  # upper-case hex
    height: int
    index: int  # its place in the block
    time: int  # the block's time, Unix seconds
    code: int  # 0: every message ran. Anything else: the transaction is in the block and did nothing
    data: bytes
    gas_wanted: int
    gas_used: int
    tx: bytes
    memo: str
    timeout_height: int
    messages: List[TxMessage]
    responses: List[TxMessage]  # one per message when the transaction succeeded


# ---- payments

@dataclass
class VerifiedPayment:
    tx_hash: str
    height: int
    time: int  # the block's time, Unix seconds
    sender: str  # the first matching send's sender
    to: str
    amount: int  # everything the transaction sends to `to` in denom (from `sender` only when asked), base units
    denom: str
    memo: str


def _coins(fields: list, n: int) -> List[Tuple[str, int]]:
    out = []
    for f, _, v in fields:
        if f == n and isinstance(v, bytes):
            c = fields_of(v)
            amount = text_field(c, 2)
            if not re.fullmatch(r"[0-9]{1,78}", amount, re.ASCII):
                raise LightClientError("malformed", "a coin's amount is not a number")
            out.append((text_field(c, 1), int(amount)))
    return out


def sends_in(tx: VerifiedTx) -> List[Tuple[str, str, List[Tuple[str, int]]]]:
    """The bank sends at a transaction's top level as (from, to, coins); a send
    inside another message, such as an authz exec, is not counted."""
    out = []
    for m in tx.messages:
        if m.type_url == MSG_SEND_TYPE_URL:
            f = fields_of(m.value)
            out.append((text_field(f, 1), text_field(f, 2), _coins(f, 3)))
    return out


def payment_in(tx: VerifiedTx, to: str, amount: int, denom: str = DENOM, memo: Optional[str] = None,
               sender: Optional[str] = None) -> VerifiedPayment:
    """The payment a verified transaction makes to `to`; a ReceiptError
    "tx_failed", "no_payment", "memo_mismatch" or "underpaid" otherwise."""
    if tx.code != 0:
        _refuse("tx_failed", f"the transaction is in block {tx.height} but failed (code {tx.code}): nothing was paid")
    sends = [s for s in sends_in(tx) if s[1] == to and (not sender or s[0] == sender)]
    if not sends:
        _refuse("no_payment", f"the transaction sends nothing to {to}" + (f" from {sender}" if sender else ""))
    if memo and tx.memo != memo:
        _refuse("memo_mismatch", "the transaction carries another memo")
    paid = sum(a for s in sends for d, a in s[2] if d == denom)
    if paid < amount:
        _refuse("underpaid", f"the transaction pays {paid} {denom}, not {amount}")
    return VerifiedPayment(tx.hash, tx.height, tx.time, sends[0][0], to, paid, denom, tx.memo)


def verify_payment(light, tx_hash: str, to: str, amount: int, denom: str = DENOM, memo: Optional[str] = None,
                   sender: Optional[str] = None) -> VerifiedPayment:
    """Proves tx_hash paid `to` at least amount of denom (with memo, from
    sender, when given)."""
    return payment_in(light.verify_tx(tx_hash), to, amount, denom, memo, sender)


# ---- the notary (docs/NOTARY.md)

NOTARY_MEMO_PREFIX = "notary:v1:"
NOTARY_MAX_AGENT_LENGTH = 128
# The notary accounts Aether itself runs, by chain: what verify_notarization trusts unless told otherwise.
KNOWN_NOTARIES = {"aether-1": ["aether15aymgl76wkvlnnf5vkqe7738jp4e2dudsfyv5pmw7h8gjjcqw23qxu6v8j"]}

_HEX64 = re.compile(r"[0-9a-fA-F]{64}", re.ASCII)
_MAX_SAFE = (1 << 53) - 1


@dataclass
class VerifiedNotarization:
    valid: bool  # proof, anchored, trusted_notary and data_matches all hold
    proof: bool  # the path leads from the hash to the root
    anchored: bool  # the root's transaction is proven in a block, succeeded, and is the notary's
    trusted_notary: bool
    data_matches: bool  # the receipt is for the hash given (true when none was)
    notary: str
    height: int  # the anchoring block and its time (Unix seconds), once anchored
    time: int
    problems: List[str] = field(default_factory=list)


def _sha(b: bytes) -> bytes:
    return hashlib.sha256(b).digest()


def notary_leaf(digest: bytes, agent: str = "") -> bytes:
    """A notary leaf: SHA-256(0x00 || hash || agent)."""
    return _sha(b"\x00" + digest + agent.encode())


def notary_root_from_path(leaf: bytes, index: int, size: int, path: List[bytes]) -> Optional[bytes]:
    """The root an RFC 6962 inclusion path leads to, or None when it doesn't fit a tree of that size."""
    if size <= 0 or index < 0 or index >= size:
        return None
    fn, sn, r = index, size - 1, leaf
    for p in path:
        if sn == 0:
            return None
        if fn & 1 or fn == sn:
            r = _sha(b"\x01" + p + r)
            while not fn & 1 and fn != 0:
                fn >>= 1
                sn >>= 1
        else:
            r = _sha(b"\x01" + r + p)
        fn >>= 1
        sn >>= 1
    return r if sn == 0 else None


def parse_notary_memo(memo: str) -> Optional[Tuple[str, int]]:
    """An anchoring memo "notary:v1:<root>:<size>" as (root, size), or None."""
    if not memo.startswith(NOTARY_MEMO_PREFIX):
        return None
    root, colon, size_text = memo[len(NOTARY_MEMO_PREFIX):].partition(":")
    if not colon or not re.fullmatch(r"[0-9a-f]{64}", root, re.ASCII):
        return None
    if not re.fullmatch(r"[1-9][0-9]{0,19}", size_text, re.ASCII):
        return None
    size = int(size_text)
    if size > (1 << 64) - 1:
        return None
    return root, size


def _read_receipt(v) -> dict:
    o = json.loads(v) if isinstance(v, (str, bytes)) else v

    def uint(x) -> bool:
        return x is None or (isinstance(x, int) and not isinstance(x, bool) and 0 <= x <= _MAX_SAFE)

    def string(x) -> bool:
        return x is None or isinstance(x, str)

    path = o.get("path") if isinstance(o, dict) else None
    if (not isinstance(o, dict) or not all(uint(o.get(k)) for k in ("version", "index", "treeSize", "height"))
            or not all(string(o.get(k)) for k in ("hash", "agent", "leaf", "root", "chainId", "txHash", "notary"))
            or not (path is None or (isinstance(path, list) and all(isinstance(p, str) for p in path)))):
        _refuse("malformed", "not a notary receipt")
    return {"version": o.get("version") or 0, "hash": o.get("hash") or "", "agent": o.get("agent") or "",
            "leaf": o.get("leaf") or "", "index": o.get("index") or 0, "treeSize": o.get("treeSize") or 0,
            "path": path or [], "root": o.get("root") or "", "chainId": o.get("chainId") or "",
            "txHash": o.get("txHash") or "", "height": o.get("height") or 0, "notary": o.get("notary") or ""}


def notary_proof_problem(r: dict) -> Optional[str]:
    """What is wrong with a receipt's path from its hash to its root; None when it holds."""
    if r["version"] != 1:
        return f"receipt version {r['version']} isn't 1"
    if not _HEX64.fullmatch(r["hash"]):
        return "hash: a hash is 64 hex digits (SHA-256)"
    agent = r["agent"]
    if len(agent.encode("utf-16-le")) // 2 > NOTARY_MAX_AGENT_LENGTH:
        return f"agent is at most {NOTARY_MAX_AGENT_LENGTH} characters"
    if not re.fullmatch(r"[\x21-\x7e]*", agent):
        return "agent must be printable ASCII without spaces"
    if not _HEX64.fullmatch(r["leaf"]):
        return "leaf: a hash is 64 hex digits (SHA-256)"
    leaf = notary_leaf(bytes.fromhex(r["hash"]), agent)
    if leaf.hex() != r["leaf"].lower():
        return "the leaf isn't SHA-256(0x00 || hash || agent)"
    for i, p in enumerate(r["path"]):
        if not _HEX64.fullmatch(p):
            return f"path[{i}]: a hash is 64 hex digits (SHA-256)"
    if not _HEX64.fullmatch(r["root"]):
        return "root: a hash is 64 hex digits (SHA-256)"
    got = notary_root_from_path(leaf, r["index"], r["treeSize"], [bytes.fromhex(p) for p in r["path"]])
    if got is None:
        return "the path doesn't fit a tree of that size"
    if got.hex() != r["root"].lower():
        return "the path doesn't lead to the root"
    return None


def notary_anchor_problem(r: dict, tx: VerifiedTx) -> Optional[str]:
    """What is wrong with a verified transaction as a receipt's anchor; None when it is one."""
    if tx.code != 0:
        return f"the transaction failed (code {tx.code})"
    if tx.height != r["height"]:
        return f"the transaction is at height {tx.height}, the receipt says {r['height']}"
    memo = parse_notary_memo(tx.memo)
    if memo is None:
        return "the transaction's memo is not a notary's"
    if memo[0] != r["root"].lower() or memo[1] != r["treeSize"]:
        return "the transaction's memo names another root or size"
    if not r["notary"]:
        return "the receipt names no notary"
    if not any(s[0] == r["notary"] and s[1] == r["notary"] for s in sends_in(tx)):
        return "the transaction isn't a send from the notary to itself"
    return None


def verify_notarization(light, receipt: Union[dict, str], hash: Optional[str] = None,  # noqa: A002
                        trusted: Optional[List[str]] = None) -> VerifiedNotarization:
    """Checks a notary receipt (a dict, or its JSON) with no trust in the node:
    the path from the hash to the root, and the root's anchoring transaction,
    proven in a verified block with a successful result. valid means the hash
    existed by that block's time, as attested by a notary you trust.

    hash: the SHA-256 of the data you hold (hex); the receipt must be for it.
    trusted: the notary accounts you trust; Aether's own (KNOWN_NOTARIES) for
    this chain unless given.

    A node that says it doesn't have the transaction leaves the receipt
    unanchored: a node can always withhold. A node that serves a false
    transaction or result raises a LightClientError."""
    r = _read_receipt(receipt)
    if trusted is None:
        trusted = KNOWN_NOTARIES.get(light.chain_id, [])
    out = VerifiedNotarization(False, False, False, r["notary"] != "" and r["notary"] in trusted,
                               not hash or hash.lower() == r["hash"].lower(), r["notary"], 0, 0)
    problem = notary_proof_problem(r)
    if problem:
        out.problems.append(f"proof: {problem}")
    else:
        out.proof = True
    if r["chainId"] != light.chain_id:
        out.problems.append(f'the receipt is for chain "{r["chainId"]}", not {light.chain_id}')
    elif not r["txHash"]:
        out.problems.append("the receipt names no transaction")
    else:
        tx = None
        try:
            tx = light.verify_tx(r["txHash"])
        except LightClientError as e:
            if e.code != "tx_not_found":
                raise
            out.problems.append("the node has no such transaction")
        if tx is not None:
            problem = notary_anchor_problem(r, tx)
            if problem:
                out.problems.append(f"anchor: {problem}")
            else:
                out.anchored, out.height, out.time = True, tx.height, tx.time
    if not out.trusted_notary:
        out.problems.append(f"the notary {r['notary']} isn't one this checker trusts")
    if not out.data_matches:
        out.problems.append("the receipt is for other data than the hash given")
    out.valid = out.proof and out.anchored and out.trusted_notary and out.data_matches
    return out


# ---- escrows (x/escrow)

ESCROW_NEXT_ID_KEY = b"\x01"  # the "escrow" store's key for the id the next escrow gets


def escrow_store_key(escrow_id: int) -> bytes:
    """The "escrow" store's key for an open escrow."""
    return b"\x02" + escrow_id.to_bytes(8, "big")


@dataclass
class VerifiedEscrowState:
    existed: bool  # the chain has given this id out
    open: bool  # the chain still holds its money
    height: int  # the height whose state this is
    escrow: Optional[Escrow] = None  # its terms, while open


def _escrow_at(state, escrow_id: int) -> VerifiedEscrowState:
    out = VerifiedEscrowState(False, False, state.height)
    raw = state.get("escrow", ESCROW_NEXT_ID_KEY)
    if len(raw) not in (0, 8):
        raise LightClientError("malformed", "the escrow module's next id is not 8 bytes")
    nxt = int.from_bytes(raw, "big") if raw else 1
    if escrow_id <= 0 or escrow_id >= nxt:
        return out
    out.existed = True
    value = state.get("escrow", escrow_store_key(escrow_id))
    if not value:
        return out
    try:
        escrow = decode_escrow(value)
    except ValueError as e:
        raise LightClientError("malformed", f"the stored escrow doesn't decode: {e}") from None
    if escrow.id != escrow_id:
        raise LightClientError("malformed", "the stored escrow has another id")
    out.open, out.escrow = True, escrow
    return out


def verify_escrow(light, escrow_id: int) -> VerifiedEscrowState:
    """An escrow as the chain's state holds it, proven: open with its payer,
    payee, arbiter, amount, deadline and terms, or gone. Settled escrows are
    deleted, so the state says that one is gone, not how; the settling
    transaction says how (verify_escrow_settlement).

    "unprovable_absence" (a LightClientError): the escrow is gone and no
    escrow with a higher id is open. x/escrow keeps index entries with empty
    values after its escrows, and ICS-23 can't prove a key absent next to an
    empty value (docs/VERIFIED-RECEIPTS.md)."""
    return _escrow_at(light.state_snapshot(), escrow_id)


@dataclass
class CreatedEscrow:
    """An escrow a transaction made: its terms as asked, and the id the chain gave it."""
    escrow: Escrow
    tx_hash: str
    time: int  # the creating block's time, Unix seconds
    index: int  # the transaction's place in its block


_MSG_CREATE_ESCROW_RESPONSE_TYPE_URL = "/aether.escrow.v1.MsgCreateEscrowResponse"
_ON_EXPIRY_NAMES = ["ON_EXPIRY_UNSPECIFIED", "ON_EXPIRY_REFUND", "ON_EXPIRY_RELEASE"]


def escrows_created_in(tx: VerifiedTx) -> List[CreatedEscrow]:
    """The escrows a verified transaction made, in order; a ReceiptError
    "tx_failed" or "no_escrow_created" otherwise."""
    if tx.code != 0:
        _refuse("tx_failed", f"the transaction is in block {tx.height} but failed (code {tx.code}): no escrow was made")
    out = []
    for i, m in enumerate(tx.messages):
        if m.type_url != MSG_CREATE_ESCROW_TYPE_URL:
            continue
        resp = tx.responses[i] if i < len(tx.responses) else None
        if resp is None or resp.type_url != _MSG_CREATE_ESCROW_RESPONSE_TYPE_URL:
            raise LightClientError("malformed", "the result has no response for the escrow message")
        try:
            f, rf = fields_of(m.value), fields_of(resp.value)
        except ValueError as e:
            raise LightClientError("malformed", f"the escrow message doesn't decode: {e}") from None
        expires = uint_field(f, 5)
        if expires >= 1 << 63:
            expires -= 1 << 64
        code = uint_field(f, 6)
        out.append(CreatedEscrow(
            Escrow(uint_field(rf, 1), text_field(f, 1), text_field(f, 2), text_field(f, 3), _coins(f, 4), expires,
                   on_expiry_of(_ON_EXPIRY_NAMES[code] if code < len(_ON_EXPIRY_NAMES) else ""), text_field(f, 7),
                   tx.height),
            tx.hash, tx.time, tx.index))
    if not out:
        _refuse("no_escrow_created", "the transaction makes no escrow")
    return out


def verify_escrow_created(light, tx_hash: str) -> List[CreatedEscrow]:
    """The escrows tx_hash made, each with the id the chain gave it (from the
    transaction's proven result)."""
    return escrows_created_in(light.verify_tx(tx_hash))


@dataclass
class VerifiedSettlement:
    id: int
    outcome: str  # "released": paid to the payee. "refunded": back to the payer
    by: str  # x/escrow lets only the payer or the arbiter release, and only the payee or the arbiter refund
    tx_hash: str
    height: int
    time: int
    index: int


def settlement_in(tx: VerifiedTx, escrow_id: int) -> VerifiedSettlement:
    """The settlement of escrow_id in a verified transaction; a ReceiptError
    "tx_failed" or "no_settlement" otherwise."""
    if tx.code != 0:
        _refuse("tx_failed", f"the transaction is in block {tx.height} but failed (code {tx.code}): nothing was settled")
    for m in tx.messages:
        if m.type_url not in (MSG_RELEASE_ESCROW_TYPE_URL, MSG_REFUND_ESCROW_TYPE_URL):
            continue
        try:
            f = fields_of(m.value)
        except ValueError as e:
            raise LightClientError("malformed", f"the settling message doesn't decode: {e}") from None
        if uint_field(f, 2) != escrow_id:
            continue
        return VerifiedSettlement(escrow_id, "released" if m.type_url == MSG_RELEASE_ESCROW_TYPE_URL else "refunded",
                                  text_field(f, 1), tx.hash, tx.height, tx.time, tx.index)
    _refuse("no_settlement", f"the transaction doesn't settle escrow {escrow_id}")


def verify_escrow_settlement(light, tx_hash: str, escrow_id: int) -> VerifiedSettlement:
    """How tx_hash settled escrow_id: released or refunded, and by whom. A
    successful release or refund of an id can happen only once and only while
    the escrow is open, so this is the escrow's outcome. Escrows settled at
    their deadline have no transaction: see verify_job_outcome."""
    return settlement_in(light.verify_tx(tx_hash), escrow_id)


# ---- the job board (docs/JOBS.md)

@dataclass
class VerifiedJobOutcome:
    job_id: str
    escrow_id: int
    buyer: str
    seller: str
    arbiter: str
    amount: List[Tuple[str, int]]
    on_expiry: str
    # released-by-buyer, released-by-arbiter, refunded-by-seller, refunded-by-arbiter: proven by the settling
    # transaction. open: the chain still holds the money. gone: the chain no longer holds it and no settling
    # transaction was given, so how it ended is not proven (at its deadline it went the way on_expiry says, unless
    # someone settled it first).
    outcome: str
    hired_height: int
    hired_time: int
    poster: Optional[str] = None  # from the post, when given
    spec_hash: Optional[str] = None
    settled_height: Optional[int] = None
    settled_time: Optional[int] = None
    settled_by: Optional[str] = None


def _before(a, b) -> bool:
    return (a.height, a.index) < (b.height, b.index)


def verify_job_outcome(light, hire_tx: str, job_id: Optional[str] = None, post_tx: Optional[str] = None,
                       settle_tx: Optional[str] = None) -> VerifiedJobOutcome:
    """A hire's outcome on the job board, with no trust in the node: who hired
    whom for which job and how much (from the hire's transaction and the id in
    its result), and how it ended.

    hire_tx: the transaction that made the hire's escrow (terms "job:<id>").
    job_id: the job, when the transaction holds more than one hire. post_tx:
    the job's post, which proves who posted it and the spec's hash.
    settle_tx: the transaction that released or refunded the hire; without it
    the chain's state is read instead.

    ReceiptError codes: "no_hire", "not_the_job", "not_a_post",
    "not_the_poster", "no_settlement", "tx_failed", "settled_before_hire",
    "not_a_party"."""
    hire_txn = light.verify_tx(hire_tx)
    hire = None
    for c in escrows_created_in(hire_txn):
        terms = c.escrow.terms
        if terms.startswith(TERMS_PREFIX) and valid_job_id(terms[len(TERMS_PREFIX):]) and (
                not job_id or job_id == terms[len(TERMS_PREFIX):]):
            hire = c.escrow
            break
    if hire is None:
        _refuse("no_hire", "the transaction makes no escrow for " + (f"job {job_id}" if job_id else "a job"))
    out = VerifiedJobOutcome(hire.terms[len(TERMS_PREFIX):], hire.id, hire.payer, hire.payee, hire.arbiter, hire.amount,
                             hire.on_expiry, "open", hire_txn.height, hire_txn.time)
    if post_tx:
        post = light.verify_tx(post_tx)
        if post.code != 0:
            _refuse("tx_failed", "the post's transaction failed")
        if post.hash.lower()[:16] != out.job_id:
            _refuse("not_the_job", f"the post is job {post.hash.lower()[:16]}, not {out.job_id}")
        spec_hash = post.memo[len(POST_PREFIX):] if post.memo.startswith(POST_PREFIX) else ""
        send = next((s for s in sends_in(post)
                     if s[1] == JOB_BOARD_ADDRESS and sum(a for d, a in s[2] if d == DENOM) >= 1), None)
        if not valid_hash(spec_hash) or send is None:
            _refuse("not_a_post", "the transaction is not a job's post")
        if send[0] != out.buyer:
            _refuse("not_the_poster", "the hire's payer is not the job's poster")
        if not _before(post, hire_txn):
            _refuse("not_a_post", "the post comes after the hire")
        out.poster, out.spec_hash = send[0], spec_hash
    if settle_tx:
        s = settlement_in(light.verify_tx(settle_tx), hire.id)
        if not _before(hire_txn, s):
            _refuse("settled_before_hire", "the settling transaction comes before the hire")
        if s.outcome == "released" and s.by == out.buyer:
            out.outcome = "released-by-buyer"
        elif s.outcome == "released" and out.arbiter and s.by == out.arbiter:
            out.outcome = "released-by-arbiter"
        elif s.outcome == "refunded" and s.by == out.seller:
            out.outcome = "refunded-by-seller"
        elif s.outcome == "refunded" and out.arbiter and s.by == out.arbiter:
            out.outcome = "refunded-by-arbiter"
        else:
            _refuse("not_a_party", "the escrow was settled by an account that is none of its parties")
        out.settled_height, out.settled_time, out.settled_by = s.height, s.time, s.by
        return out
    state = _escrow_at(light.state_snapshot(), hire.id)
    if state.open:
        out.outcome = "open"
    elif state.existed:
        out.outcome = "gone"
    else:
        raise LightClientError("malformed", "the chain's state has never given out the id the transaction's result names")
    return out


# ---- bonds (docs/JOBS.md, "Bonds")

@dataclass
class VerifiedBond:
    escrow_id: int
    seller: str
    uaeth: int  # what the bond holds now: less than it was posted with if an arbiter took from it
    unlocks_at: int  # Unix seconds: what is left goes back to the seller then, not before
    arbiters: List[str]  # whose refund of a hire of this seller pays the buyer from it. None: nothing can take it
    created_height: int
    height: int  # the height whose state this is


def verify_bond(light, escrow_id: int, seller: Optional[str] = None) -> VerifiedBond:
    """A seller's bond as the chain holds it now, proven: an open escrow from
    the seller to the job board's keyless address, no arbiter, refunded at its
    deadline, with bond terms. ReceiptError codes: "no_bond" (no open escrow
    with that id), "not_a_bond" (an escrow of another shape: its money isn't
    locked against its payer), "not_the_seller"."""
    state = _escrow_at(light.state_snapshot(), escrow_id)
    e = state.escrow
    if not state.open or e is None:
        _refuse("no_bond", f"no escrow {escrow_id} is open")
    uaeth = sum(a for d, a in e.amount if d == DENOM)
    terms = parse_bond_terms(e.terms)
    if (terms is None or terms[0] != e.payer or e.payee != JOB_BOARD_ADDRESS or e.arbiter != ""
            or e.on_expiry != "refund" or uaeth <= 0):
        _refuse("not_a_bond", f"escrow {escrow_id} is not shaped as its payer's bond")
    if seller and seller != e.payer:
        _refuse("not_the_seller", f"escrow {escrow_id} is {e.payer}'s bond")
    return VerifiedBond(e.id, e.payer, uaeth, e.expires_at, terms[1], e.created_height, state.height)
