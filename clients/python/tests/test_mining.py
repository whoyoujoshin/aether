"""Native mining and the account opener, against the shared vectors (clients/testdata/pow.json and
opener.json, made by the Go implementation), and the toolkit's self-funding tools."""

import json
import threading
import time
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

import pytest

from aether_client import (AetherClient, Assets, Key, Miner, OpenerRefused, address_bytes, ask_opener, build_tx, header_bytes,
                           header_for, header_id, meets, msg_submit_pow, nonce_offset, pow_hash, solve_challenge, target_hex,
                           zero_bits)
from aether_client.agent_tools import AetherToolkit
from aether_client.client import SendResult, TransactionInfo
from aether_client.pow import MiningHeader, Work
from aether_client.proto import Writer, first, read_fields

DATA = Path(__file__).resolve().parents[2] / "testdata"
POW = json.loads((DATA / "pow.json").read_text())
OPENER = json.loads((DATA / "opener.json").read_text())


def header_of(v) -> MiningHeader:
    return MiningHeader(int(v["height"]), int(v["timestamp"]), bytes.fromhex(v["prevHash"]), bytes.fromhex(v["merkleRoot"]),
                        int(v["nonce"]), int(v["difficulty"]), bytes.fromhex(v["miner"]))


def test_miner_key_matches_go():
    key = Key.from_mnemonic(POW["mnemonic"])
    assert key.address == POW["miner"]
    assert address_bytes(key.address).hex() == POW["minerBytes"]


def test_headers_scrypt_ids_and_difficulty_match_go():
    for v in POW["headers"] + [POW["found"]]:
        b = header_bytes(header_of(v))
        assert b.hex() == v["bytes"], v["name"]
        h = pow_hash(b)
        assert h.hex() == v["scrypt"], v["name"]
        assert header_id(b) == v["id"], v["name"]
        for d, want in v["meets"].items():
            assert meets(h, int(d)) == want, f'{v["name"]} at {d}'
            assert (h < bytes.fromhex(POW["targets"][d])) == want, f'{v["name"]} at {d}, as bytes'
    for d, t in POW["targets"].items():
        assert target_hex(int(d)) == t, d


def test_search_from_zero_finds_gos_nonce():
    w = POW["work"]
    work = Work(w["chainId"], w["height"], w["hash"], w["difficulty"], w["recencyWindow"], w["target"])
    h = header_for(work, bytes.fromhex(POW["minerBytes"]), int(POW["found"]["timestamp"]))
    buf, off, tgt = bytearray(header_bytes(h)), nonce_offset(h), bytes.fromhex(work.target)
    n = 0
    while n < 100_000:
        buf[off:off + 8] = n.to_bytes(8, "little")
        if pow_hash(bytes(buf)) < tgt:
            break
        n += 1
    assert str(n) == POW["found"]["nonce"]


def test_msg_submit_pow_and_its_signed_tx_match_go():
    type_url, value = msg_submit_pow(POW["miner"], header_of(POW["found"]))
    assert type_url == POW["msg"]["typeUrl"]
    assert value.hex() == POW["msg"]["bytes"]
    t = POW["tx"]
    signed = build_tx(Key.from_mnemonic(POW["mnemonic"]), [(type_url, value)], chain_id=t["chainId"],
                      account_number=t["accountNumber"], sequence=t["sequence"], gas_limit=t["gasLimit"], deterministic=True)
    assert signed.body_bytes.hex() == t["bodyBytes"]
    assert signed.auth_info_bytes.hex() == t["authInfoBytes"]
    assert signed.sign_doc.hex() == t["signDoc"]
    assert signed.signature.hex() == t["signature"]
    assert signed.tx_bytes.hex() == t["txBytes"]
    assert signed.hash == t["txHash"]


def test_opener_proof_of_work_matches_go():
    for s in OPENER["solutions"]:
        assert solve_challenge(s["challenge"], s["bits"]) == s["nonce"], s
    for z in OPENER["zeroBits"]:
        assert zero_bits(bytes.fromhex(z["hex"])) == z["zeroBits"], z


