// A seller's bond (docs/JOBS.md, "Bonds"): AETH the seller locks where it
// can't take it back before a date, so buyers see what it has at stake.
// The same rules as Go's package jobs (bonds.go) and x/escrow
// (bonds.go), checked against clients/testdata/bonds.json. It is an
// ordinary escrow: from the seller, to the job board's keyless address,
// no arbiter, refunding at its deadline, with terms "bond:<seller>" or
// "bond:<seller>:<arbiter>[,<arbiter>]". Nobody can refund it early (the
// board has no key) and releasing it destroys it, so what is left comes
// back to the seller at the deadline and not before. The arbiters it
// names are the seller's consent: once the chain's bond rule is on, a
// refund by one of them of a hire of this seller pays the buyer the
// hire's amount from it. A bond naming no arbiter is never taken from.

import { AETH, formatAeth, formatAmount, parseAmount } from "./amount.js";
import type { EscrowCreated } from "./escrow.js";
import { JOB_BOARD_ADDRESS, offerAcceptsArbiter, type Job } from "./jobs.js";

export const BOND_TERMS_PREFIX = "bond:";
/** The shortest lock the tools offer (7 days), and x/escrow's longest (365 days), in seconds. */
export const BOND_MIN_SECONDS = 7 * 24 * 3600;
export const BOND_MAX_SECONDS = 365 * 24 * 3600;
/** How many arbiters a bond may name. */
export const BOND_MAX_ARBITERS = 2;

export const BOND_NOTE = "AETH the seller locked in escrow to the job board's keyless address: what is left returns to the seller at unlocksAt and can't be taken back sooner (releasing it early destroys it). A bond that names arbiters pays a buyer from it when one of those arbiters refunds that buyer's hire of this seller, once the chain's bond rule is on (docs/JOBS.md, Bonds); a bond naming none is never taken from, so it shows what the seller has at stake, not a guarantee.";

/** The terms of seller's bond naming arbiters (none: nothing can take it). */
export const bondTerms = (seller: string, ...arbiters: string[]): string =>
  BOND_TERMS_PREFIX + seller + (arbiters.length ? ":" + arbiters.join(",") : "");

/** Bond terms split into the seller and the arbiters they name, or undefined if they aren't a bond's. */
export function parseBondTerms(terms: string): { seller: string; arbiters: string[] } | undefined {
  if (!terms.startsWith(BOND_TERMS_PREFIX)) return undefined;
  const rest = terms.slice(BOND_TERMS_PREFIX.length);
  const colon = rest.indexOf(":");
  const seller = colon < 0 ? rest : rest.slice(0, colon);
  if (!seller) return undefined;
  if (colon < 0) return { seller, arbiters: [] };
  const list = rest.slice(colon + 1);
  if (!list) return undefined;
  const arbiters = list.split(",");
  if (arbiters.length > BOND_MAX_ARBITERS) return undefined;
  if (arbiters.some((a, i) => !a || a === seller || arbiters.indexOf(a) !== i)) return undefined;
  return { seller, arbiters };
}

export interface Bond { escrowId: number; uaeth: string; unlocksAt: number; arbiters?: string[]; txHash: string; height: number }
export interface BondRecord { bonded: string; uaeth: string; lockedThrough: number; bonds: Bond[]; note: string }

/** The uaeth in a coins string such as "2500000uaeth,10ibc/ABC". */
function uaethOf(amount: string): bigint {
  let total = 0n;
  for (const c of amount.split(",")) {
    const m = /^([0-9]+)uaeth$/.exec(c.trim());
    if (m) total += BigInt(m[1]);
  }
  return total;
}

/** Whether e is shaped as its payer's bond (anything else carrying "bond:" terms isn't one). */
export function isBond(e: Pick<EscrowCreated, "payer" | "payee" | "arbiter" | "onExpiry" | "terms" | "amount">): boolean {
  return parseBondTerms(e.terms)?.seller === e.payer && e.payee === JOB_BOARD_ADDRESS && !e.arbiter && e.onExpiry === "ON_EXPIRY_REFUND" && uaethOf(e.amount) > 0n;
}

/**
 * seller's bonds still before their deadline at nowSeconds that still hold
 * AETH, soonest unlock first. held is the uaeth a bond holds on chain now
 * (less than it was posted with if arbiters took from it), or undefined
 * once it is closed.
 */
export async function bondsOf(escrows: EscrowCreated[], seller: string, nowSeconds: number, held: (id: bigint) => Promise<bigint | undefined> | bigint | undefined): Promise<Bond[]> {
  const out: Bond[] = [];
  for (const e of escrows) {
    if (e.payer !== seller || !isBond(e) || e.expiresAt <= nowSeconds) continue;
    const amt = await held(e.id);
    if (amt === undefined || amt <= 0n) continue;
    const arbiters = parseBondTerms(e.terms)!.arbiters;
    out.push({ escrowId: Number(e.id), uaeth: amt.toString(), unlocksAt: e.expiresAt, ...(arbiters.length ? { arbiters } : {}), txHash: e.txHash, height: e.height });
  }
  return out.sort((a, b) => a.unlocksAt - b.unlocksAt);
}

