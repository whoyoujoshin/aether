import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { feeFor, autoFeeFor, parseGasPrices, GasPriceAboveCeilingError, MAX_AUTO_GAS_PRICE, GAS_PRICE_ABOVE_CEILING } from "../src/index.js";

// clients/testdata/fees.json: the fee rule every client applies (the Go
// wallet's TestFeeFor_SharedVectors checks the same file).
const file = JSON.parse(readFileSync(new URL("../../../testdata/fees.json", import.meta.url), "utf8"));

test("fees: the shared vectors", () => {
  for (const v of file.vectors as { name: string; prices: string; denom: string; gas: number; tip: number; fee: string }[]) {
    const f = feeFor(parseGasPrices(v.prices), v.denom, v.gas, v.tip);
    assert.equal(f ? `${f.amount}${f.denom}` : "", v.fee, v.name);
  }
});

test("fees: a tip under 1 is refused", () => {
  assert.throws(() => feeFor(parseGasPrices("0.0001uaeth"), "uaeth", 1, 0.5), /at least 1/);
});

test("fees: the ceiling on an automatic price (autoVectors)", () => {
  assert.equal(MAX_AUTO_GAS_PRICE, file.maxAutoGasPrice);
  assert.equal(GAS_PRICE_ABOVE_CEILING, file.ceilingError);
  for (const v of file.autoVectors as { name: string; prices: string; denom: string; gas: number; tip: number; fee?: string; refused?: boolean }[]) {
    const prices = parseGasPrices(v.prices);
    if (v.refused) {
      assert.throws(() => autoFeeFor(prices, v.denom, v.gas, v.tip), (e: unknown) => e instanceof GasPriceAboveCeilingError && (e as Error).message.startsWith(GAS_PRICE_ABOVE_CEILING), v.name);
      // A price given by hand is paid as given.
      assert.ok(feeFor(prices, v.denom, v.gas, v.tip), v.name);
    } else {
      const f = autoFeeFor(prices, v.denom, v.gas, v.tip);
      assert.equal(f ? `${f.amount}${f.denom}` : "", v.fee, v.name);
    }
  }
});
