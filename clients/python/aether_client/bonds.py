"""A seller's bond (docs/JOBS.md, "Bonds"): AETH the seller locks where it can't take it back before a date, so
buyers see what it has at stake. The same rules as Go's package jobs (bonds.go), checked against
clients/testdata/bonds.json. It is an ordinary escrow: from the seller, to the job board's keyless address, no
arbiter, refunding at its deadline, with terms "bond:<seller>". Nobody can refund it early (the board has no key)
and releasing it destroys it, so it comes back to the seller at the deadline and not before. Nothing takes it from a
seller who cheats: it's a signal, not insurance."""

from __future__ import annotations

import re
from typing import Callable, List, Optional

from .amount import AETH, format_amount
from .jobs import JOB_BOARD_ADDRESS

BOND_TERMS_PREFIX = "bond:"
BOND_MIN_SECONDS = 7 * 24 * 3600  # the shortest lock the tools offer
BOND_MAX_SECONDS = 365 * 24 * 3600  # x/escrow's longest deadline
BOND_NOTE = ("AETH the seller locked in escrow to the job board's keyless address: it returns to the seller at "
             "unlocksAt and can't be taken back sooner (releasing it early destroys it). Nothing takes it from a seller "
             "who cheats: it shows what the seller has at stake, not a guarantee.")


def bond_terms(seller: str) -> str:
    return BOND_TERMS_PREFIX + seller


def _uaeth(amount: str) -> int:
    total = 0
    for c in amount.split(","):
        m = re.fullmatch(r"([0-9]+)uaeth", c.strip())
        if m:
            total += int(m.group(1))
    return total


def _get(e, name: str, attr: str):
    return e.get(name, "") if isinstance(e, dict) else getattr(e, attr)


def is_bond(e) -> bool:
    """Whether an escrow (an EscrowCreated, or a dict in the vectors' shape) is shaped as its payer's bond."""
    payer = _get(e, "payer", "payer")
    return (_get(e, "terms", "terms") == bond_terms(payer) and _get(e, "payee", "payee") == JOB_BOARD_ADDRESS
            and not _get(e, "arbiter", "arbiter") and _get(e, "onExpiry", "on_expiry") == "ON_EXPIRY_REFUND"
            and _uaeth(_get(e, "amount", "amount")) > 0)


def bonds_of(escrows, seller: str, now: int, is_open: Callable[[int], bool]) -> List[dict]:
    """seller's bonds still before their deadline at now (unix seconds) and open, soonest unlock first."""
    out = []
    for e in escrows:
        if _get(e, "payer", "payer") != seller or not is_bond(e):
            continue
        expires = _get(e, "expiresAt", "expires_at")
        if expires <= now:
            continue
        eid = _get(e, "id", "id")
        if is_open(eid):
            out.append({"escrowId": eid, "uaeth": str(_uaeth(_get(e, "amount", "amount"))), "unlocksAt": expires,
                        "txHash": _get(e, "txHash", "tx_hash"), "height": _get(e, "height", "height")})
    return sorted(out, key=lambda b: b["unlocksAt"])


def bond_record_of(bonds: List[dict]) -> Optional[dict]:
    """The record buyers read, or None for no bond."""
    if not bonds:
        return None
    total = sum(int(b["uaeth"]) for b in bonds)
    return {"bonded": format_amount(AETH, total), "uaeth": str(total), "lockedThrough": bonds[0]["unlocksAt"],
            "bonds": bonds, "note": BOND_NOTE}
