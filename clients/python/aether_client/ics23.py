"""ICS-23 proofs as the Cosmos SDK's stores give them (abci_query with
prove=true): a key's value, or its absence, in one module's IAVL tree, and that
tree's root in the app hash. A port of cosmos/ics23 (Go, v0.11) for the two
tree shapes the SDK uses, and of the SDK store's own check of the two steps;
clients/testdata/lightclient.json holds it to both.
"""

import base64
import hashlib
import re
from dataclasses import dataclass, field
from typing import List, Optional

from .tendermint import LightClientError


def _invalid(message: str):
    raise LightClientError("invalid_proof", message)


@dataclass
class _Leaf:
    hash: int
    prehash_key: int
    prehash_value: int
    length: int
    prefix: bytes


@dataclass
class _Inner:
    hash: int
    prefix: bytes
    suffix: bytes


@dataclass
class _Existence:
    key: bytes
    value: bytes
    leaf: Optional[_Leaf]
    path: List[_Inner]


@dataclass
class _NonExistence:
    key: bytes
    left: Optional[_Existence]
    right: Optional[_Existence]


@dataclass
class _Spec:
    """The shape a tree's proofs must have, so a proof can't pass an inner node off as a leaf."""
    iavl: bool
    min_prefix: int
    max_prefix: int
    child_size: int


# HashOp SHA256 = 1, NO_HASH = 0; LengthOp VAR_PROTO = 1. Both specs: a leaf is
# sha256(prefix | len(key) | key | len(sha256(value)) | sha256(value)), an
# inner node sha256(prefix | child | suffix), two children.
_SHA256, _NO_HASH, _VAR_PROTO = 1, 0, 1
_IAVL = _Spec(True, 4, 12, 33)  # one module's store: an IAVL tree
_SIMPLE = _Spec(False, 1, 1, 32)  # the stores' roots under the app hash: a simple Merkle tree
_MAX_DEPTH = 128


def _read_message(buf: bytes, fields: dict, repeated: int = -1):
    """Reads one protobuf message of a proof, strictly: (bytes by field, numbers
    by field). fields maps each known field to its wire type (0 a number, 2
    length-delimited) and repeated names the one field that may come more than
    once. Go's decoder refuses a cut-off message, field number 0 and a known
    field in another wire type; this one also refuses a field given twice (Go
    merges them) and numbers past 32 bits (Go truncates them), so whatever is
    read here, Go reads the same."""
    blobs, nums = {}, {}
    i = 0

    def varint() -> int:
        nonlocal i
        x = 0
        for n in range(11):
            if i >= len(buf):
                _invalid("the proof is cut short")
            if n >= 10:
                _invalid("a number in the proof is too long")
            b = buf[i]
            i += 1
            x |= (b & 0x7F) << (7 * n)
            if not b & 0x80:
                return x & ((1 << 64) - 1)

    while i < len(buf):
        key = varint()
        if key >= 1 << 32:
            _invalid("a field number in the proof is too large")
        fld, wire = key >> 3, key & 7
        if fld == 0:
            _invalid("the proof has a field numbered 0")
        want = fields.get(fld)
        if want is not None and want != wire:
            _invalid(f"field {fld} of the proof is of the wrong kind")
        if want is not None and fld != repeated and (fld in blobs or fld in nums):
            _invalid(f"field {fld} of the proof is given twice")
        if wire == 0:
            v = varint()
            if want is None:
                continue
            if v >= 1 << 31:
                _invalid(f"field {fld} of the proof is out of range")
            nums[fld] = v
        elif wire == 2:
            n = varint()
            if n > len(buf) - i:
                _invalid("the proof is cut short")
            value = buf[i:i + n]
            i += n
            if want is not None:
                blobs.setdefault(fld, []).append(value)
        elif wire in (1, 5):
            i += 8 if wire == 1 else 4
            if i > len(buf):
                _invalid("the proof is cut short")
        else:
            _invalid(f"the proof has a field of kind {wire}")
    return blobs, nums


def _one(blobs: dict, n: int) -> Optional[bytes]:
    """Field n's bytes, or None when the field isn't there (empty is still there)."""
    got = blobs.get(n)
    return got[0] if got else None


