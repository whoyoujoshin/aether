"""aether_call_paid_api (and fetch_paid / withdraw_prepaid under it) refuse
internal addresses unless allow_private, checked on the address dialed."""

import socket
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer

import pytest

from aether_client import Assets, Key, PaymentError, fetch_paid, withdraw_prepaid
from aether_client.agent_tools import AetherToolkit
from aether_client.safe_http import is_internal_address


class FakeClient:
    chain_id = "aether-rc-test"

    def __init__(self):
        self.assets = Assets()


class _Handler(BaseHTTPRequestHandler):
    hits: list = []

    def do_GET(self):
        type(self).hits.append(self.path)
        if self.path == "/redirect":
            self.send_response(302)
            self.send_header("Location", "http://169.254.169.254/latest/meta-data/")
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        body = b'{"free":true}'
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


class _V6Server(HTTPServer):
    address_family = socket.AF_INET6


def _serve(server_class, host):
    srv = server_class((host, 0), _Handler)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


@pytest.fixture
def v4():
    _Handler.hits = []
    srv = _serve(HTTPServer, "127.0.0.1")
    yield srv.server_port
    srv.shutdown()
    srv.server_close()


@pytest.fixture
def v6():
    try:
        srv = _serve(_V6Server, "::1")
    except OSError:
        pytest.skip("no IPv6 loopback here")
    yield srv.server_port
    srv.shutdown()
    srv.server_close()


def kit(allow_private=False):
    return AetherToolkit(FakeClient(), Key.random(), max_per_payment="0.5 AETH", daily_budget="1 AETH",
                         faucet_url=None, opener_url=None, job_board=None, erc8004_rpc=None, allow_private=allow_private)


@pytest.fixture
def dials(monkeypatch):
    """Records every dial the allow_private path makes and refuses it, so 10.x
    and 169.254.169.254 are never really contacted."""
    seen = []

    def fake(address, *a, **k):
        seen.append(address)
        raise ConnectionRefusedError("test: not dialing out")
    monkeypatch.setattr(socket, "create_connection", fake)
    return seen


def test_internal_addresses():
    for a in ["127.0.0.1", "127.8.9.1", "::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "fe80::1",
              "100.64.0.1", "0.0.0.0", "::", "fd00::1", "224.0.0.1", "::ffff:127.0.0.1", "::ffff:a9fe:a9fe", "64:ff9b::a9fe:a9fe"]:
        assert is_internal_address(a), a
    for a in ["8.8.8.8", "1.1.1.1", "172.32.0.1", "100.128.0.1", "2606:4700:4700::1111"]:
        assert not is_internal_address(a), a


@pytest.mark.parametrize("host", ["127.0.0.1", "localhost", "[::1]"])
def test_tool_refuses_loopback_by_default_and_never_connects(v4, host):
    k = kit()
    out = k.call_paid_api(f"http://{host}:{v4}/hello", "0.1 AETH")
    assert out["error"]["code"] == "PRIVATE_ADDRESS", out
    assert "allow_private" in out["error"]["message"]
    assert _Handler.hits == [], "nothing reached the local server"
    assert k.spending_status()["spentLast24h"] == "0 AETH", "a refused call spends nothing"


@pytest.mark.parametrize("host", ["10.1.2.3", "169.254.169.254"])
def test_tool_refuses_internal_networks_by_default(host, dials):
    out = kit().call_paid_api(f"http://{host}/latest/meta-data/", "0.1 AETH")
    assert out["error"]["code"] == "PRIVATE_ADDRESS", out
    assert dials == []


def test_tool_refuses_a_public_name_that_resolves_internal(monkeypatch):
    """The check is on the resolved address, not the name."""
    real = socket.getaddrinfo

    def rebound(host, *a, **k):
        if host == "public.example":
            return [(socket.AF_INET, socket.SOCK_STREAM, 6, "", ("169.254.169.254", a[0] if a else 80))]
        return real(host, *a, **k)
    monkeypatch.setattr(socket, "getaddrinfo", rebound)
    out = kit().call_paid_api("http://public.example/latest/meta-data/", "0.1 AETH")
    assert out["error"]["code"] == "PRIVATE_ADDRESS", out


def test_tool_refuses_other_schemes():
    out = kit().call_paid_api("file:///etc/passwd", "0.1 AETH")
    assert out["error"]["code"] == "INVALID_ARGUMENT", out


@pytest.mark.parametrize("host", ["127.0.0.1", "localhost"])
def test_tool_allows_loopback_with_opt_in(v4, host):
    out = kit(allow_private=True).call_paid_api(f"http://{host}:{v4}/hello", "0.1 AETH")
    assert out["status"] == "ok" and out["httpStatus"] == 200 and out["body"] == '{"free":true}', out
    assert _Handler.hits == ["/hello"]


def test_tool_refuses_ipv6_loopback_and_allows_it_with_opt_in(v6):
    _Handler.hits = []
    assert kit().call_paid_api(f"http://[::1]:{v6}/hello", "0.1 AETH")["error"]["code"] == "PRIVATE_ADDRESS"
    assert _Handler.hits == []
    out = kit(allow_private=True).call_paid_api(f"http://[::1]:{v6}/hello", "0.1 AETH")
    assert out["status"] == "ok" and out["httpStatus"] == 200, out


@pytest.mark.parametrize("host", ["10.1.2.3", "169.254.169.254", "::1"])
def test_tool_dials_internal_networks_with_opt_in(host, dials):
    url_host = f"[{host}]" if ":" in host else host
    out = kit(allow_private=True).call_paid_api(f"http://{url_host}/latest/meta-data/", "0.1 AETH")
    assert out["error"]["code"] == "REQUEST_FAILED", out
    assert dials and dials[0][0] == host, "with the opt-in the address is dialed"


def test_redirects_are_not_followed(v4):
    out = kit(allow_private=True).call_paid_api(f"http://127.0.0.1:{v4}/redirect", "0.1 AETH")
    assert out["httpStatus"] == 302, out
    assert _Handler.hits == ["/redirect"]


def test_library_functions_take_the_same_opt_in(v4):
    c, key = FakeClient(), Key.random()
    with pytest.raises(PaymentError) as e:
        fetch_paid(c, key, f"http://127.0.0.1:{v4}/hello", max_amount="0.1 AETH")
    assert e.value.code == "PRIVATE_ADDRESS"
    with pytest.raises(PaymentError) as e:
        withdraw_prepaid(c, key, f"http://localhost:{v4}")
    assert e.value.code == "PRIVATE_ADDRESS"
    assert _Handler.hits == []
    assert fetch_paid(c, key, f"http://127.0.0.1:{v4}/hello", max_amount="0.1 AETH", allow_private=True).status == "ok"
