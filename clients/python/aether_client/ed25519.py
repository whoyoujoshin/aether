"""Ed25519 signature verification, as CometBFT verifies its validators' votes
(ZIP-215 rules: any encoding of a point that decodes is accepted, s must be
below the group order, and the equation is checked times the cofactor).

Verification only, in plain Python, so the light client adds no dependency.
It handles public data alone, so nothing here needs to run in constant time.
A verification takes a few milliseconds.
"""

import hashlib

_P = 2**255 - 19
_L = 2**252 + 27742317777372353535851937790883648493
_D = (-121665 * pow(121666, _P - 2, _P)) % _P
_SQRT_M1 = pow(2, (_P - 1) // 4, _P)
_MASK = (1 << 255) - 1


def _add(a, b):
    x1, y1, z1, t1 = a
    x2, y2, z2, t2 = b
    A = (y1 - x1) * (y2 - x2) % _P
    B = (y1 + x1) * (y2 + x2) % _P
    C = 2 * t1 * t2 * _D % _P
    Dd = 2 * z1 * z2 % _P
    E, F, G, H = B - A, Dd - C, Dd + C, B + A
    return E * F % _P, G * H % _P, F * G % _P, E * H % _P


def _double(a):
    x1, y1, z1, _ = a
    A = x1 * x1 % _P
    B = y1 * y1 % _P
    C = 2 * z1 * z1 % _P
    H = A + B
    E = H - (x1 + y1) * (x1 + y1) % _P
    G = A - B
    F = C + G
    return E * F % _P, G * H % _P, F * G % _P, E * H % _P


_ZERO = (0, 1, 1, 0)


def _mul(k: int, point):
    out = _ZERO
    for bit in bin(k)[2:]:
        out = _double(out)
        if bit == "1":
            out = _add(out, point)
    return out


def _decode(b: bytes):
    """The point a 32-byte string encodes, or None. The y coordinate may be
    written unreduced, and x = 0 may carry either sign (ZIP-215)."""
    n = int.from_bytes(b, "little")
    sign, y = n >> 255, (n & _MASK) % _P
    u = (y * y - 1) % _P
    v = (_D * y * y + 1) % _P
    x = u * pow(v, 3, _P) * pow(u * pow(v, 7, _P), (_P - 5) // 8, _P) % _P
    vxx = v * x * x % _P
    if vxx != u:
        if vxx != (-u) % _P:
            return None
        x = x * _SQRT_M1 % _P
    if x & 1 != sign:
        x = (-x) % _P
    return x, y, 1, x * y % _P


_BY = 4 * pow(5, _P - 2, _P) % _P
_BASE = _decode(_BY.to_bytes(32, "little"))


def verify(public_key: bytes, message: bytes, signature: bytes) -> bool:
    """Whether signature is public_key's signature of message."""
    if len(public_key) != 32 or len(signature) != 64:
        return False
    s = int.from_bytes(signature[32:], "little")
    if s >= _L:
        return False
    a = _decode(public_key)
    r = _decode(signature[:32])
    if a is None or r is None:
        return False
    k = int.from_bytes(hashlib.sha512(signature[:32] + public_key + message).digest(), "little") % _L
    # [8]([s]B - [k]A - R) is the identity.
    neg = lambda q: ((-q[0]) % _P, q[1], q[2], (-q[3]) % _P)  # noqa: E731
    x, y, z, _ = _mul(8, _add(_add(_mul(s, _BASE), neg(_mul(k, a))), neg(r)))
    return x % _P == 0 and (y - z) % _P == 0