def _decode_existence(buf: bytes) -> _Existence:
    blobs, _ = _read_message(buf, {1: 2, 2: 2, 3: 2, 4: 2}, 4)
    leaf = None
    lb = _one(blobs, 3)
    if lb is not None:  # an empty leaf is a leaf, and refused as one
        lblobs, lnums = _read_message(lb, {1: 0, 2: 0, 3: 0, 4: 0, 5: 2})
        leaf = _Leaf(lnums.get(1, 0), lnums.get(2, 0), lnums.get(3, 0), lnums.get(4, 0), _one(lblobs, 5) or b"")
    path = []
    for v in blobs.get(4, []):
        iblobs, inums = _read_message(v, {1: 0, 2: 2, 3: 2})
        path.append(_Inner(inums.get(1, 0), _one(iblobs, 2) or b"", _one(iblobs, 3) or b""))
    return _Existence(_one(blobs, 1) or b"", _one(blobs, 2) or b"", leaf, path)


def _decode_proof(buf: bytes):
    """(existence, non_existence): one of them set."""
    blobs, _ = _read_message(buf, {1: 2, 2: 2, 3: 2, 4: 2})
    # Batch and compressed proofs (3 and 4): the SDK's stores don't give them.
    if 3 in blobs or 4 in blobs:
        _invalid("a batch or compressed proof: not what a store gives")
    exist, non = _one(blobs, 1), _one(blobs, 2)
    if exist is not None and non is not None:
        _invalid("a proof of both existence and absence")
    if exist is not None:
        return _decode_existence(exist), None
    if non is not None:
        nblobs, _ = _read_message(non, {1: 2, 2: 2, 3: 2})
        left, right = _one(nblobs, 2), _one(nblobs, 3)
        return None, _NonExistence(_one(nblobs, 1) or b"", _decode_existence(left) if left is not None else None,
                                   _decode_existence(right) if right is not None else None)
    _invalid("not an existence or non-existence proof")


def _length_prefix(n: int) -> bytes:
    out = bytearray()
    while n >= 0x80:
        out.append((n & 0x7F) | 0x80)
        n >>= 7
    out.append(n)
    return bytes(out)


def _check_iavl_prefix(prefix: bytes, layer: int) -> None:
    """IAVL nodes begin with three varints (height, size, version); a leaf has
    nothing after them, an inner node one child-length byte or a whole 34-byte
    left child. ics23's validateIavlOps."""
    at = 0
    values = []
    for _ in range(3):
        x = shift = n = 0
        while True:
            if at >= len(prefix) or n >= 10:
                _invalid("a node's prefix is cut short")
            b = prefix[at]
            at += 1
            n += 1
            x |= (b & 0x7F) << shift
            if not b & 0x80:
                # Go's binary.ReadVarint: a tenth byte above 1 no longer fits 64 bits.
                if n == 10 and b > 1:
                    _invalid("a number in a node's prefix is too large")
                break
            shift += 7
        v = (x >> 1) ^ -(x & 1)  # zigzag, as Go's binary.ReadVarint
        if v < 0:
            _invalid("a node's prefix holds a negative number")
        values.append(v)
    if values[0] < layer:
        _invalid("a node's height is below its place in the proof")
    rest = len(prefix) - at
    if (rest != 0) if layer == 0 else (rest not in (1, 34)):
        _invalid("a node's prefix has the wrong length")