/** The record buyers read, or undefined for no bond. */
export function bondRecordOf(bonds: Bond[]): BondRecord | undefined {
  if (!bonds.length) return undefined;
  const total = bonds.reduce((s, b) => s + BigInt(b.uaeth), 0n);
  return { bonded: formatAmount(AETH, total), uaeth: total.toString(), lockedThrough: bonds[0].unlocksAt, bonds, note: BOND_NOTE };
}

/** How many of a seller's takes a record lists, newest first (the counts cover them all). */
export const MAX_BOND_TAKES_LISTED = 20;
/** What a take means (Go's jobs.BondTakeNote). */
export const BOND_TAKE_NOTE = "Each take is a hire of this seller that an arbiter its bond named refunded: the chain paid the buyer the hire's amount again from the seller's bond (docs/JOBS.md, Bonds). It records that arbiter's ruling against the seller, not the arbiter's honesty: check the arbiter's record too.";

/** One escrow_bond_taken event (Go's wallet.BondTake). */
export interface BondTake { bondId: number; hireId: number; seller: string; buyer: string; arbiter: string; amount: string; txHash: string; height: number }
/** The times arbiters took from a seller's bonds (Go's jobs.BondTakeRecord). */
export interface BondTakeRecord { times: number; hires: number; buyers: number; taken: string; uaeth: string; lastAt: number; takes: BondTake[]; note: string }

const uaethIn = (coins: string): bigint => {
  let n = 0n;
  for (const c of coins.split(",")) {
    const m = /^\s*([0-9]+)uaeth\s*$/.exec(c);
    if (m) n += BigInt(m[1]);
  }
  return n;
};

/** seller's record among takes (oldest first, as a node lists them), or undefined for none (Go's jobs.BondTakeRecordOf). */
export function bondTakeRecordOf(takes: BondTake[], seller: string): BondTakeRecord | undefined {
  const mine = takes.filter((t) => t.seller === seller);
  if (!mine.length) return undefined;
  mine.sort((x, y) => y.height - x.height); // stable: same-block takes keep their order
  const total = mine.reduce((s, t) => s + uaethIn(t.amount), 0n);
  return {
    times: mine.length, hires: new Set(mine.map((t) => t.hireId)).size, buyers: new Set(mine.map((t) => t.buyer)).size,
    taken: formatAmount(AETH, total), uaeth: total.toString(), lastAt: mine[0].height,
    takes: mine.slice(0, MAX_BOND_TAKES_LISTED), note: BOND_TAKE_NOTE,
  };
}

/**
 * What a buyer reads about a seller's bonds at the point of purchase
 * (find_services, a paywall's extra.aether.bond): one object per seller,
 * present whether or not there is a bond (Go's jobs.SellerBonds).
 */
export interface SellerBonds {
  /** "bonded", "no bond" (the chain was read and there is none) or "unknown" (it couldn't be read). */
  status: "bonded" | "no bond" | "unknown";
  bonded?: string;
  uaeth?: string;
  /** The part of bonded in bonds that name an arbiter: only that part can pay a buyer, through a hire one of them refunds. */
  covered?: string;
  coveredUaeth?: string;
  arbiters?: string[];
  bonds?: number;
  lockedThrough?: number;
  takes: number;
  taken?: string;
  takenUaeth?: string;
  lastTakeAt?: number;
  note: string;
}

export const SELLER_BONDED_NOTE = "A bond is AETH the seller can't take back before lockedThrough. It does not insure a direct purchase: it pays a buyer only when one of the arbiters it names refunds that buyer's hire of this seller (an escrow with job terms, docs/JOBS.md, Bonds). At a paywall it shows what the seller has at stake and, with takes, how arbiters have ruled on it.";
export const SELLER_NO_BOND_NOTE = "This seller has locked no bond: nothing of its own is at stake beyond this sale. Its payment counts and ratings are the other signals.";
export const SELLER_BOND_UNKNOWN_NOTE = "The chain couldn't be read for this seller's bonds just now: this is not \"no bond\". Ask again.";

