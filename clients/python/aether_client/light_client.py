"""A light client for Aether (docs/LIGHT-CLIENT.md): from one trusted header,
it checks what a node says against the chain's own signatures.

    light = LightClient(rpc="https://rpc.aethchain.org",
                        trust_height=300000, trust_hash="...")   # from a source you trust
    uaeth = light.verify_balance("aether1...")

Headers: more than two thirds of the validators' power signed each one
(ed25519; only precommits for the block count, never nil ones), and
validator-set changes are followed by skipping and bisection, as CometBFT's
light client does. State: balances, an account's stored ML-DSA-44 key and its
rotation record are proven against the app hash with ICS-23 proofs. The node
is only ever a source of data to check.
"""

import base64
import hashlib
import re
import time
from dataclasses import dataclass
from typing import Callable, Dict, List, Optional, Union

from .amount import DENOM
from .ics23 import StoreProof, parse_store_proof, verify_store_proof
from .keys import address_bytes
from .networks import DEFAULT_NETWORK
from .proto import Writer, first
from .rotation import PendingRecovery, PendingRotation, decode_account_pubkey, decode_rotation
from .rpc import Rpc, RpcError
from .tendermint import (LightBlock, LightClientError, from_hex, header_expired, header_hash, parse_light_block,
                         parse_validators, to_hex, validate_light_block, validators_hash, verify_commit_light,
                         verify_light_block)

from .tx_proof import (decode_msg_responses, decode_tx_body, parse_block_results, parse_tx_proof, results_hash,
                       verify_tx_proof)
from . import verified_receipts as _receipts
from .verified_receipts import VerifiedTx

DEFAULT_TRUSTING_PERIOD_SECONDS = 24 * 3600
DEFAULT_MAX_CLOCK_DRIFT_SECONDS = 10
MAX_BACKWARD_STEPS = 2000  # how many headers a backwards walk may take, one request each
_MAX_STORED = 500

_BASE_ACCOUNT = "/cosmos.auth.v1beta1.BaseAccount"
_MODULE_ACCOUNT = "/cosmos.auth.v1beta1.ModuleAccount"


class RpcLightProvider:
    """A node's CometBFT RPC as a source of blocks and proofs: /commit,
    /validators and abci_query with prove=true. Any object with these three
    methods can stand in for it."""

    def __init__(self, rpc: Union[Rpc, str]):
        self.rpc = Rpc(rpc) if isinstance(rpc, str) else rpc

    def latest_height(self) -> int:
        """The height of the node's newest block."""
        return self.rpc.latest_height()

    def light_block(self, height: int) -> LightBlock:
        """The header, commit and validator set at height."""
        commit = self.rpc.call("commit", {"height": str(height)})
        pages, got, page = [], 0, 1
        while True:
            r = self.rpc.call("validators", {"height": str(height), "page": str(page), "per_page": "100"})
            vals, total, _ = parse_validators(r)
            pages.append(r)
            got += len(vals)
            if got >= total or not vals:
                break
            page += 1
        return parse_light_block(commit, *pages)

    def store_proof(self, store: str, key: bytes, height: int) -> StoreProof:
        """The value under key in a module's store at height, with its proof."""
        r = self.rpc.call("abci_query", {"path": f"/store/{store}/key", "data": to_hex(key), "height": str(height), "prove": True})
        return parse_store_proof(r.get("response") if isinstance(r, dict) else None)

    def tx_proof(self, tx_hash: str):
        """The node's answer to /tx with prove=true for the transaction with
        this hash (hex), as the RPC returns it; None when the node says it has
        none. Needed for verify_tx and what builds on it."""
        try:
            return self.rpc.call("tx", {"hash": base64.b64encode(bytes.fromhex(tx_hash)).decode(), "prove": True})
        except RpcError as e:
            if re.search("not found", str(e), re.IGNORECASE):
                return None
            raise

    def block_results(self, height: int):
        """The node's answer to /block_results at height, as the RPC returns it."""
        return self.rpc.call("block_results", {"height": str(height)})


@dataclass
class StateSnapshot:
    """The state at one height, each value read from it proven against the
    same verified header: so they are of the same block."""
    height: int
    _get: Callable[[str, bytes], bytes]

    def get(self, store: str, key: bytes) -> bytes:
        """The value under key in a module's store (empty when the key holds nothing), proven."""
        return self._get(store, key)


@dataclass
class TrustedHeader:
    """A header the client has verified."""
    height: int
    hash: str  # the header's hash, upper-case hex
    time: int  # the block's time, Unix seconds
    app_hash: str  # the state root after the block before this one, upper-case hex
    chain_id: str


