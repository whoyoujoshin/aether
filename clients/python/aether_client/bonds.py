"""A seller's bond (docs/JOBS.md, "Bonds"): AETH the seller locks where it can't take it back before a date, so
buyers see what it has at stake. The same rules as Go's package jobs (bonds.go) and x/escrow (bonds.go), checked
against clients/testdata/bonds.json. It is an ordinary escrow: from the seller, to the job board's keyless address, no
arbiter, refunding at its deadline, with terms "bond:<seller>" or "bond:<seller>:<arbiter>[,<arbiter>]". Nobody can
refund it early (the board has no key) and releasing it destroys it, so what is left comes back to the seller at the
deadline and not before. The arbiters it names are the seller's consent: once the chain's bond rule is on, a refund by
one of them of a hire of this seller pays the buyer the hire's amount from it. A bond naming no arbiter is never taken
from."""

from __future__ import annotations

import re
from typing import Callable, List, Optional, Tuple

from .amount import AETH, format_amount
from .jobs import JOB_BOARD_ADDRESS

BOND_TERMS_PREFIX = "bond:"
BOND_MIN_SECONDS = 7 * 24 * 3600  # the shortest lock the tools offer
BOND_MAX_SECONDS = 365 * 24 * 3600  # x/escrow's longest deadline
BOND_MAX_ARBITERS = 2
BOND_NOTE = ("AETH the seller locked in escrow to the job board's keyless address: what is left returns to the seller "
             "at unlocksAt and can't be taken back sooner (releasing it early destroys it). A bond that names arbiters "
             "pays a buyer from it when one of those arbiters refunds that buyer's hire of this seller, once the "
             "chain's bond rule is on (docs/JOBS.md, Bonds); a bond naming none is never taken from, so it shows what "
             "the seller has at stake, not a guarantee.")


def bond_terms(seller: str, *arbiters: str) -> str:
    """The terms of seller's bond naming arbiters (none: nothing can take it)."""
    return BOND_TERMS_PREFIX + seller + (":" + ",".join(arbiters) if arbiters else "")


def parse_bond_terms(terms: str) -> Optional[Tuple[str, List[str]]]:
    """Bond terms split into (seller, arbiters), or None if they aren't a bond's."""
    if not terms.startswith(BOND_TERMS_PREFIX):
        return None
    rest = terms[len(BOND_TERMS_PREFIX):]
    seller, colon, listed = rest.partition(":")
    if not seller:
        return None
    if not colon:
        return seller, []
    if not listed:
        return None
    arbiters = listed.split(",")
    if len(arbiters) > BOND_MAX_ARBITERS or len(set(arbiters)) != len(arbiters):
        return None
    if any(not a or a == seller for a in arbiters):
        return None
    return seller, arbiters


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
    parsed = parse_bond_terms(_get(e, "terms", "terms"))
    return (parsed is not None and parsed[0] == payer and _get(e, "payee", "payee") == JOB_BOARD_ADDRESS
            and not _get(e, "arbiter", "arbiter") and _get(e, "onExpiry", "on_expiry") == "ON_EXPIRY_REFUND"
            and _uaeth(_get(e, "amount", "amount")) > 0)


def bonds_of(escrows, seller: str, now: int, held: Callable[[int], Optional[int]]) -> List[dict]:
    """seller's bonds still before their deadline at now (unix seconds) that still hold AETH, soonest unlock first.
    held is the uaeth a bond holds on chain now (less than it was posted with if arbiters took from it), or None once
    it is closed."""
    out = []
    for e in escrows:
        if _get(e, "payer", "payer") != seller or not is_bond(e):
            continue
        expires = _get(e, "expiresAt", "expires_at")
        if expires <= now:
            continue
        eid = _get(e, "id", "id")
        amt = held(eid)
        if amt is None or amt <= 0:
            continue
        bond = {"escrowId": eid, "uaeth": str(amt), "unlocksAt": expires}
        arbiters = parse_bond_terms(_get(e, "terms", "terms"))[1]
        if arbiters:
            bond["arbiters"] = arbiters
        bond.update({"txHash": _get(e, "txHash", "tx_hash"), "height": _get(e, "height", "height")})
        out.append(bond)
    return sorted(out, key=lambda b: b["unlocksAt"])


def bond_record_of(bonds: List[dict]) -> Optional[dict]:
    """The record buyers read, or None for no bond."""
    if not bonds:
        return None
    total = sum(int(b["uaeth"]) for b in bonds)
    return {"bonded": format_amount(AETH, total), "uaeth": str(total), "lockedThrough": bonds[0]["unlocksAt"],
            "bonds": bonds, "note": BOND_NOTE}
