"""A transaction in a block, and its result, checked against headers
(docs/VERIFIED-RECEIPTS.md). CometBFT v0.38 commits to both:

  - a header's data_hash is the Merkle root of the SHA-256 of each
    transaction in its block, so a node's /tx?prove=true proof shows a
    transaction is in the block at that height;
  - the *next* header's last_results_hash is the Merkle root of each
    transaction's result, of which only code, data, gas_wanted and gas_used
    are hashed. Events, the log, info and the codespace are in no hash a
    header carries: a node can serve any it likes, so nothing here reads
    them.

The rules follow CometBFT's types/tx.go (TxProof.Validate),
crypto/merkle/proof.go and types/results.go; shared vectors in
clients/testdata/receipts.json hold this to the Go code.
"""

import base64
import hashlib
import re
from dataclasses import dataclass
from typing import List, Optional, Tuple

from .proto import read_fields
from .tendermint import LightClientError, from_hex, merkle_root

_INT64_MAX = (1 << 63) - 1
_INT64_MIN = -(1 << 63)
_MAX_SAFE = (1 << 53) - 1


def _fail(code: str, message: str):
    raise LightClientError(code, message)


def _obj(v, what: str) -> dict:
    if not isinstance(v, dict):
        _fail("malformed", f"{what} is not an object")
    return v


def _int64(v, what: str) -> int:
    """A 64-bit integer as CometBFT's JSON writes it: a string, or a number."""
    if isinstance(v, int) and not isinstance(v, bool) and abs(v) <= _MAX_SAFE:
        v = str(v)
    if not isinstance(v, str) or not re.fullmatch(r"-?[0-9]{1,19}", v, re.ASCII):
        _fail("malformed", f"{what} is not an integer")
    n = int(v)
    if n > _INT64_MAX or n < _INT64_MIN:
        _fail("malformed", f"{what} is out of range")
    return n


def _b64(v, what: str) -> bytes:
    if v is None or v == "":
        return b""
    if not isinstance(v, str):
        _fail("malformed", f"{what} is not base64")
    try:
        return base64.b64decode(v, validate=True)
    except Exception:
        _fail("malformed", f"{what} is not base64")


def _sha(b: bytes) -> bytes:
    return hashlib.sha256(b).digest()


@dataclass
class TxInclusionProof:
    """What a node answers to /tx?prove=true: the transaction and its Merkle
    proof in the block's data hash."""
    height: int  # the height the node says the transaction is at
    tx: bytes  # the transaction's bytes
    root_hash: bytes  # the root the proof leads to: must be the header's data hash
    total: int  # how many transactions the block has
    index: int  # which one this is
    leaf_hash: bytes
    aunts: List[bytes]


def parse_tx_proof(result) -> TxInclusionProof:
    """Reads the result of the RPC's `tx` method called with prove=true. The
    node's own tx_result is not read."""
    r = _obj(result, "the tx answer")
    height = _int64(r.get("height"), "height")
    if height < 1 or height > _MAX_SAFE:
        _fail("malformed", "height is out of range")
    outer = _obj(r.get("proof"), "proof")
    inner = _obj(outer.get("proof"), "proof.proof")
    if not isinstance(outer.get("root_hash"), str):
        _fail("malformed", "proof.root_hash is not hex")
    aunts = inner.get("aunts")
    if aunts is None:
        aunts = []
    if not isinstance(aunts, list):
        _fail("malformed", "proof.proof.aunts is not a list")
    total, index = inner.get("total"), inner.get("index")
    return TxInclusionProof(
        height=height,
        tx=_b64(outer.get("data"), "proof.data"),
        root_hash=from_hex(outer["root_hash"]),
        total=_int64("0" if total is None else total, "proof.proof.total"),
        index=_int64("0" if index is None else index, "proof.proof.index"),
        leaf_hash=_b64(inner.get("leaf_hash"), "proof.proof.leaf_hash"),
        aunts=[_b64(a, f"proof.proof.aunts[{i}]") for i, a in enumerate(aunts)],
    )


def _root_from_aunts(index: int, total: int, leaf: bytes, aunts: List[bytes]) -> Optional[bytes]:
    """CometBFT's computeHashFromAunts: the root a proof leads to, or None when
    its shape doesn't fit index and total."""
    if index >= total or index < 0 or total <= 0:
        return None
    if total == 1:
        return leaf if not aunts else None
    if not aunts:
        return None
    left = 1  # the largest power of two below total: where CometBFT's tree splits
    while left * 2 < total:
        left *= 2
    if index < left:
        l = _root_from_aunts(index, left, leaf, aunts[:-1])
        return None if l is None else _sha(b"\x01" + l + aunts[-1])
    r = _root_from_aunts(index - left, total - left, leaf, aunts[:-1])
    return None if r is None else _sha(b"\x01" + aunts[-1] + r)


