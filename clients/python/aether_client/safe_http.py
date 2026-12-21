"""HTTP for URLs anyone can name (a model, a listing, a 402's resource).

By default only public addresses are dialed: loopback, private, link-local
(cloud metadata at 169.254.169.254 included), CGNAT, multicast and other
internal addresses are refused. The check runs on the address actually
connected to, after resolution, so DNS can't answer one address for a check
and another for the connection. Proxy settings are ignored for the same
reason (a proxy would make the check apply to the proxy, not the
destination), and redirects are never followed. allow_private=True is for
local devnets and tests: it dials anything, as before.

Matches Go's directory.SafeHTTPClient.
"""

import http.client
import ipaddress
import socket
import urllib.request
from typing import Union

_CGNAT = ipaddress.ip_network("100.64.0.0/10")
_NAT64 = ipaddress.ip_network("64:ff9b::/96")

PRIVATE_ADDRESS_MESSAGE = "refusing to fetch from a private or internal address"


class PrivateAddressError(OSError):
    """A URL's host is, or resolved only to, internal addresses."""

    code = "PRIVATE_ADDRESS"

    def __init__(self, message: str = PRIVATE_ADDRESS_MESSAGE):
        super().__init__(message)


def is_internal_address(ip: Union[str, ipaddress.IPv4Address, ipaddress.IPv6Address]) -> bool:
    """Whether ip is loopback, private, link-local, CGNAT, multicast, unspecified
    or reserved (IPv4-mapped and NAT64 IPv6 forms judged by the IPv4 inside)."""
    if isinstance(ip, str):
        ip = ipaddress.ip_address(ip.split("%", 1)[0])
    if isinstance(ip, ipaddress.IPv6Address):
        if ip.ipv4_mapped is not None:
            ip = ip.ipv4_mapped
        elif ip in _NAT64:
            ip = ipaddress.IPv4Address(int(ip) & 0xFFFFFFFF)
    if ip.is_loopback or ip.is_private or ip.is_link_local or ip.is_multicast or ip.is_unspecified or ip.is_reserved:
        return True
    if isinstance(ip, ipaddress.IPv4Address):
        return ip in _CGNAT or int(ip) >> 24 == 0
    return False


def _safe_create_connection(address, timeout=socket._GLOBAL_DEFAULT_TIMEOUT, source_address=None, *args, **kwargs):
    """socket.create_connection that connects only to public addresses."""
    host, port = address[0], address[1]
    err = None
    tried = False
    for family, socktype, proto, _, sockaddr in socket.getaddrinfo(host, port, 0, socket.SOCK_STREAM):
        if is_internal_address(sockaddr[0]):
            continue
        tried = True
        sock = None
        try:
            sock = socket.socket(family, socktype, proto)
            if timeout is not socket._GLOBAL_DEFAULT_TIMEOUT:
                sock.settimeout(timeout)
            if source_address:
                sock.bind(source_address)
            sock.connect(sockaddr)
            return sock
        except OSError as e:
            err = e
            if sock is not None:
                sock.close()
    if not tried:
        raise PrivateAddressError()
    raise err  # type: ignore[misc]


class _SafeHTTPConnection(http.client.HTTPConnection):
    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self._create_connection = _safe_create_connection  # __init__ sets socket.create_connection


class _SafeHTTPSConnection(http.client.HTTPSConnection):
    # HTTPSConnection.connect dials through _create_connection, then wraps the
    # socket for the URL's own host name (SNI and certificate check unchanged).
    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self._create_connection = _safe_create_connection


class _SafeHTTPHandler(urllib.request.HTTPHandler):
    def http_open(self, req):
        return self.do_open(_SafeHTTPConnection, req)


class _SafeHTTPSHandler(urllib.request.HTTPSHandler):
    def https_open(self, req):
        kwargs = {"context": self._context}
        if hasattr(self, "_check_hostname"):  # Python < 3.12
            kwargs["check_hostname"] = self._check_hostname
        return self.do_open(_SafeHTTPSConnection, req, **kwargs)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None  # a redirect would send the request (and any payment proof) elsewhere


def build_opener(allow_private: bool = False) -> urllib.request.OpenerDirector:
    """A urllib opener that never follows redirects; unless allow_private, it
    dials only public addresses and ignores proxy settings."""
    if allow_private:
        return urllib.request.build_opener(NoRedirect)
    return urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect, _SafeHTTPHandler, _SafeHTTPSHandler)