def _check_existence(spec: _Spec, p: _Existence) -> None:
    leaf = p.leaf
    if leaf is None:
        _invalid("an existence proof has no leaf")
    if spec.iavl:
        _check_iavl_prefix(leaf.prefix, 0)
    if (leaf.hash, leaf.prehash_key, leaf.prehash_value, leaf.length) != (_SHA256, _NO_HASH, _SHA256, _VAR_PROTO):
        _invalid("the leaf isn't hashed as this store hashes leaves")
    if not leaf.prefix or leaf.prefix[0] != 0:
        _invalid("the leaf doesn't begin as a leaf")
    if len(p.path) > _MAX_DEPTH:
        _invalid("the proof is too deep")
    for i, inner in enumerate(p.path):
        if inner.hash != _SHA256:
            _invalid("an inner node isn't hashed with SHA-256")
        if spec.iavl:
            _check_iavl_prefix(inner.prefix, i + 1)
        if inner.prefix and inner.prefix[0] == 0:
            _invalid("an inner node begins as a leaf")
        if len(inner.prefix) < spec.min_prefix:
            _invalid("an inner node's prefix is too short")
        if len(inner.prefix) > spec.max_prefix + spec.child_size:
            _invalid("an inner node's prefix is too long")
        if len(inner.suffix) % spec.child_size:
            _invalid("an inner node's suffix is malformed")


def _root_of(p: _Existence) -> bytes:
    if not p.key:
        _invalid("a leaf needs a key")
    if not p.value:
        _invalid("a leaf needs a value")
    vh = hashlib.sha256(p.value).digest()
    node = hashlib.sha256(p.leaf.prefix + _length_prefix(len(p.key)) + p.key + _length_prefix(len(vh)) + vh).digest()
    for inner in p.path:
        node = hashlib.sha256(inner.prefix + node + inner.suffix).digest()
    return node


def _verify_existence(spec: _Spec, p: _Existence, key: bytes, value: bytes) -> bytes:
    """The root of the tree in which key holds value, or a raise if the proof doesn't show it."""
    _check_existence(spec, p)
    if p.key != key:
        _invalid("the proof is for another key")
    if p.value != value:
        _invalid("the proof is for another value")
    return _root_of(p)


def _has_padding(spec: _Spec, op: _Inner, branch: int) -> bool:
    # Which child an inner node's proven child is: by how much sits before it
    # (the node's own prefix, plus the left child when the proven one is right).
    before = branch * spec.child_size
    return (before + spec.min_prefix <= len(op.prefix) <= before + spec.max_prefix
            and len(op.suffix) == (1 - branch) * spec.child_size)


def _branch_of(spec: _Spec, op: _Inner) -> int:
    for branch in (0, 1):
        if _has_padding(spec, op, branch):
            return branch
    return -1


def _all_on_branch(spec: _Spec, path: List[_Inner], branch: int) -> bool:
    return all(_has_padding(spec, op, branch) for op in path)


def _are_neighbours(spec: _Spec, left: List[_Inner], right: List[_Inner]) -> bool:
    """Whether left and right are next to each other in the tree: nothing can sit between them."""
    li, ri = len(left) - 1, len(right) - 1
    # Drop the part of the two paths that is shared, from the root down.
    while li >= 0 and ri >= 0 and left[li].prefix == right[ri].prefix and left[li].suffix == right[ri].suffix:
        li -= 1
        ri -= 1
    if li < 0 or ri < 0:
        return False
    # Where they part, left goes left and right goes right...
    lb, rb = _branch_of(spec, left[li]), _branch_of(spec, right[ri])
    if lb < 0 or rb < 0 or rb != lb + 1:
        return False
    # ...and below that, left keeps right and right keeps left.
    return _all_on_branch(spec, left[:li], 1) and _all_on_branch(spec, right[:ri], 0)


def _verify_non_existence(spec: _Spec, p: _NonExistence, key: bytes) -> bytes:
    """The root of the tree that has no key, or a raise if the proof doesn't show that."""
    left, right = p.left, p.right
    if left is None and right is None:
        _invalid("an absence proof needs a neighbour")
    for n in (left, right):
        # ICS-23 can't hash a leaf with an empty value, so a neighbour that has
        # one can't be checked: the absence can't be proven (to the Go verifier either).
        if n is not None and not n.value:
            raise LightClientError("unprovable_absence", "the neighbouring key in the store has an empty value, which "
                                                         "ICS-23 can't prove: this absence can't be verified")
    one = left if left is not None else right
    root = _verify_existence(spec, one, one.key, one.value)
    if left is not None and right is not None and _verify_existence(spec, right, right.key, right.value) != root:
        _invalid("the two neighbours are from different trees")
    if right is not None and key >= right.key:
        _invalid("the key is not before its right neighbour")
    if left is not None and key <= left.key:
        _invalid("the key is not after its left neighbour")
    if left is None:
        if not _all_on_branch(spec, right.path, 0):
            _invalid("with no left neighbour, the right one must be the first key")
    elif right is None:
        if not _all_on_branch(spec, left.path, 1):
            _invalid("with no right neighbour, the left one must be the last key")
    elif not _are_neighbours(spec, left.path, right.path):
        _invalid("the two neighbours are not next to each other")
    return root


