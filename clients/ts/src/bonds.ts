// A seller's bond (docs/JOBS.md, "Bonds"): AETH the seller locks where it
// can't take it back before a date, so buyers see what it has at stake.
// The same rules as Go's package jobs (bonds.go), checked against
// clients/testdata/bonds.json. It is an ordinary escrow: from the seller,
// to the job board's keyless address, no arbiter, refunding at its
// deadline, with terms "bond:<seller>". Nobody can refund it early (the
// board has no key) and releasing it destroys it, so it comes back to the
// seller at the deadline and not before. Nothing takes it from a seller
// who cheats: it's a signal, not insurance.

import { AETH, formatAmount } from "./amount.js";
import type { EscrowCreated } from "./escrow.js";
import { JOB_BOARD_ADDRESS } from "./jobs.js";

export const BOND_TERMS_PREFIX = "bond:";
/** The shortest lock the tools offer (7 days), and x/escrow's longest (365 days), in seconds. */
export const BOND_MIN_SECONDS = 7 * 24 * 3600;
export const BOND_MAX_SECONDS = 365 * 24 * 3600;

export const BOND_NOTE = "AETH the seller locked in escrow to the job board's keyless address: it returns to the seller at unlocksAt and can't be taken back sooner (releasing it early destroys it). Nothing takes it from a seller who cheats: it shows what the seller has at stake, not a guarantee.";

/** The terms of seller's bond. */
export const bondTerms = (seller: string): string => BOND_TERMS_PREFIX + seller;

export interface Bond { escrowId: number; uaeth: string; unlocksAt: number; txHash: string; height: number }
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
  return e.terms === bondTerms(e.payer) && e.payee === JOB_BOARD_ADDRESS && !e.arbiter && e.onExpiry === "ON_EXPIRY_REFUND" && uaethOf(e.amount) > 0n;
}

/** seller's bonds still before their deadline at nowSeconds and open, soonest unlock first. */
export async function bondsOf(escrows: EscrowCreated[], seller: string, nowSeconds: number, open: (id: bigint) => Promise<boolean> | boolean): Promise<Bond[]> {
  const out: Bond[] = [];
  for (const e of escrows) {
    if (e.payer !== seller || !isBond(e) || e.expiresAt <= nowSeconds) continue;
    if (await open(e.id)) out.push({ escrowId: Number(e.id), uaeth: uaethOf(e.amount).toString(), unlocksAt: e.expiresAt, txHash: e.txHash, height: e.height });
  }
  return out.sort((a, b) => a.unlocksAt - b.unlocksAt);
}

/** The record buyers read, or undefined for no bond. */
export function bondRecordOf(bonds: Bond[]): BondRecord | undefined {
  if (!bonds.length) return undefined;
  const total = bonds.reduce((s, b) => s + BigInt(b.uaeth), 0n);
  return { bonded: formatAmount(AETH, total), uaeth: total.toString(), lockedThrough: bonds[0].unlocksAt, bonds, note: BOND_NOTE };
}