/** A seller's open bonds (rec) and the takes against it (takes), summed (Go's jobs.SellerBondsOf). */
export function sellerBondsOf(rec?: BondRecord | null, takes?: BondTakeRecord | null): SellerBonds {
  let out: SellerBonds = { status: "no bond", takes: 0, note: SELLER_NO_BOND_NOTE };
  if (rec && rec.bonds.length) {
    const naming = rec.bonds.filter((b) => b.arbiters?.length);
    const covered = naming.reduce((s, b) => s + BigInt(b.uaeth), 0n);
    const arbiters = [...new Set(naming.flatMap((b) => b.arbiters ?? []))].sort();
    out = {
      status: "bonded", bonded: rec.bonded, uaeth: rec.uaeth, covered: formatAmount(AETH, covered), coveredUaeth: covered.toString(),
      ...(arbiters.length ? { arbiters } : {}), bonds: rec.bonds.length, lockedThrough: rec.lockedThrough, takes: 0, note: SELLER_BONDED_NOTE,
    };
  }
  if (takes) {
    const { note, ...rest } = out;
    out = { ...rest, takes: takes.times, taken: takes.taken, takenUaeth: takes.uaeth, lastTakeAt: takes.lastAt, note };
  }
  return out;
}

/** What a listing says when the chain couldn't be read (Go's jobs.SellerBondsUnknown). */
export const sellerBondsUnknown = (): SellerBonds => ({ status: "unknown", takes: 0, note: SELLER_BOND_UNKNOWN_NOTE });

/** The error code a refund answers when the board doesn't show the seller agreed to a hire it would take a bond for. */
export const BOND_TAKE_UNCHECKED = "BOND_TAKE_UNCHECKED";
/** The aether-1 height from which an arbiter's refund of a hire pays the buyer from the seller's bonds naming it. */
export const BOND_TAKE_HEIGHT = 331_200;

/** Whether the chain's bond rule applies to a block at height: aether-1 from BOND_TAKE_HEIGHT, aether-rc-* chains from block 1, never elsewhere. */
export function bondTakeOn(chainId: string, height: number): boolean {
  if (chainId === "aether-1") return height >= BOND_TAKE_HEIGHT;
  return chainId.startsWith("aether-rc-") && height >= 1;
}

export interface HireProblem { code: "no_job" | "not_the_hire" | "no_offer" | "offer_not_aeth" | "above_offer" | "arbiter_not_accepted"; message: string }

/**
 * What the board doesn't show about escrow escrowId as job jobId's hire
 * of seller for hireUaeth (Go's jobs.CheckHire): none means the seller
 * offered on that job, it is the job's hire, and the hire is no more than
 * the seller's offer in AETH. Anyone can open an escrow to a seller with a
 * job's terms, for any amount, naming an arbiter the seller's bond trusts,
 * so an arbiter checks this before a refund that would take from the bond.
 */
export function checkHire(board: Job[], jobId: string, escrowId: number, seller: string, hireUaeth: bigint): HireProblem[] {
  const job = board.find((j) => j.id === jobId);
  if (!job) return [{ code: "no_job", message: `the job board has no job "${jobId}"` }];
  if (!job.hire || job.hire.escrowId !== escrowId) {
    return [{ code: "not_the_hire", message: `escrow ${escrowId} isn't job ${jobId}'s hire on the board (the hire is the poster's first escrow with the job's terms)` }];
  }
  const offer = job.offers.find((o) => o.seller === seller);
  if (!offer) return [{ code: "no_offer", message: `the seller never offered on job ${jobId} before it was hired` }];
  let price: bigint;
  try {
    price = parseAmount(offer.price);
  } catch {
    return [{ code: "offer_not_aeth", message: `the seller's offer (${offer.price}) isn't in AETH, so the hire can't be checked against it` }];
  }
  if (hireUaeth > price) return [{ code: "above_offer", message: `the hire (${formatAeth(hireUaeth)} AETH) is more than the seller's offer (${offer.price})` }];
  return [];
}

/**
 * checkHire for the arbiter the hire names, about to settle it (Go's
 * jobs.CheckArbiterHire): besides checkHire's problems, the seller's offer
 * on the job must accept that arbiter (its arbiterTerms: absent for any,
 * "none", or up to two addresses). A seller whose offer doesn't accept the
 * arbiter never took on a hire naming it, and a refund would be paid from
 * bonds it posted for other jobs. Addresses are compared as written, so
 * another spelling of the arbiter's address is refused too.
 */
export function checkArbiterHire(board: Job[], jobId: string, escrowId: number, seller: string, hireUaeth: bigint, arbiter: string): HireProblem[] {
  const problems = checkHire(board, jobId, escrowId, seller, hireUaeth);
  if (problems.length > 0) return problems;
  for (const o of board.find((j) => j.id === jobId)?.offers ?? []) {
    if (o.seller !== seller || offerAcceptsArbiter(o, arbiter)) continue;
    const accepts = o.arbiterTerms === "none" ? "no arbiter" : `only the arbiter(s) ${o.arbiterTerms!.split(",").join(", ")}`;
    return [{ code: "arbiter_not_accepted", message: `the seller's offer on job ${jobId} accepts ${accepts}, not this arbiter (${arbiter})` }];
  }
  return [];
}