@dataclass
class ProofOp:
    """One step of a store proof, as abci_query returns it (proofOps.ops)."""
    type: str
    key: bytes
    data: bytes


@dataclass
class StoreProof:
    """What a node answered for one key of one store, with its proof. height is
    the height of the state read: proven by the app hash in the header at
    height+1. value is empty when the key holds nothing."""
    height: int
    key: bytes
    value: bytes
    ops: List[ProofOp] = field(default_factory=list)


def parse_store_proof(response) -> StoreProof:
    """Reads the `response` of an abci_query made with prove=true."""
    if not isinstance(response, dict):
        _invalid("the response is not an object")
    if response.get("code") or 0:
        _invalid(f"the node answered with an error: {response.get('log') or response.get('code')}")

    def b64(v, what):
        if v is None or v == "":
            return b""
        if not isinstance(v, str):
            _invalid(f"{what} is not base64")
        try:
            return base64.b64decode(v, validate=True)
        except Exception:
            _invalid(f"{what} is not base64")

    proof_ops = response.get("proofOps")
    if not isinstance(proof_ops, dict) or not isinstance(proof_ops.get("ops"), list):
        _invalid("the node gave no proof")
    ops = []
    for i, o in enumerate(proof_ops["ops"]):
        if not isinstance(o, dict):
            _invalid(f"proof step {i} is not an object")
        if not isinstance(o.get("type"), str):
            _invalid(f"proof step {i} has no type")
        ops.append(ProofOp(o["type"], b64(o.get("key"), f"proof step {i} key"), b64(o.get("data"), f"proof step {i}")))
    height = response.get("height")
    if not isinstance(height, str) or not re.fullmatch(r"[0-9]{1,16}", height):
        _invalid("the response has no height")
    return StoreProof(int(height), b64(response.get("key"), "key"), b64(response.get("value"), "value"), ops)


def verify_store_proof(app_hash: bytes, store: str, key: bytes, proof: StoreProof) -> None:
    """Checks what a node answered for key in the store named store against
    app_hash (the app hash in the header one above the proof's height): that the
    key holds proof.value there, or, when the value is empty, that the key
    holds nothing. Raises a LightClientError ("invalid_proof", or
    "unprovable_absence") otherwise. Two steps, as the SDK's store checks them:
    the key in the module's IAVL tree, then that tree's root, under the store's
    name, in the app hash."""
    if len(app_hash) != 32:
        _invalid("the app hash is not 32 bytes")
    if not key:
        _invalid("an empty key")
    if proof.key != key:
        _invalid("the node answered for another key")
    if len(proof.ops) != 2 or proof.ops[0].type != "ics23:iavl" or proof.ops[1].type != "ics23:simple":
        _invalid("the proof is not a store proof (an IAVL step, then the app hash step)")
    name = store.encode()
    if proof.ops[0].key != key:
        _invalid("the proof's first step is for another key")
    if proof.ops[1].key != name:
        _invalid(f"the proof is not for the {store} store")
    exist, non = _decode_proof(proof.ops[0].data)
    if proof.value:
        if exist is None:
            _invalid("the node gave a value with a proof of absence")
        store_root = _verify_existence(_IAVL, exist, key, proof.value)
    else:
        if non is None:
            _invalid("the node gave no value, and no proof of absence")
        store_root = _verify_non_existence(_IAVL, non, key)
    exist, _ = _decode_proof(proof.ops[1].data)
    if exist is None:
        _invalid("the app hash step is not an existence proof")
    if _verify_existence(_SIMPLE, exist, name, store_root) != app_hash:
        _invalid("the proof leads to another app hash")
