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

import { AETH, formatAmount } from "./amount.js";
import type { EscrowCreated } from "./escrow.js";
import { JOB_BOARD_ADDRESS } from "./jobs.js";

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