class FakeOpener:
    """A local opener: a challenge, then a request it checks and answers with reply."""

    def __init__(self, reply, status=200):
        self.reply, self.status, self.seen = reply, status, {}
        sol = OPENER["solutions"][3]
        outer = self

        class H(BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def _send(self, code, body):
                raw = json.dumps(body).encode()
                self.send_response(code)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def do_GET(self):
                if self.path.startswith("/challenge?address="):
                    outer.seen["address"] = self.path.split("address=", 1)[1]
                    return self._send(200, {"challenge": sol["challenge"], "bits": sol["bits"]})
                self._send(404, {})

            def do_POST(self):
                body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                outer.seen["nonce"] = body["pow"]["nonce"]
                outer.seen["challenge"] = body["pow"]["challenge"]
                self._send(outer.status, outer.reply)

        self.server = HTTPServer(("127.0.0.1", 0), H)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.url = f"http://127.0.0.1:{self.server.server_port}/request"

    def close(self):
        self.server.shutdown()


def test_ask_opener_solves_and_sends():
    o = FakeOpener({"success": True, "tx_hash": "ABC"})
    try:
        r = ask_opener(o.url, "aether1xyz")
        assert r.tx_hash == "ABC" and r.success
        assert o.seen == {"address": "aether1xyz", "nonce": OPENER["solutions"][3]["nonce"],
                          "challenge": OPENER["solutions"][3]["challenge"]}
    finally:
        o.close()


def test_existing_account_is_success_and_refusal_raises():
    o = FakeOpener({"success": False, "code": "account_exists", "message": "exists"}, 409)
    try:
        assert ask_opener(o.url, "aether1a").code == "account_exists"
        o.reply, o.status = {"success": False, "code": "rate_limited", "message": "slow down", "retry_after_seconds": 30}, 429
        with pytest.raises(OpenerRefused) as e:
            ask_opener(o.url, "aether1a")
        assert e.value.reply.retry_after_seconds == 30
        with pytest.raises(ValueError, match="doesn't end in /request"):
            ask_opener(o.url.replace("/request", "/open"), "aether1a")
    finally:
        o.close()


class FakeRpc:
    """A node at difficulty 4: its latest block and x/pow's Difficulty."""

    def __init__(self):
        self.height = 100

    def call(self, method, params=None):
        assert method == "block"
        return {"block_id": {"hash": "AB" * 32}, "block": {"header": {"height": str(self.height), "chain_id": "aether-rc-test"}}}

    def abci_query(self, path, data):
        assert path == "/aether.pow.v1.Query/Difficulty"
        return Writer().string(1, "4").finish()


class FakeChain:
    """Takes MsgSubmitPoWs the way the chain checks them (proof of work, miner, recency) and confirms them."""

    def __init__(self):
        self.rpc = FakeRpc()
        self.chain_id = "aether-rc-test"
        self.assets = Assets()
        self.subs = []
        self.no_fee = []

    def sign_and_broadcast(self, key, msgs, memo="", gas_limit=None, no_fee=False):
        (type_url, value), = msgs
        assert type_url == "/aether.pow.v1.MsgSubmitPoW"
        miner = first(value, 1).decode()
        native = dict((f, v) for f, _, v in read_fields(first(value, 2)))
        h = MiningHeader(native.get(1, 0), native.get(2, 0), native[3], native[4], native.get(5, 0), native.get(6, 0),
                         address_bytes(miner))
        assert miner == key.address
        assert meets(pow_hash(header_bytes(h)), h.difficulty)
        self.subs.append(h)
        self.no_fee.append(no_fee)
        return SendResult(f"TX{len(self.subs)}", "pending", 0, "", None)

    def wait_for_transaction(self, tx_hash, timeout=90, poll=3):
        return TransactionInfo(tx_hash, "confirmed", 101, 0)


def test_miner_finds_and_submits_fee_free():
    chain = FakeChain()
    key = Key.from_mnemonic(POW["mnemonic"])
    m = Miner(chain, key)
    m.start()
    try:
        deadline = time.monotonic() + 30
        while m.status()["accepted"] < 2 and time.monotonic() < deadline:
            time.sleep(0.05)
    finally:
        m.stop()
    s = m.status()
    assert s["accepted"] >= 2, s
    assert not s["running"]
    assert s["difficulty"] == "4" and s["height"] == 100
    assert all(chain.no_fee), "finds go out with no fee"
    assert all(h.height == 100 and h.prev_hash == bytes.fromhex("ab" * 32) for h in chain.subs)


def test_toolkit_self_funding_tools():
    key = Key.from_mnemonic(POW["mnemonic"])
    chain = FakeChain()
    assert AetherToolkit(chain, key).call("aether_open_account", {})["error"]["code"] == "NO_OPENER", \
        "no opener off aether-1 unless given"
    o = FakeOpener({"success": True, "tx_hash": "DEF"})
    try:
        kit = AetherToolkit(chain, key, opener_url=o.url)
        opened = kit.call("aether_open_account", {})
        assert opened["status"] == "opened" and opened["txHash"] == "DEF"
    finally:
        o.close()
    names = [t.name for t in kit.specs()]
    for n in ("aether_open_account", "aether_start_mining", "aether_stop_mining", "aether_get_mining_status"):
        assert n in names
    assert kit.call("aether_get_mining_status", {})["running"] is False
    started = kit.call("aether_start_mining", {})
    assert started["running"] is True and started["address"] == key.address
    stopped = kit.call("aether_stop_mining", {})
    assert stopped["running"] is False
    assert AetherToolkit(chain, key, mining=False).call("aether_start_mining", {})["error"]["code"] == "MINING_DISABLED"
    assert "aether_start_mining" not in [t.name for t in AetherToolkit(chain, None).specs()], "no key, no mining tools"
    mainnet = AetherToolkit(AetherClient(network="mainnet"), key)
    assert mainnet.opener_url == "https://open.aethchain.org/request"
