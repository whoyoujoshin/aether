"""CometBFT v0.38 headers, commits and validator sets, and the light client's
verification of one against another (docs/LIGHT-CLIENT.md): the hashes and
signing bytes are computed here from the fields, so nothing a node says about
its own blocks is taken on trust. The rules follow CometBFT's
light/verifier.go and types/validation.go; shared vectors in
clients/testdata/lightclient.json hold both to the Go code.

Times are nanoseconds since the Unix epoch, as CometBFT keeps them.
"""

import base64
import hashlib
import re
import struct
from dataclasses import dataclass
from typing import List, Optional

from . import ed25519


class LightClientError(Exception):
    """Why a header, a commit or a proof was refused. code is stable (the
    vectors name it); the message says more."""

    def __init__(self, code: str, message: str):
        super().__init__(f"{code}: {message}")
        self.code = code


def _fail(code: str, message: str):
    raise LightClientError(code, message)


@dataclass
class BlockId:
    hash: bytes
    parts_total: int
    parts_hash: bytes


@dataclass
class Header:
    version_block: int
    version_app: int
    chain_id: str
    height: int
    time: int
    last_block_id: BlockId
    last_commit_hash: bytes
    data_hash: bytes
    validators_hash: bytes
    next_validators_hash: bytes
    consensus_hash: bytes
    app_hash: bytes  # the state root after the block before this one
    last_results_hash: bytes
    evidence_hash: bytes
    proposer_address: bytes


FLAG_ABSENT = 1
FLAG_COMMIT = 2  # a precommit for the block: the only kind that counts
FLAG_NIL = 3  # a precommit for nil: signed, and never counted

ZERO_TIME = -62135596800 * 1_000_000_000  # Go's zero time (0001-01-01T00:00:00Z): an absent commit entry's time
# The largest signature CometBFT v0.38.27 lets a commit entry carry (that of
# its largest key type); ed25519's are 64 bytes.
MAX_SIGNATURE_SIZE = 3309


@dataclass
class CommitSig:
    flag: int
    validator_address: bytes  # empty in an absent entry
    timestamp: int  # ZERO_TIME in an absent entry
    signature: bytes  # empty in an absent entry


@dataclass
class Commit:
    height: int
    round: int
    block_id: BlockId
    signatures: List[CommitSig]


@dataclass
class Validator:
    address: bytes
    pub_key: bytes  # ed25519: Aether's consensus keys are not post-quantum
    voting_power: int


@dataclass
class LightBlock:
    """A header, the commit that signs it, and the validator set of its height."""
    header: Header
    commit: Commit
    validators: List[Validator]


def to_hex(b: bytes) -> str:
    return b.hex().upper()


def from_hex(s) -> bytes:
    if not isinstance(s, str) or len(s) % 2 or not re.fullmatch(r"[0-9a-fA-F]*", s):
        _fail("malformed", "not hex")
    return bytes.fromhex(s)


# ---- protobuf, as gogoproto writes these messages (zero values left out)

def _varint(n: int) -> bytes:
    n &= (1 << 64) - 1
    out = bytearray()
    while n >= 0x80:
        out.append((n & 0x7F) | 0x80)
        n >>= 7
    out.append(n)
    return bytes(out)


def _tag(field: int, wire: int) -> bytes:
    return _varint((field << 3) | wire)


def _f_varint(field: int, v: int) -> bytes:
    return b"" if v == 0 else _tag(field, 0) + _varint(v)


def _f_bytes(field: int, b: bytes) -> bytes:
    return b"" if not b else _tag(field, 2) + _varint(len(b)) + b


def _f_message(field: int, b: bytes) -> bytes:
    """An embedded message that is always written, even when empty."""
    return _tag(field, 2) + _varint(len(b)) + b


def _f_sfixed64(field: int, v: int) -> bytes:
    return b"" if v == 0 else _tag(field, 1) + struct.pack("<q", v)


def _timestamp(t: int) -> bytes:
    seconds, nanos = divmod(t, 1_000_000_000)
    return _f_varint(1, seconds) + _f_varint(2, nanos)


def _block_id(b: BlockId) -> bytes:
    return _f_bytes(1, b.hash) + _f_message(2, _f_varint(1, b.parts_total) + _f_bytes(2, b.parts_hash))


# ---- Merkle trees (RFC 6962, as CometBFT's crypto/merkle)

def _sha(b: bytes) -> bytes:
    return hashlib.sha256(b).digest()