def verify_tx_proof(data_hash: bytes, proof: TxInclusionProof) -> None:
    """Checks that proof shows its transaction in the block whose header has
    data_hash, at proof.index of proof.total. Raises a LightClientError:
    "data_hash_mismatch" when the proof is for another root,
    "invalid_tx_proof" when it doesn't lead to its own.

    As CometBFT's TxProof.Validate, it takes the proof's word for total: the
    last of five transactions has the same one-step proof as the second of
    two. A caller that pairs the transaction with a result by index must also
    know how many transactions the block has; LightClient.verify_tx takes
    that from the block's results, which the next header fixes."""
    if proof.root_hash != data_hash:
        _fail("data_hash_mismatch", "the proof is for another list of transactions than the block's")
    if proof.index < 0:
        _fail("invalid_tx_proof", "the proof's index is negative")
    if proof.total <= 0:
        _fail("invalid_tx_proof", "the proof's total is not positive")
    if proof.leaf_hash != _sha(b"\x00" + _sha(proof.tx)):
        _fail("invalid_tx_proof", "the proof's leaf is not this transaction")
    root = _root_from_aunts(proof.index, proof.total, proof.leaf_hash, proof.aunts)
    if root is None or root != proof.root_hash:
        _fail("invalid_tx_proof", "the proof doesn't lead to the block's data hash")


@dataclass
class ExecResult:
    """The part of a transaction's result that headers commit to."""
    code: int  # 0 when every message ran; anything else and nothing the transaction asked for happened
    data: bytes  # the messages' responses (a TxMsgData), when the transaction succeeded
    gas_wanted: int
    gas_used: int


def parse_block_results(result) -> Tuple[int, List[ExecResult]]:
    """Reads the result of the RPC's `block_results` method into (height,
    results): only what is hashed is kept."""
    r = _obj(result, "the block_results answer")
    height = _int64(r.get("height"), "height")
    if height < 1 or height > _MAX_SAFE:
        _fail("malformed", "height is out of range")
    raw = r.get("txs_results")
    if raw is None:
        raw = []
    if not isinstance(raw, list):
        _fail("malformed", "txs_results is not a list")
    out = []
    for i, item in enumerate(raw):
        o = _obj(item, f"txs_results[{i}]")
        code = o.get("code")
        if code is None:
            code = 0
        if not isinstance(code, int) or isinstance(code, bool) or code < 0 or code > 0xFFFFFFFF:
            _fail("malformed", f"txs_results[{i}].code is not a result code")
        wanted, used = o.get("gas_wanted"), o.get("gas_used")
        out.append(ExecResult(code, _b64(o.get("data"), f"txs_results[{i}].data"),
                              _int64("0" if wanted is None else wanted, f"txs_results[{i}].gas_wanted"),
                              _int64("0" if used is None else used, f"txs_results[{i}].gas_used")))
    return height, out


def _varint(n: int) -> bytes:
    n &= (1 << 64) - 1
    out = bytearray()
    while n >= 0x80:
        out.append((n & 0x7F) | 0x80)
        n >>= 7
    out.append(n)
    return bytes(out)


def encode_result(r: ExecResult) -> bytes:
    """A result as CometBFT hashes it: an ExecTxResult holding only code (1),
    data (2), gas_wanted (5) and gas_used (6)."""
    out = b""
    if r.code != 0:
        out += b"\x08" + _varint(r.code)
    if r.data:
        out += b"\x12" + _varint(len(r.data)) + r.data
    if r.gas_wanted != 0:
        out += b"\x28" + _varint(r.gas_wanted)
    if r.gas_used != 0:
        out += b"\x30" + _varint(r.gas_used)
    return out


def results_hash(results: List[ExecResult]) -> bytes:
    """What the next header's last_results_hash must be for a block with these results."""
    return merkle_root([encode_result(r) for r in results])


@dataclass
class TxMessage:
    """One message of a transaction, or one message's response: its type and
    its protobuf bytes."""
    type_url: str
    value: bytes


def fields_of(buf: bytes) -> list:
    return list(read_fields(buf))


def bytes_field(fields: list, n: int) -> bytes:
    """The first field n, when it holds bytes; empty otherwise."""
    for f, _, v in fields:
        if f == n:
            return v if isinstance(v, bytes) else b""
    return b""


def uint_field(fields: list, n: int) -> int:
    """The first field n, when it holds a number; 0 otherwise."""
    for f, _, v in fields:
        if f == n:
            return v if isinstance(v, int) else 0
    return 0


def text_field(fields: list, n: int) -> str:
    return bytes_field(fields, n).decode("utf-8", "replace")


def _anys(fields: list, n: int) -> List[TxMessage]:
    out = []
    for f, _, v in fields:
        if f == n and isinstance(v, bytes):
            a = fields_of(v)
            out.append(TxMessage(text_field(a, 1), bytes_field(a, 2)))
    return out


def decode_tx_body(tx: bytes) -> Tuple[List[TxMessage], str, int]:
    """What a transaction's bytes say: its messages, memo and timeout height."""
    try:
        body = fields_of(bytes_field(fields_of(tx), 1))
        return _anys(body, 1), text_field(body, 2), uint_field(body, 3)
    except ValueError as e:
        _fail("malformed", f"the transaction doesn't decode: {e}")


def decode_msg_responses(data: bytes) -> List[TxMessage]:
    """The responses in a successful result's data (a TxMsgData): one per message, in order."""
    try:
        return _anys(fields_of(data), 2)
    except ValueError as e:
        _fail("malformed", f"the result's data doesn't decode: {e}")
