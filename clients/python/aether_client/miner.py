"""A miner for an agent's own account (the Go agentmcp's start_mining, in Python): it reads work
from the node over RPC (its latest block and x/pow's difficulty), hashes headers with scrypt on a
background thread, and sends each find as a fee-free MsgSubmitPoW from the account through the
client, so its payments and its finds never collide on the account's sequence. One find is on its
way at a time; a newer one replaces any waiting.

It hashes a few thousand headers a second (hashlib's scrypt, OpenSSL). On aether-1 the difficulty
is about 100 million (December 2026), so a find takes most of a day on average; on a devnet it
takes seconds."""

import os
import re
import threading
import time
from dataclasses import asdict, dataclass
from typing import List, Optional

from .keys import Key, address_bytes
from .pow import MiningHeader, Work, header_bytes, header_for, msg_submit_pow, nonce_offset, pow_hash, target_hex, with_nonce
from .proto import first

DIFFICULTY_PATH = "/aether.pow.v1.Query/Difficulty"
RECENCY_WINDOW = 60
_WORK_EVERY = 5.0
_U64 = (1 << 64) - 1


def read_work(client) -> Work:
    """Reads work from the node: its latest block and x/pow's difficulty now."""
    b = client.rpc.call("block")
    d = (first(client.rpc.abci_query(DIFFICULTY_PATH, b""), 1, b"") or b"").decode()
    block_hash = (b.get("block_id") or {}).get("hash") or ""
    if not d.isdigit() or not block_hash:
        raise ValueError("the node gave no usable mining work")
    header = b["block"]["header"]
    return Work(header["chain_id"], int(header["height"]), block_hash.lower(), d, RECENCY_WINDOW, target_hex(int(d)))


def refusal_reason(log: str) -> str:
    """Why the chain refused a submission, in a few words."""
    if re.search(r"already been accepted at height", log):
        return "another miner's find took this block"
    if re.search(r"blocks behind current height", log):
        return "too late: the block it was mined on is too old"
    if re.search(r"exact mining header has already been accepted", log):
        return "already submitted"
    if re.search(r"below required difficulty", log):
        return "difficulty went up before it landed"
    return log[:160] + "…" if len(log) > 160 else log


@dataclass
class Submission:
    height: int
    nonce: str
    at: float
    status: str  # waiting, sending, pending, accepted, refused, dropped
    hash: str = ""
    reason: str = ""


class Miner:
    """Mines for key's account on one background thread. start() returns once the first work is
    read (and raises if it can't be)."""

    def __init__(self, client, key: Key):
        self.client = client
        self.key = key
        self._lock = threading.Lock()
        self._stop = threading.Event()
        self._thread: Optional[threading.Thread] = None
        self._work: Optional[Work] = None
        self._header: Optional[MiningHeader] = None
        self._hashes = 0
        self._samples: List[tuple] = []
        self._finds = 0
        self._accepted = 0
        self._subs: List[Submission] = []
        self._queued = None
        self._sending = False
        self._error = ""

    @property
    def running(self) -> bool:
        return self._thread is not None and self._thread.is_alive() and not self._stop.is_set()

    def start(self) -> None:
        if self.running:
            return
        self._install(read_work(self.client))
        self._stop.clear()
        self._thread = threading.Thread(target=self._loop, name="aether-miner", daemon=True)
        self._thread.start()

    def stop(self) -> None:
        self._stop.set()
        t = self._thread
        if t is not None and t is not threading.current_thread():
            t.join(timeout=5)

    def status(self) -> dict:
        with self._lock:
            rate = self._rate()
            s = {"running": self.running, "address": self.key.address, "hashes": self._hashes, "rate": rate,
                 "height": self._work.height if self._work else 0,
                 "difficulty": self._work.difficulty if self._work else "",
                 "finds": self._finds, "accepted": self._accepted, "submissions": [asdict(x) for x in self._subs]}
            if self.running and rate > 0 and self._work:
                s["expectedSecondsPerFind"] = round(int(self._work.difficulty) / rate)
            if self._error:
                s["error"] = self._error
        return s

    def _rate(self) -> float:
        if len(self._samples) < 2:
            return 0.0
        (t0, n0), (t1, n1) = self._samples[0], self._samples[-1]
        return 0.0 if t1 - t0 < 0.5 else (n1 - n0) / (t1 - t0)

    def _install(self, w: Work) -> None:
        with self._lock:
            if self._work and w.height == self._work.height and w.difficulty == self._work.difficulty:
                return
            self._work = w
            self._header = header_for(w, address_bytes(self.key.address), int(time.time()))
            # A random start, so two miners for one account don't hash the same nonces.
            self._header.nonce = int.from_bytes(os.urandom(8), "big")

    def _loop(self) -> None:
        last_work = time.monotonic()
        while not self._stop.is_set():
            if time.monotonic() - last_work >= _WORK_EVERY:
                last_work = time.monotonic()
                try:
                    self._install(read_work(self.client))
                    self._error = ""
                except Exception as e:  # noqa: BLE001
                    self._error = str(e)
            with self._lock:
                h = self._header
                tgt = bytes.fromhex(self._work.target)
            buf = bytearray(header_bytes(h))
            off = nonce_offset(h)
            nonce = h.nonce
            for _ in range(64):
                buf[off:off + 8] = nonce.to_bytes(8, "little")
                if pow_hash(bytes(buf)) < tgt:
                    self._found(with_nonce(h, nonce))
                nonce = (nonce + 1) & _U64
            now = time.monotonic()
            with self._lock:
                if self._header is h:
                    h.nonce = nonce
                self._hashes += 64
                self._samples.append((now, self._hashes))
                while len(self._samples) > 2 and now - self._samples[0][0] > 10:
                    self._samples.pop(0)

    def _found(self, h: MiningHeader) -> None:
        sub = Submission(h.height, str(h.nonce), time.time(), "waiting")
        with self._lock:
            self._finds += 1
            if self._queued:
                self._queued[1].status = "dropped"
                self._queued[1].reason = "a newer find replaced it while another was on its way"
            self._queued = (h, sub)
            self._subs.insert(0, sub)
            del self._subs[20:]
            if self._sending:
                return
            self._sending = True
        threading.Thread(target=self._pump, name="aether-miner-submit", daemon=True).start()

    def _pump(self) -> None:
        while True:
            with self._lock:
                if not self._queued:
                    self._sending = False
                    return
                h, sub = self._queued
                self._queued = None
            self._submit(h, sub)

    def _submit(self, h: MiningHeader, sub: Submission) -> None:
        sub.status = "sending"
        try:
            r = self.client.sign_and_broadcast(self.key, [msg_submit_pow(self.key.address, h)], no_fee=True)
            sub.hash = r.hash
            if r.status == "failed":
                sub.status, sub.reason = "refused", refusal_reason(r.log)
                return
            sub.status = "pending"
            tx = self.client.wait_for_transaction(r.hash, 90, 3)
            if tx.status == "confirmed":
                sub.status = "accepted"
                with self._lock:
                    self._accepted += 1
            elif tx.status == "failed":
                sub.status, sub.reason = "refused", refusal_reason(tx.log or "")
            else:
                sub.status, sub.reason = "refused", "not in a block after a minute and a half"
        except Exception as e:  # noqa: BLE001
            sub.status, sub.reason = "refused", str(e)