@dataclass
class VerifiedAccount:
    """An account as x/auth stores it, proven. pub_key is the ML-DSA-44 key
    stored on it (what signs for it); None until it has signed once (then the
    address's own key signs)."""
    type_url: str
    pub_key: Optional[bytes]
    account_number: int
    sequence: int


@dataclass
class VerifiedRotation:
    """An account's rotation record (x/accountauth), proven: what the chain itself keeps."""
    nonce: int
    recovery_nonce: int
    guardians: List[bytes]
    threshold: int
    watchtowers: List[bytes]
    pending_rotation: Optional[PendingRotation]
    pending_recovery: Optional[PendingRecovery]


def balance_store_key(address: str, denom: str) -> bytes:
    """x/bank's key for an address's balance of a denom, in the "bank" store."""
    addr = address_bytes(address)
    if not denom:
        raise ValueError("a balance needs a denom")
    return bytes([2, len(addr)]) + addr + denom.encode()


def account_store_key(address: str) -> bytes:
    """x/auth's key for an account, in the "acc" store."""
    return b"\x01" + address_bytes(address)


def rotation_store_key(address: str) -> bytes:
    """x/accountauth's key for an account's rotation record, in the "accountauth" store."""
    return b"rotation/" + address_bytes(address)


def decode_stored_balance(value: bytes) -> int:
    """A balance as x/bank stores it: the amount in decimal digits; nothing stored is zero."""
    if not value:
        return 0
    if not re.fullmatch(rb"[0-9]{1,78}", value):
        raise LightClientError("malformed", "the stored balance is not a number")
    return int(value)


def decode_stored_account(value: bytes) -> Optional[VerifiedAccount]:
    """An account as x/auth stores it (an Any holding a BaseAccount or a module account); None when nothing is stored."""
    if not value:
        return None
    type_url = (first(value, 1, b"") or b"").decode()
    base = first(value, 2, b"") or b""
    if type_url == _MODULE_ACCOUNT:
        base = first(base, 1, b"") or b""
    elif type_url != _BASE_ACCOUNT:
        raise LightClientError("malformed", f"an account of type {type_url or 'unknown'}")
    # The same reading as a Query/AccountInfo answer: a key that isn't ML-DSA-44 is an error, never "no key".
    pub = decode_account_pubkey(Writer().message(1, base).finish())
    return VerifiedAccount(type_url, pub, int(first(base, 3, 0) or 0), int(first(base, 4, 0) or 0))


def decode_stored_rotation(value: bytes) -> VerifiedRotation:
    """A rotation record as x/accountauth stores it; nothing stored is a record of zeros."""
    r = decode_rotation(Writer().message(1, value).finish())
    return VerifiedRotation(r.nonce, r.recovery_nonce, r.guardians, r.threshold, r.watchtowers, r.pending_rotation,
                            r.pending_recovery)