def merkle_root(leaves: List[bytes]) -> bytes:
    if not leaves:
        return _sha(b"")
    if len(leaves) == 1:
        return _sha(b"\x00" + leaves[0])
    split = 1
    while split * 2 < len(leaves):
        split *= 2
    return _sha(b"\x01" + merkle_root(leaves[:split]) + merkle_root(leaves[split:]))


def header_hash(h: Header) -> bytes:
    """A header's hash: what a commit signs, and what the next header names as last_block_id."""
    w = lambda b: _f_bytes(1, b)  # noqa: E731  gogotypes BytesValue / StringValue; empty stays empty
    return merkle_root([
        _f_varint(1, h.version_block) + _f_varint(2, h.version_app),
        w(h.chain_id.encode()),
        _f_varint(1, h.height),
        _timestamp(h.time),
        _block_id(h.last_block_id),
        w(h.last_commit_hash), w(h.data_hash), w(h.validators_hash), w(h.next_validators_hash), w(h.consensus_hash),
        w(h.app_hash), w(h.last_results_hash), w(h.evidence_hash), w(h.proposer_address),
    ])


def validators_hash(vals: List[Validator]) -> bytes:
    """A validator set's hash: what a header names as validators_hash. Keys and powers, in the set's order."""
    return merkle_root([_f_message(1, _f_bytes(1, v.pub_key)) + _f_varint(2, v.voting_power) for v in vals])


def total_power(vals: List[Validator]) -> int:
    return sum(v.voting_power for v in vals)


def vote_sign_bytes(chain_id: str, commit: Commit, idx: int) -> bytes:
    """What signature idx of a commit signs: the canonical precommit, length-prefixed."""
    sig = commit.signatures[idx]
    body = (_f_varint(1, 2)  # a precommit
            + _f_sfixed64(2, commit.height) + _f_sfixed64(3, commit.round)
            + (_f_message(4, _block_id(commit.block_id)) if sig.flag == FLAG_COMMIT else b"")  # nil votes name no block
            + _f_message(5, _timestamp(sig.timestamp))
            + _f_bytes(6, chain_id.encode()))
    return _varint(len(body)) + body


# ---- reading a node's JSON

def _obj(v, what: str) -> dict:
    if not isinstance(v, dict):
        _fail("malformed", f"{what} is not an object")
    return v


def _int(v, what: str, digits: int = 16) -> int:
    if isinstance(v, int) and not isinstance(v, bool):
        v = str(v)
    if not isinstance(v, str) or not re.fullmatch(r"-?[0-9]{1,%d}" % digits, v):
        _fail("malformed", f"{what} is not an integer")
    return int(v)


def _hex_field(v, what: str, sizes) -> bytes:
    if not isinstance(v, str):
        _fail("malformed", f"{what} is not hex")
    b = from_hex(v)
    if len(b) not in sizes:
        _fail("malformed", f"{what} is {len(b)} bytes")
    return b


def _b64_field(v, what: str) -> bytes:
    if not isinstance(v, str):
        _fail("malformed", f"{what} is not base64")
    try:
        return base64.b64decode(v, validate=True)
    except Exception:
        _fail("malformed", f"{what} is not base64")


def _days_from_civil(y: int, m: int, d: int) -> int:
    """Days from 1970-01-01 to a civil date (proleptic Gregorian), for any year."""
    y -= 1 if m <= 2 else 0
    era = y // 400
    yoe = y - era * 400
    doy = (153 * (m + (-3 if m > 2 else 9)) + 2) // 5 + d - 1
    doe = yoe * 365 + yoe // 4 - yoe // 100 + doy
    return era * 146097 + doe - 719468


_TIME = re.compile(r"(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?Z", re.ASCII)


def parse_time(v, what: str = "time") -> int:
    """An RFC 3339 UTC time with up to nine decimals, as CometBFT writes it, in nanoseconds."""
    m = _TIME.fullmatch(v) if isinstance(v, str) else None
    if not m:
        _fail("malformed", f"{what} is not a UTC time")
    y, mo, d, h, mi, s = (int(x) for x in m.groups()[:6])
    if mo < 1 or mo > 12 or d < 1 or d > 31 or h > 23 or mi > 59 or s > 60:
        _fail("malformed", f"{what} is not a UTC time")
    seconds = _days_from_civil(y, mo, d) * 86400 + h * 3600 + mi * 60 + s
    return seconds * 1_000_000_000 + int((m.group(7) or "").ljust(9, "0"))


