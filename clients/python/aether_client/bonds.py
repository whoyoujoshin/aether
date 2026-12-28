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

from .amount import AETH, format_aeth, format_amount, parse_amount
from .jobs import JOB_BOARD_ADDRESS, offer_accepts_arbiter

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


MAX_BOND_TAKES_LISTED = 20  # how many of a seller's takes a record lists, newest first (the counts cover them all)
BOND_TAKE_NOTE = ("Each take is a hire of this seller that an arbiter its bond named refunded: the chain paid the buyer "
                  "the hire's amount again from the seller's bond (docs/JOBS.md, Bonds). It records that arbiter's "
                  "ruling against the seller, not the arbiter's honesty: check the arbiter's record too.")


def _uaeth_in(coins: str) -> int:
    n = 0
    for c in (coins or "").split(","):
        m = re.fullmatch(r"\s*([0-9]+)uaeth\s*", c)
        if m:
            n += int(m.group(1))
    return n


def bond_take_record_of(takes: List[dict], seller: str) -> Optional[dict]:
    """seller's record among takes (escrow_bond_taken events, oldest first, as bond_takes returns them), or None for
    none (Go's jobs.BondTakeRecordOf)."""
    mine = sorted((t for t in takes if t.get("seller") == seller), key=lambda t: -t["height"])  # stable
    if not mine:
        return None
    total = sum(_uaeth_in(t.get("amount", "")) for t in mine)
    return {"times": len(mine), "hires": len({t["hireId"] for t in mine}), "buyers": len({t["buyer"] for t in mine}),
            "taken": format_amount(AETH, total), "uaeth": str(total), "lastAt": mine[0]["height"],
            "takes": [dict(t) for t in mine[:MAX_BOND_TAKES_LISTED]], "note": BOND_TAKE_NOTE}


# What a buyer reads about a seller's bonds at the point of purchase (find_services, a paywall's extra.aether.bond):
# one object per seller, present whether or not there is a bond (Go's jobs.SellerBonds).
SELLER_BONDED_NOTE = ("A bond is AETH the seller can't take back before lockedThrough. It does not insure a direct "
                      "purchase: it pays a buyer only when one of the arbiters it names refunds that buyer's hire of "
                      "this seller (an escrow with job terms, docs/JOBS.md, Bonds). At a paywall it shows what the "
                      "seller has at stake and, with takes, how arbiters have ruled on it.")
SELLER_NO_BOND_NOTE = ("This seller has locked no bond: nothing of its own is at stake beyond this sale. Its payment "
                       "counts and ratings are the other signals.")
SELLER_BOND_UNKNOWN_NOTE = ("The chain couldn't be read for this seller's bonds just now: this is not \"no bond\". "
                            "Ask again.")


def seller_bonds_of(rec: Optional[dict] = None, takes: Optional[dict] = None) -> dict:
    """A seller's open bonds (rec, from bond_record_of) and the takes against it (takes, from bond_take_record_of),
    summed: status is "bonded" or "no bond" (Go's jobs.SellerBondsOf)."""
    out: dict = {"status": "no bond", "takes": 0}
    note = SELLER_NO_BOND_NOTE
    if rec and rec.get("bonds"):
        naming = [b for b in rec["bonds"] if b.get("arbiters")]
        covered = sum(int(b["uaeth"]) for b in naming)
        arbiters = sorted({a for b in naming for a in b["arbiters"]})
        out = {"status": "bonded", "bonded": rec["bonded"], "uaeth": rec["uaeth"],
               "covered": format_amount(AETH, covered), "coveredUaeth": str(covered)}
        if arbiters:
            out["arbiters"] = arbiters
        out.update({"bonds": len(rec["bonds"]), "lockedThrough": rec["lockedThrough"], "takes": 0})
        note = SELLER_BONDED_NOTE
    if takes:
        out.update({"takes": takes["times"], "taken": takes["taken"], "takenUaeth": takes["uaeth"],
                    "lastTakeAt": takes["lastAt"]})
    out["note"] = note
    return out


