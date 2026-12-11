"""Native Aether mining, as the chain checks it (x/pow; package miner in Go): the header a miner
hashes, its scrypt hash, and the MsgSubmitPoW that claims it. Tested against
clients/testdata/pow.json.

A header is mined against a recent block (its height, its hash and the difficulty recorded
there), and the chain takes it while that block is at most recency_window blocks old, one
native submission a block."""

import hashlib
import struct
from dataclasses import dataclass, replace
from typing import Tuple

from .proto import Writer

MSG_SUBMIT_POW_TYPE_URL = "/aether.pow.v1.MsgSubmitPoW"

#: The 32 bytes every Aether miner puts in a header's merkle root (the chain doesn't read it).
MERKLE_ROOT = b"merkleplaceholder000000000000000"

_MAX_TARGET = (1 << 256) - 1
_U64 = (1 << 64) - 1


@dataclass
class MiningHeader:
    height: int
    timestamp: int
    prev_hash: bytes
    merkle_root: bytes
    nonce: int
    difficulty: int
    miner: bytes  # the submitting account's address bytes


@dataclass
class Work:
    """What a header is mined against."""
    chain_id: str
    height: int
    hash: str  # hex
    difficulty: str  # decimal
    recency_window: int
    target: str  # hex


def header_bytes(h: MiningHeader) -> bytes:
    """The header as the chain hashes it: integers 8-byte little-endian, then the miner's address."""
    return (struct.pack("<QQ", h.height & _U64, h.timestamp & _U64) + h.prev_hash + h.merkle_root
            + struct.pack("<QQ", h.nonce & _U64, h.difficulty & _U64) + h.miner)


def nonce_offset(h: MiningHeader) -> int:
    """Where the nonce sits in header_bytes, for searchers that rewrite it in place."""
    return 16 + len(h.prev_hash) + len(h.merkle_root)


def pow_hash(data: bytes) -> bytes:
    """scrypt(header, header, N=1024, r=1, p=1, 32): Litecoin's parameters, as x/pow uses them."""
    return hashlib.scrypt(data, salt=data, n=1024, r=1, p=1, dklen=32)


def header_id(data: bytes) -> str:
    """sha256 of the header: what the chain keeps of an accepted one, to refuse it again."""
    return hashlib.sha256(data).hexdigest()


def target(difficulty: int) -> int:
    """(2^256-1)/difficulty: a hash, read big-endian, must stay below it."""
    return 0 if difficulty <= 0 else _MAX_TARGET // difficulty


def target_hex(difficulty: int) -> str:
    return format(target(difficulty), "064x")


def meets(h: bytes, difficulty: int) -> bool:
    """Whether hash h meets difficulty."""
    return difficulty > 0 and int.from_bytes(h, "big") < target(difficulty)


def header_for(work: Work, miner: bytes, timestamp_seconds: int) -> MiningHeader:
    """A fresh header on work for miner, nonce 0."""
    return MiningHeader(work.height, timestamp_seconds, bytes.fromhex(work.hash), MERKLE_ROOT, 0, int(work.difficulty), miner)


def msg_submit_pow(miner_address: str, h: MiningHeader) -> Tuple[str, bytes]:
    """The MsgSubmitPoW claiming h, sent by the account whose address it names: a (type URL, bytes)
    pair for AetherClient.sign_and_broadcast."""
    native = (Writer().uint64(1, h.height).uint64(2, h.timestamp).bytes(3, h.prev_hash).bytes(4, h.merkle_root)
              .uint64(5, h.nonce).uint64(6, h.difficulty).finish())
    return MSG_SUBMIT_POW_TYPE_URL, Writer().string(1, miner_address).message(2, native).finish()


def with_nonce(h: MiningHeader, nonce: int) -> MiningHeader:
    return replace(h, nonce=nonce)