class LightClient:
    def __init__(self, trust_height: int, trust_hash: Union[str, bytes], rpc: Optional[str] = None,
                 chain_id: Optional[str] = None, provider=None,
                 trusting_period_seconds: float = DEFAULT_TRUSTING_PERIOD_SECONDS,
                 max_clock_drift_seconds: float = DEFAULT_MAX_CLOCK_DRIFT_SECONDS,
                 max_header_age_seconds: Optional[float] = None, now: Optional[Callable[[], float]] = None):
        """Starts from the header at trust_height with hash trust_hash, from a
        source you trust (a block explorer you trust, your own node, a release
        note): everything else follows from it. Fetches that block and checks
        that it has the trusted hash, is sound and signed by its own
        validators, and is still inside the trusting period.

        chain_id: aether-1 unless given. rpc: a node's RPC URL (aether-1's
        public RPC unless chain_id or provider says otherwise); provider: any
        other source of blocks and proofs (see RpcLightProvider).

        trusting_period_seconds: how long a verified header is trusted: within
        it, validators who signed it can still be held to account for signing
        another. A day by default; keep it under the chain's evidence window
        (48 h on aether-1). max_clock_drift_seconds: how far ahead of this
        machine's clock a header may be. max_header_age_seconds: if set, state
        reads refuse a newest header older than this, so a node can't answer
        from an old block (off by default: the chain's blocks stop when its
        validators do). now: the clock, Unix seconds."""
        self.chain_id = chain_id or DEFAULT_NETWORK.chain_id
        if provider is None:
            rpc = rpc or (DEFAULT_NETWORK.rpc if self.chain_id == DEFAULT_NETWORK.chain_id else None)
            if not rpc:
                raise ValueError("a light client needs an rpc URL or a provider")
            provider = RpcLightProvider(rpc)
        self.provider = provider
        if not trusting_period_seconds > 0:
            raise ValueError("the trusting period must be positive")
        self._trusting = trusting_period_seconds
        self._drift = max_clock_drift_seconds
        self._max_age = max_header_age_seconds
        self._clock = now or time.time
        self._store: Dict[int, LightBlock] = {}  # every verified block, by height
        self._highest = self._lowest = 0

        want = from_hex(trust_hash) if isinstance(trust_hash, str) else bytes(trust_hash)
        if len(want) != 32:
            raise ValueError("the trusted hash must be 32 bytes")
        if not isinstance(trust_height, int) or isinstance(trust_height, bool) or trust_height < 1:
            raise ValueError("the trusted height must be a positive integer")
        block = self._fetch(trust_height)
        validate_light_block(self.chain_id, block)
        if header_hash(block.header) != want:
            raise LightClientError("trusted_hash_mismatch", f"the node's block at {trust_height} hashes to "
                                   f"{to_hex(header_hash(block.header))}, not the trusted {to_hex(want)}")
        if block.header.validators_hash != validators_hash(block.validators):
            raise LightClientError("validators_hash_mismatch",
                                   f"the validators handed over for {trust_height} are not the ones its header names")
        verify_commit_light(self.chain_id, block.validators, block.commit)
        if header_expired(block.header, self._trusting, self._clock()):
            raise LightClientError("trust_expired", f"the trusted header at {trust_height} is older than the trusting "
                                                    "period: start from a newer one")
        self._keep(block)

    def latest_trusted(self) -> TrustedHeader:
        """The newest header verified so far."""
        return self._describe(self._store[self._highest])

    def verify_header(self, height: Optional[int] = None) -> TrustedHeader:
        """Verifies the header at height (the node's newest when omitted) and
        returns it. Above the newest trusted header it skips ahead, verifying
        blocks in between only where the validators changed too much to skip
        (bisection); below the oldest it walks back by the hash each header
        keeps of the one before. Raises a LightClientError when the node's
        blocks don't hold up; nothing unverified is ever kept."""
        target = self.provider.latest_height() if height is None else height
        if not isinstance(target, int) or isinstance(target, bool) or target < 1:
            raise ValueError("the height must be a positive integer")
        return self._describe(self._verified(target))

    def verify_balance(self, address: str, denom: str = DENOM) -> int:
        """address's balance of denom (uaeth by default), in base units, proven
        against the newest header: the state one block below the node's tip."""
        return decode_stored_balance(self.proven_value("bank", balance_store_key(address, denom)))

    def verify_account_key(self, address: str) -> Optional[bytes]:
        """The ML-DSA-44 key stored on the account, proven: what signs for it
        after a rotation. None when the account doesn't exist or has never
        signed (then the key its address hashes from signs)."""
        acc = self.verify_account(address)
        return acc.pub_key if acc else None

    def verify_account(self, address: str) -> Optional[VerifiedAccount]:
        """The account as stored (key, number, sequence), proven; None when it doesn't exist."""
        return decode_stored_account(self.proven_value("acc", account_store_key(address)))

    def verify_rotation(self, address: str) -> VerifiedRotation:
        """The account's rotation record, proven: nonces, recovery set, and any key change waiting to apply."""
        return decode_stored_rotation(self.proven_value("accountauth", rotation_store_key(address)))

    def proven_value(self, store: str, key: bytes) -> bytes:
        """The value under key in a module's store, proven against the newest
        header (empty when the key holds nothing): for state this client has no
        reader for. The proof is of the state at the height below that header."""
        return self.state_snapshot().get(store, key)

    def state_snapshot(self) -> StateSnapshot:
        """The state one block below the node's newest block, once that block
        is verified: every value read from one snapshot is proven against the
        same app hash, so they are of the same block."""
        tip = self._verified(self.provider.latest_height())
        if tip.header.height < 2:
            raise LightClientError("no_state_yet", "the chain has no block above the first yet")
        if self._max_age is not None and tip.header.time // 1_000_000_000 + self._max_age < self._clock():
            raise LightClientError("stale_header", f"the node's newest block ({tip.header.height}) is older than {self._max_age} s")
        at = tip.header.height - 1  # the app hash in a header is the state after the block before it

        def get(store: str, key: bytes) -> bytes:
            proof = self.provider.store_proof(store, key, at)
            if proof.height != at:
                raise LightClientError("wrong_height", f"asked for a proof at {at}, got one at {proof.height}")
            verify_store_proof(tip.header.app_hash, store, key, proof)
            return proof.value

        return StateSnapshot(at, get)

    # ---- transactions and what they prove (docs/VERIFIED-RECEIPTS.md)

    def verify_tx(self, tx_hash: str) -> VerifiedTx:
        """Proves the transaction with this hash is in a block and what its
        result was. The node's Merkle proof is checked against the data hash of
        the verified header at the transaction's height; the block's results
        (of which the proof's index picks one) against the last-results hash of
        the verified header one above. Headers commit to a result's code, data
        and gas only: events and logs are not proven, and not returned.

        Raises a LightClientError: "tx_not_found" (the node says it has none;
        a node can withhold), "result_not_final" (the transaction is in the
        node's newest block: its result is in no header yet, ask again a block
        later), "tx_hash_mismatch", "data_hash_mismatch", "invalid_tx_proof",
        "wrong_height", "results_count_mismatch", "results_hash_mismatch", or
        whatever the headers were refused for."""
        want = from_hex(tx_hash)
        if len(want) != 32:
            raise ValueError("a transaction hash is 32 bytes of hex")
        p = self.provider
        if not hasattr(p, "tx_proof") or not hasattr(p, "block_results"):
            raise ValueError("this light client's provider can't fetch transaction proofs (tx_proof, block_results)")
        raw = p.tx_proof(to_hex(want))
        if raw is None:
            raise LightClientError("tx_not_found", f"the node has no transaction {to_hex(want)}")
        proof = parse_tx_proof(raw)
        if hashlib.sha256(proof.tx).digest() != want:
            raise LightClientError("tx_hash_mismatch", "the node answered with another transaction")
        if proof.height + 1 > p.latest_height():
            raise LightClientError("result_not_final", f"the transaction is in the node's newest block ({proof.height}): "
                                                       "its result is proven by the next block's header")
        block = self._verified(proof.height)
        nxt = self._verified(proof.height + 1)
        verify_tx_proof(block.header.data_hash, proof)
        height, results = parse_block_results(p.block_results(proof.height))
        if height != proof.height:
            raise LightClientError("wrong_height", f"asked for the results of block {proof.height}, got those of {height}")
        # The proof alone doesn't fix how many transactions the block has (the
        # last of five proves like the second of two); the results do, and the
        # next header fixes the results.
        if len(results) != proof.total:
            raise LightClientError("results_count_mismatch", f"the proof is of a block of {proof.total} transactions, "
                                                             f"the results are of {len(results)}")
        if results_hash(results) != nxt.header.last_results_hash:
            raise LightClientError("results_hash_mismatch", f"the results the node gave for block {proof.height} are not "
                                                            "the ones the next header names")
        result = results[proof.index]
        messages, memo, timeout_height = decode_tx_body(proof.tx)
        return VerifiedTx(to_hex(want), proof.height, proof.index, block.header.time // 1_000_000_000, result.code,
                          result.data, result.gas_wanted, result.gas_used, proof.tx, memo, timeout_height, messages,
                          decode_msg_responses(result.data) if result.code == 0 and result.data else [])

    def verify_payment(self, tx_hash: str, to: str, amount: int, denom: str = DENOM, memo: Optional[str] = None,
                       sender: Optional[str] = None) -> "_receipts.VerifiedPayment":
        """Proves tx_hash paid `to` at least amount of denom (with memo, from
        sender, when given): what a seller needs before it serves. Raises a
        ReceiptError ("tx_failed", "no_payment", "memo_mismatch", "underpaid")
        when the transaction is real and isn't that payment, a LightClientError
        when the node's evidence doesn't hold."""
        return _receipts.verify_payment(self, tx_hash, to, amount, denom, memo, sender)

    def verify_notarization(self, receipt, hash: Optional[str] = None,  # noqa: A002
                            trusted: Optional[List[str]] = None) -> "_receipts.VerifiedNotarization":
        """Checks a notary receipt (docs/NOTARY.md): its path, and its anchoring transaction proven in a block."""
        return _receipts.verify_notarization(self, receipt, hash, trusted)

    def verify_escrow(self, escrow_id: int) -> "_receipts.VerifiedEscrowState":
        """An escrow as the chain's state holds it now, proven: open with its terms, or gone."""
        return _receipts.verify_escrow(self, escrow_id)

    def verify_escrow_created(self, tx_hash: str) -> "List[_receipts.CreatedEscrow]":
        """The escrows tx_hash made, each with the id the chain gave it."""
        return _receipts.verify_escrow_created(self, tx_hash)

    def verify_escrow_settlement(self, tx_hash: str, escrow_id: int) -> "_receipts.VerifiedSettlement":
        """How tx_hash settled escrow_id: released or refunded, and by whom."""
        return _receipts.verify_escrow_settlement(self, tx_hash, escrow_id)

    def verify_job_outcome(self, hire_tx: str, job_id: Optional[str] = None, post_tx: Optional[str] = None,
                           settle_tx: Optional[str] = None) -> "_receipts.VerifiedJobOutcome":
        """A job board hire and how it ended, from the hire's transaction and
        either its settling transaction or the chain's state."""
        return _receipts.verify_job_outcome(self, hire_tx, job_id, post_tx, settle_tx)

    def verify_bond(self, escrow_id: int, seller: Optional[str] = None) -> "_receipts.VerifiedBond":
        """A seller's bond as the chain holds it now, proven."""
        return _receipts.verify_bond(self, escrow_id, seller)

    # ---- headers

    @staticmethod
    def _describe(b: LightBlock) -> TrustedHeader:
        h = b.header
        return TrustedHeader(h.height, to_hex(header_hash(h)), h.time // 1_000_000_000, to_hex(h.app_hash), h.chain_id)

    def _keep(self, b: LightBlock) -> None:
        h = b.header.height
        self._store[h] = b
        self._highest = max(self._highest, h)
        if self._lowest == 0 or h < self._lowest:
            self._lowest = h
        if len(self._store) > _MAX_STORED:  # keep the newest
            heights = sorted(self._store)
            for old in heights[:len(heights) - _MAX_STORED]:
                del self._store[old]
            self._lowest = heights[len(heights) - _MAX_STORED]

    def _fetch(self, height: int) -> LightBlock:
        b = self.provider.light_block(height)
        if b.header.height != height:
            raise LightClientError("wrong_height", f"asked for the block at {height}, got {b.header.height}")
        return b

    def _verified(self, target: int) -> LightBlock:
        have = self._store.get(target)
        if have:
            return have
        if target < self._lowest:
            return self._backwards(target)
        below = max(h for h in self._store if h < target)  # the nearest verified block below the target
        return self._forwards(self._store[below], target)

    def _forwards(self, verified: LightBlock, target: int) -> LightBlock:
        """CometBFT's skipping verification: try the target from the newest
        verified block; when too little of the trusted power signed it, fetch a
        block in between and try that first."""
        pending = [self._fetch(target)]
        depth = 0
        while True:
            nxt = pending[depth]
            try:
                verify_light_block(self.chain_id, verified, nxt, self._trusting, self._clock(), self._drift)
            except LightClientError as e:
                if e.code != "insufficient_trust":
                    raise
                if depth == len(pending) - 1:
                    gap = nxt.header.height - verified.header.height
                    # Adjacent blocks never ask for a block in between, so gap > 1 here.
                    pending.append(self._fetch(verified.header.height + max(1, gap * 9 // 16)))
                depth += 1
                continue
            self._keep(nxt)
            if depth == 0:
                return nxt
            verified = nxt
            del pending[depth:]
            depth = 0

    def _backwards(self, target: int) -> LightBlock:
        """Below the oldest verified header: each header names the hash of the
        one before it, so headers are checked one by one down to the target."""
        upper = self._store[self._lowest]
        if header_expired(self._store[self._highest].header, self._trusting, self._clock()):
            raise LightClientError("trust_expired", "the newest trusted header is older than the trusting period: "
                                                    "start again from a newer trusted header")
        if upper.header.height - target > MAX_BACKWARD_STEPS:
            raise LightClientError("too_far_back", f"height {target} is more than {MAX_BACKWARD_STEPS} blocks below the "
                                   f"oldest trusted header ({upper.header.height}): start from an older trusted header")
        while upper.header.height > target:
            b = self._fetch(upper.header.height - 1)
            if b.header.chain_id != self.chain_id:
                raise LightClientError("chain_id_mismatch", f"header is for chain {b.header.chain_id}, not {self.chain_id}")
            if header_hash(b.header) != upper.header.last_block_id.hash:
                raise LightClientError("header_hash_mismatch",
                                       f"the node's header at {b.header.height} is not the one the header above it names")
            if b.header.time >= upper.header.time:
                raise LightClientError("time_not_after_trusted",
                                       f"the header at {upper.header.height} is not later than the one before it")
            if b.header.validators_hash != validators_hash(b.validators):
                raise LightClientError("validators_hash_mismatch",
                                       f"the validators handed over for {b.header.height} are not the ones its header names")
            self._keep(b)
            upper = b
        return upper