def seller_bonds_unknown() -> dict:
    """What a listing says when the chain couldn't be read: not "no bond" (Go's jobs.SellerBondsUnknown)."""
    return {"status": "unknown", "takes": 0, "note": SELLER_BOND_UNKNOWN_NOTE}


BOND_TAKE_UNCHECKED = "BOND_TAKE_UNCHECKED"  # a refund's error when the board doesn't show the seller agreed to the hire
BOND_TAKE_HEIGHT = 331_200  # aether-1's height from which an arbiter's refund of a hire takes from the seller's bonds


def bond_take_on(chain_id: str, height: int) -> bool:
    """Whether the chain's bond rule applies to a block at height: aether-1 from BOND_TAKE_HEIGHT, aether-rc-* chains
    from block 1, never elsewhere."""
    if chain_id == "aether-1":
        return height >= BOND_TAKE_HEIGHT
    return chain_id.startswith("aether-rc-") and height >= 1


def check_hire(board: List[dict], job_id: str, escrow_id: int, seller: str, hire_uaeth: int) -> List[dict]:
    """What the board doesn't show about escrow escrow_id as job job_id's hire of seller for hire_uaeth (Go's
    jobs.CheckHire), as [{"code", "message"}]: none means the seller offered on that job, it is the job's hire, and
    the hire is no more than the seller's offer in AETH. Anyone can open an escrow to a seller with a job's terms, for
    any amount, naming an arbiter the seller's bond trusts, so an arbiter checks this before a refund that would take
    from the bond."""
    job = next((j for j in board if j.get("id") == job_id), None)
    if job is None:
        return [{"code": "no_job", "message": f'the job board has no job "{job_id}"'}]
    hire = job.get("hire")
    if not hire or hire.get("escrowId") != escrow_id:
        return [{"code": "not_the_hire", "message": f"escrow {escrow_id} isn't job {job_id}'s hire on the board "
                                                    "(the hire is the poster's first escrow with the job's terms)"}]
    offer = next((o for o in job.get("offers") or [] if o.get("seller") == seller), None)
    if offer is None:
        return [{"code": "no_offer", "message": f"the seller never offered on job {job_id} before it was hired"}]
    try:
        price = parse_amount(offer["price"])
    except ValueError:
        return [{"code": "offer_not_aeth", "message": f"the seller's offer ({offer['price']}) isn't in AETH, so the "
                                                      "hire can't be checked against it"}]
    if hire_uaeth > price:
        return [{"code": "above_offer", "message": f"the hire ({format_aeth(hire_uaeth)} AETH) is more than the "
                                                   f"seller's offer ({offer['price']})"}]
    return []


def check_arbiter_hire(board: List[dict], job_id: str, escrow_id: int, seller: str, hire_uaeth: int,
                       arbiter: str) -> List[dict]:
    """check_hire for the arbiter the hire names, about to settle it (Go's jobs.CheckArbiterHire): besides check_hire's
    problems, the seller's offer on the job must accept that arbiter (its arbiterTerms: absent for any, "none", or up
    to two addresses). A seller whose offer doesn't accept the arbiter never took on a hire naming it, and a refund
    would be paid from bonds it posted for other jobs. Addresses are compared as written, so another spelling of the
    arbiter's address is refused too."""
    problems = check_hire(board, job_id, escrow_id, seller, hire_uaeth)
    if problems:
        return problems
    job = next((j for j in board if j.get("id") == job_id), None) or {}
    for o in job.get("offers") or []:
        if o.get("seller") != seller or offer_accepts_arbiter(o, arbiter):
            continue
        terms = o.get("arbiterTerms", "")
        accepts = "no arbiter" if terms == "none" else "only the arbiter(s) " + ", ".join(terms.split(","))
        return [{"code": "arbiter_not_accepted", "message": f"the seller's offer on job {job_id} accepts {accepts}, "
                                                            f"not this arbiter ({arbiter})"}]
    return []
