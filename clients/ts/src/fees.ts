// What a transaction pays for gas. Every Aether node asks a minimum price
// per gas (minimum-gas-prices; on aether-1 0.0001uaeth, or 0.0005 in the
// USDC voucher) and refuses a fee under it; paying more is a tip, which
// goes first when blocks are full. Same rule as the Go wallet's FeeFor
// (shared vectors: clients/testdata/fees.json).

/** A price per gas: denom and a decimal amount, e.g. { denom: "uaeth", amount: "0.0001" }. */
export interface GasPrice {
  denom: string;
  amount: string;
}

/** A fee: one coin. */
export interface Fee {
  denom: string;
  amount: bigint;
}

const DEC = 18; // the chain's decimal precision
const SCALE = 10n ** BigInt(DEC);

function decToScaled(s: string): bigint {
  const m = /^([0-9]+)(?:\.([0-9]+))?$/.exec(s.trim());
  if (!m) throw new Error(`price "${s}" isn't a decimal`);
  const frac = (m[2] ?? "").slice(0, DEC).padEnd(DEC, "0");
  return BigInt(m[1]) * SCALE + BigInt(frac);
}

/** Parses a price list as nodes print it: "0.000100000000000000uaeth,0.0005ibc/...". */
export function parseGasPrices(s: string): GasPrice[] {
  const out: GasPrice[] = [];
  for (const part of s.split(",")) {
    const p = part.trim();
    if (!p) continue;
    const m = /^([0-9]+(?:\.[0-9]+)?)([a-zA-Z][a-zA-Z0-9/:._-]{2,127})$/.exec(p);
    if (!m) throw new Error(`price "${p}" isn't an amount followed by a denom`);
    out.push({ amount: m[1], denom: m[2] });
  }
  return out;
}

/**
 * The fee a transaction asking gas pays at prices, times tip (at least 1):
 * in denom if prices name it, else in uaeth, else in the first denom priced;
 * rounded up. Undefined when nothing is priced (no fee).
 */
export function feeFor(prices: GasPrice[], denom: string, gas: bigint | number, tip = 1): Fee | undefined {
  if (!(tip >= 1)) throw new Error(`tip ${tip}: at least 1`);
  const positive = prices.filter((p) => decToScaled(p.amount) > 0n);
  const price = positive.find((p) => p.denom === denom) ?? positive.find((p) => p.denom === "uaeth") ?? positive[0];
  if (!price) return undefined;
  const tipScaled = decToScaled(tip.toString());
  const num = decToScaled(price.amount) * BigInt(gas) * tipScaled;
  const den = SCALE * SCALE;
  return { denom: price.denom, amount: (num + den - 1n) / den };
}

/**
 * The most this wallet pays per gas when it takes the price from the node
 * (gasPrice "auto"): 0.001 base units, any denom; 10x aether-1's uaeth
 * minimum and 2x its USDC one. A node that asks more may be misconfigured
 * or hostile, so the wallet refuses rather than pay it. A price you give
 * yourself and the tip aren't capped. Same as the Go wallet's
 * MaxAutoGasPrice (clients/testdata/fees.json).
 */
export const MAX_AUTO_GAS_PRICE = "0.001";
/** The code a refused automatic price's error starts with. */
export const GAS_PRICE_ABOVE_CEILING = "GAS_PRICE_ABOVE_CEILING";

/** The node's price was above MAX_AUTO_GAS_PRICE. */
export class GasPriceAboveCeilingError extends Error {
  readonly code = GAS_PRICE_ABOVE_CEILING;
  constructor(readonly price: GasPrice) {
    super(
      `${GAS_PRICE_ABOVE_CEILING}: the node asks ${price.amount}${price.denom} per gas, above this wallet's ceiling of ${MAX_AUTO_GAS_PRICE} for an automatic price; it may be misconfigured or hostile, so use another node, or give the price yourself (gasPrice) to pay it anyway`,
    );
    this.name = "GasPriceAboveCeilingError";
  }
}

/**
 * feeFor for prices the node gave (gasPrice "auto"): throws
 * GasPriceAboveCeilingError when the price it would pay is above
 * MAX_AUTO_GAS_PRICE. Only the price actually paid is checked.
 */
export function autoFeeFor(prices: GasPrice[], denom: string, gas: bigint | number, tip = 1): Fee | undefined {
  const positive = prices.filter((p) => decToScaled(p.amount) > 0n);
  const price = positive.find((p) => p.denom === denom) ?? positive.find((p) => p.denom === "uaeth") ?? positive[0];
  if (price && decToScaled(price.amount) > decToScaled(MAX_AUTO_GAS_PRICE)) throw new GasPriceAboveCeilingError(price);
  return feeFor(prices, denom, gas, tip);
}