def _parse_block_id(v, what: str) -> BlockId:
    o = _obj(v, what)
    parts = _obj(o.get("parts"), f"{what}.parts")
    total = _int(parts.get("total"), f"{what}.parts.total")
    if total < 0 or total > 0xFFFFFFFF:
        _fail("malformed", f"{what}.parts.total is out of range")
    return BlockId(_hex_field(o.get("hash"), f"{what}.hash", (0, 32)), total,
                   _hex_field(parts.get("hash"), f"{what}.parts.hash", (0, 32)))


def _parse_header(v) -> Header:
    o = _obj(v, "header")
    version = _obj(o.get("version"), "header.version")
    if not isinstance(o.get("chain_id"), str):
        _fail("malformed", "header.chain_id is not a string")
    h = lambda name: _hex_field(o.get(name), f"header.{name}", (0, 32))  # noqa: E731
    return Header(
        version_block=_int(version.get("block", "0"), "header.version.block", 19),
        version_app=_int(version.get("app", "0"), "header.version.app", 19),
        chain_id=o["chain_id"], height=_int(o.get("height"), "header.height"), time=parse_time(o.get("time"), "header.time"),
        last_block_id=_parse_block_id(o.get("last_block_id"), "header.last_block_id"),
        last_commit_hash=h("last_commit_hash"), data_hash=h("data_hash"), validators_hash=h("validators_hash"),
        next_validators_hash=h("next_validators_hash"), consensus_hash=h("consensus_hash"), app_hash=h("app_hash"),
        last_results_hash=h("last_results_hash"), evidence_hash=h("evidence_hash"),
        proposer_address=_hex_field(o.get("proposer_address"), "header.proposer_address", (20,)))


def _parse_commit(v) -> Commit:
    o = _obj(v, "commit")
    if not isinstance(o.get("signatures"), list):
        _fail("malformed", "commit.signatures is not a list")
    sigs = []
    for i, raw in enumerate(o["signatures"]):
        s = _obj(raw, f"commit.signatures[{i}]")
        flag = _int(s.get("block_id_flag"), f"commit.signatures[{i}].block_id_flag")
        if flag not in (FLAG_ABSENT, FLAG_COMMIT, FLAG_NIL):
            _fail("malformed", f"commit.signatures[{i}] has an unknown flag {flag}")
        # Every entry is read whole, whatever its flag: what an absent entry
        # may not carry, and what a vote must, is validate_light_block's to say.
        # An address of any length is read here: the commit's own checks judge it, after the trusting period.
        address, stamp, signature = s.get("validator_address"), s.get("timestamp"), s.get("signature")
        sigs.append(CommitSig(
            flag,
            b"" if address in (None, "") else _hex_field(address, f"commit.signatures[{i}].validator_address", range(65)),
            ZERO_TIME if stamp in (None, "") else parse_time(stamp, f"commit.signatures[{i}].timestamp"),
            b"" if signature in (None, "") else _b64_field(signature, f"commit.signatures[{i}].signature")))
    height, rnd = _int(o.get("height"), "commit.height"), _int(o.get("round"), "commit.round")
    if height < 0 or rnd < 0 or rnd > 0x7FFFFFFF:
        _fail("malformed", "commit height or round is out of range")
    return Commit(height, rnd, _parse_block_id(o.get("block_id"), "commit.block_id"), sigs)


def parse_validators(result):
    """The validators in one page of a node's /validators result: (validators, total, height)."""
    o = _obj(result, "validators result")
    if not isinstance(o.get("validators"), list):
        _fail("malformed", "validators is not a list")
    vals = []
    for i, raw in enumerate(o["validators"]):
        v = _obj(raw, f"validators[{i}]")
        key = _obj(v.get("pub_key"), f"validators[{i}].pub_key")
        if key.get("type") != "tendermint/PubKeyEd25519":
            _fail("unsupported_key", f"validators[{i}] has a {key.get('type')} key: only ed25519 consensus keys are supported")
        pub = _b64_field(key.get("value"), f"validators[{i}].pub_key.value")
        if len(pub) != 32:
            _fail("malformed", f"validators[{i}] key is {len(pub)} bytes")
        address = _hex_field(v.get("address"), f"validators[{i}].address", (20,))
        # An address is the first 20 bytes of the key's hash: commits name validators by it.
        if address != _sha(pub)[:20]:
            _fail("malformed", f"validators[{i}] address doesn't belong to its key")
        power = _int(v.get("voting_power"), f"validators[{i}].voting_power", 19)
        if power < 0:
            _fail("malformed", f"validators[{i}] has negative power")
        vals.append(Validator(address, pub, power))
    return vals, _int(o.get("total", str(len(vals))), "validators total"), _int(o.get("block_height"), "validators block_height")


def parse_light_block(commit_result, *validators_results) -> LightBlock:
    """A light block from a node's /commit result and its /validators result(s)
    for the same height (more than one when the set spans pages)."""
    signed = _obj(_obj(commit_result, "commit result").get("signed_header"), "signed_header")
    header = _parse_header(signed.get("header"))
    commit = _parse_commit(signed.get("commit"))
    validators = []
    for r in validators_results:
        vals, _, height = parse_validators(r)
        if height != header.height:
            _fail("wrong_height", f"asked for the validators at {header.height}, got those at {height}")
        validators += vals
    return LightBlock(header, commit, validators)


# ---- verification

def _seconds(n) -> int:
    """Seconds (with a fraction, as a clock gives them) in nanoseconds, rounded down."""
    if isinstance(n, bool) or not isinstance(n, (int, float)) or n != n or n in (float("inf"), float("-inf")):
        _fail("malformed", "a time or period is not a number")
    whole = int(n // 1)
    return whole * 1_000_000_000 + int((n - whole) * 1_000_000_000)


def header_expired(h: Header, trusting_period_seconds, now) -> bool:
    """Whether a header's trust has run out: its time plus the trusting period isn't after now."""
    return h.time + _seconds(trusting_period_seconds) <= _seconds(now)


def validate_light_block(chain_id: str, b: LightBlock) -> None:
    """That a light block is sound in itself and belongs to chain_id: the commit is
    for this header, by its hash, and says nothing yet about who signed."""
    h = b.header
    if h.version_block != 11:
        _fail("malformed", f"block protocol {h.version_block}, want 11")
    if len(h.chain_id) > 50:
        _fail("malformed", "chain ID is too long")
    if h.height <= 0:
        _fail("malformed", "header height is not positive")
    if not b.commit.signatures:
        _fail("invalid_commit", "the commit has no signatures")
    if len(b.commit.block_id.hash) != 32 or len(b.commit.block_id.parts_hash) != 32:
        _fail("invalid_commit", "the commit names no block")
    # CometBFT's CommitSig.ValidateBasic, for every entry, read or not: an
    # absent one is empty; a vote names its 20-byte validator and carries a
    # signature no longer than the largest CometBFT knows.
    for i, s in enumerate(b.commit.signatures):
        if s.flag == FLAG_ABSENT:
            if s.validator_address or s.signature or s.timestamp != ZERO_TIME:
                _fail("invalid_commit", f"commit entry {i} is marked absent but is not empty")
        elif s.flag not in (FLAG_COMMIT, FLAG_NIL):
            _fail("invalid_commit", f"commit entry {i} has an unknown flag {s.flag}")
        else:
            if len(s.validator_address) != 20:
                _fail("invalid_commit", f"commit entry {i} names no validator")
            if len(s.signature) == 0 or len(s.signature) > MAX_SIGNATURE_SIZE:
                _fail("invalid_commit", f"signature {i} is {len(s.signature)} bytes")
    if h.chain_id != chain_id:
        _fail("chain_id_mismatch", f"header is for chain {h.chain_id}, not {chain_id}")
    if b.commit.height != h.height:
        _fail("invalid_commit", f"the commit is for height {b.commit.height}, the header for {h.height}")
    if b.commit.block_id.hash != header_hash(h):
        _fail("header_hash_mismatch", f"the commit at {h.height} signs {to_hex(b.commit.block_id.hash)}, "
                                      f"but the header hashes to {to_hex(header_hash(h))}")


def _tally(chain_id: str, commit: Commit, needed: int, short: str, short_message, validator_of) -> None:
    """CometBFT verifies a commit of two or more entries as a batch: it first
    gathers the entries it needs (refusing a signature of the wrong size, a
    misplaced or repeated validator), then checks that they hold enough power,
    and only then checks the signatures themselves. A commit of one entry is
    checked signature first. The order decides which refusal a block with two
    faults gets, and so whether a client looks for a block in between
    ("insufficient_trust") or stops ("bad_signature")."""
    batch = len(commit.signatures) >= 2

    def bad_signature(i: int, val: Validator):
        _fail("bad_signature", f"signature {i} ({to_hex(val.address)}) at height {commit.height} is not valid")

    gathered = []
    tallied = 0
    for i, sig in enumerate(commit.signatures):
        if sig.flag != FLAG_COMMIT:
            continue
        val = validator_of(i, sig)
        if val is None:
            continue
        if batch:
            if len(sig.signature) != 64:
                bad_signature(i, val)
            gathered.append((i, val))
        elif not ed25519.verify(val.pub_key, vote_sign_bytes(chain_id, commit, i), sig.signature):
            bad_signature(i, val)
        tallied += val.voting_power
        if tallied > needed:
            break
    if tallied <= needed:
        _fail(short, short_message(tallied))
    for i, val in gathered:
        if not ed25519.verify(val.pub_key, vote_sign_bytes(chain_id, commit, i), commit.signatures[i].signature):
            bad_signature(i, val)


def verify_commit_light(chain_id: str, vals: List[Validator], commit: Commit) -> None:
    """That more than two thirds of vals' power signed commit for its block,
    counting only precommits for the block (never nil ones), in the commit's
    order, stopping once enough is reached: CometBFT's VerifyCommitLight."""
    if len(vals) != len(commit.signatures):
        _fail("invalid_commit", f"{len(commit.signatures)} signatures for {len(vals)} validators")
    needed = total_power(vals) * 2 // 3

    def validator_of(i: int, sig: CommitSig) -> Validator:
        val = vals[i]
        if val.address != sig.validator_address:
            _fail("invalid_commit", f"signature {i} is from {to_hex(sig.validator_address)}, validator {i} is {to_hex(val.address)}")
        return val

    _tally(chain_id, commit, needed, "insufficient_voting_power",
           lambda tallied: f"{tallied} of {total_power(vals)} voting power committed at height {commit.height}: "
                           f"more than {needed} is needed", validator_of)


def verify_commit_light_trusting(chain_id: str, trusted: List[Validator], commit: Commit) -> None:
    """That validators holding more than a third of trusted's power signed commit
    for its block, wherever they sit in the new set: CometBFT's
    VerifyCommitLightTrusting at the default trust level. A third is the most
    that can sign two blocks at one height without the chain's own safety
    having failed. A validator counts once: a second vote from it refuses the
    commit."""
    by_address = {}
    for i, v in enumerate(trusted):
        by_address.setdefault(v.address, i)  # the first of two validators with one address, as CometBFT's lookup
    needed = total_power(trusted) // 3
    seen = set()

    def validator_of(_i: int, sig: CommitSig) -> Optional[Validator]:
        at = by_address.get(sig.validator_address)
        if at is None:
            return None
        if at in seen:
            _fail("invalid_commit", f"two votes from {to_hex(sig.validator_address)}")
        seen.add(at)
        return trusted[at]

    _tally(chain_id, commit, needed, "insufficient_trust",
           lambda tallied: f"validators holding {tallied} of the trusted {total_power(trusted)} voting power signed "
                           f"height {commit.height}: more than {needed} is needed", validator_of)


def verify_light_block(chain_id: str, trusted: LightBlock, untrusted: LightBlock, trusting_period_seconds, now,
                       max_clock_drift_seconds=10) -> None:
    """One step of the light client: that untrusted follows from trusted, a block
    already verified, with its own validator set. Next block: its validators
    are the ones trusted names as next. Any later block: more than a third of
    trusted's power signed it. Either way more than two thirds of its own
    validators signed it. Raises a LightClientError; "insufficient_trust"
    means a block in between must be verified first. now is in Unix seconds."""
    t, u = trusted.header, untrusted.header
    adjacent = u.height == t.height + 1
    if header_expired(t, trusting_period_seconds, now):
        _fail("trust_expired", f"the trusted header at {t.height} is older than the trusting period: "
                               "start again from a newer trusted header")
    validate_light_block(chain_id, untrusted)
    if u.height <= t.height:
        _fail("height_not_above_trusted", f"height {u.height} is not above the trusted {t.height}")
    if u.time <= t.time:
        _fail("time_not_after_trusted", f"the header at {u.height} is not later than the trusted one")
    if u.time >= _seconds(now) + _seconds(max_clock_drift_seconds):
        _fail("header_from_future", f"the header at {u.height} is from the future")
    if u.validators_hash != validators_hash(untrusted.validators):
        _fail("validators_hash_mismatch", f"the validators handed over for {u.height} are not the ones its header names")
    if adjacent:
        if u.validators_hash != t.next_validators_hash:
            _fail("next_validators_mismatch", f"the validators at {u.height} are not the ones the trusted header at "
                                              f"{t.height} names as next")
    else:
        verify_commit_light_trusting(chain_id, trusted.validators, untrusted.commit)
    verify_commit_light(chain_id, untrusted.validators, untrusted.commit)
