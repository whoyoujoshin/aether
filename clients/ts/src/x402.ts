import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";
import { base64 } from "@scure/base";
import { AetherClient } from "./client.js";
import { Key, isAddress } from "./keys.js";
import { buildSend, DEFAULT_GAS_LIMIT, grantSendMsg } from "./tx.js";
import type { Fee } from "./fees.js";

// The standard x402 (v2) "exact" scheme on Aether, for @x402/core's
// x402Client and @x402/fetch (or any client with the same interface):
//
//   import { x402Client } from "@x402/core/client";
//   import { wrapFetchWithPayment } from "@x402/fetch";
//   import { ExactAetherScheme } from "aether-chain-client/x402";
//
//   const pay = new x402Client().register("cosmos:aether-1", new ExactAetherScheme(client, key));
//   const fetchWithPay = wrapFetchWithPayment(fetch, pay);
//
// The payment is a signed bank send of exactly the amount to payTo, which
// the resource server's facilitator checks and broadcasts (see the Go
// package x402 and cmd/facilitator). It needs nothing from @x402/* at run
// time: the types below match theirs.

/** The CAIP-2 network of an Aether chain: "cosmos:aether-1" for mainnet. */
export function x402Network(chainId: string): string {
  return `cosmos:${chainId}`;
}

/** One way a resource accepts payment (x402 v2). On Aether, asset is a denom and amount is in its base units. */
export interface X402PaymentRequirements {
  scheme: string;
  network: string;
  asset: string;
  amount: string;
  payTo: string;
  maxTimeoutSeconds: number;
  extra?: Record<string, unknown>;
}

/** The shortest window a payment is given (seconds, counted as blocks). */
export const EXACT_MIN_TIMEOUT_SECONDS = 60;
/** The longest. */
export const EXACT_MAX_TIMEOUT_SECONDS = 600;
/** Blocks added for a tip a few blocks behind. */
export const EXACT_TIMEOUT_MARGIN_BLOCKS = 20;

/**
 * The timeout_height an exact payment on Aether carries, so a server (or
 * anyone it leaked to) can't hold it and broadcast it much later:
 * latest + clamp(maxTimeoutSeconds, 60, 600) + 20. It counts a block a
 * second, faster than Aether's, so it never expires before the server's
 * deadline. Same as the Go x402.ExactTimeoutHeight
 * (clients/testdata/x402exact.json).
 */
export function exactTimeoutHeight(latest: number | bigint, maxTimeoutSeconds: number | undefined): bigint {
  let s = Number.isFinite(maxTimeoutSeconds) ? Math.floor(maxTimeoutSeconds as number) : 0;
  s = Math.min(Math.max(s, EXACT_MIN_TIMEOUT_SECONDS), EXACT_MAX_TIMEOUT_SECONDS);
  const l = BigInt(latest);
  return (l > 0n ? l : 0n) + BigInt(s) + BigInt(EXACT_TIMEOUT_MARGIN_BLOCKS);
}

/** extra.feeGranter when the offer sponsors fees (x/feegrant); otherwise undefined. */
export function extraFeeGranter(extra: Record<string, unknown> | undefined): string | undefined {
  const g = extra?.feeGranter;
  if (g === undefined || g === null || g === "") return undefined;
  if (typeof g !== "string" || !isAddress(g)) throw new Error(`feeGranter "${String(g)}" isn't an Aether address`);
  return g;
}

function extraUint(extra: Record<string, unknown> | undefined, key: string): bigint | undefined {
  const v = extra?.[key];
  if (v === undefined || v === null || v === "") return undefined;
  if (typeof v === "number" && Number.isInteger(v) && v >= 0) return BigInt(v);
  if (typeof v === "string" && /^[0-9]+$/.test(v)) return BigInt(v);
  throw new Error(`${key} "${String(v)}" isn't a non-negative integer`);
}

/** The exact scheme's payload on Aether: the signed transaction (protobuf TxRaw), base64. */
export interface ExactAetherPayload {
  transaction: string;
}

export interface ExactAetherOptions {
  /** Gas limit of the payment transaction (default 400,000). */
  gasLimit?: bigint | number;
  /** Largest amount, in the asset's base units, one payment may be ("asset" → amount). Unlisted assets are uncapped here; x402Client's spend controls apply too. */
  maxAmount?: Record<string, bigint>;
  /**
   * Pay exactly this fee (null: none) instead of asking the node, e.g. the
   * one a user approved. By default the client's fee() (whose automatic
   * price is capped at MAX_AUTO_GAS_PRICE).
   */
  fee?: Fee | null;
}

/**
 * The x402 "exact" scheme on Aether, as a client: it pays a 402 by signing
 * a send of exactly what the requirement asks, from key's account. The
 * account pays the transaction's fee (zero on the testnet) and must exist
 * on chain. Payments from one key go one at a time: each is signed for
 * the account's next sequence, so a second one built before the first is
 * in a block is refused by the facilitator. Each payment expires shortly
 * after the requirement's maxTimeoutSeconds (exactTimeoutHeight).
 */
export class ExactAetherScheme {
  readonly scheme = "exact";

  constructor(
    readonly client: AetherClient,
    readonly key: Key,
    readonly opts: ExactAetherOptions = {},
  ) {}

  /** USDC, for x402Client's USD spend caps, when the client knows it. */
  findDefaultAsset = (asset: string, network: string): { asset: string; decimals: number; symbol: string } | undefined => {
    if (network !== x402Network(this.client.chainId)) return undefined;
    const a = this.client.assets.byDenom(asset);
    return a && a.symbol === "USDC" ? { asset: a.denom, decimals: a.decimals, symbol: a.symbol } : undefined;
  };

  async createPaymentPayload(
    x402Version: number,
    req: X402PaymentRequirements,
    context?: { maxAmountPerPayment?: string },
  ): Promise<{ x402Version: number; payload: Record<string, unknown> }> {
    if (x402Version !== 2) throw new Error(`x402 version ${x402Version}: the exact scheme on Aether is v2`);
    if (req.scheme !== this.scheme) throw new Error(`scheme "${req.scheme}" isn't exact`);
    const network = x402Network(this.client.chainId);
    if (req.network !== network) {
      throw new Error(`network "${req.network}": this client pays on ${network}. On a devnet pass chainId (new AetherClient({ rpc, chainId })) or AetherClient.fromNode({ rpc }) so the client matches the node's chain`);
    }
    if (!/^[1-9][0-9]*$/.test(req.amount)) throw new Error(`amount "${req.amount}" isn't a positive integer in base units`);
    if (!/^[a-zA-Z][a-zA-Z0-9/:._-]{2,127}$/.test(req.asset)) throw new Error(`asset "${req.asset}" isn't a denom`);
    if (!isAddress(req.payTo)) throw new Error(`payTo "${req.payTo}" isn't an Aether address`);
    const amount = BigInt(req.amount);
    const cap = this.opts.maxAmount?.[req.asset];
    if (cap !== undefined && amount > cap) throw new Error(`${req.amount}${req.asset} is over this client's limit of ${cap}${req.asset}`);
    if (context?.maxAmountPerPayment !== undefined && amount > BigInt(context.maxAmountPerPayment)) {
      throw new Error(`${req.amount}${req.asset} is over the spend limit of ${context.maxAmountPerPayment}`);
    }

    const info = await this.client.accountInfo(this.key.address);
    if (!info) throw new Error(`account ${this.key.address} doesn't exist on chain yet: fund it first`);
    let gasLimit = BigInt(this.opts.gasLimit ?? DEFAULT_GAS_LIMIT);
    const advertisedGas = extraUint(req.extra, "maxGas");
    if (advertisedGas !== undefined && advertisedGas < gasLimit) gasLimit = advertisedGas;
    // The exact scheme's fee is in uaeth (the facilitator's feeDenom).
    const fee = this.opts.fee !== undefined ? (this.opts.fee ?? undefined) : await this.client.fee(gasLimit, "uaeth");
    const advertisedFee = extraUint(req.extra, "maxFee");
    if (fee && advertisedFee !== undefined && fee.amount > advertisedFee) {
      throw new Error(`fee ${fee.amount}${fee.denom} is over the offer's sponsored-fee cap of ${advertisedFee}uaeth`);
    }
    const feeGranter = extraFeeGranter(req.extra);
    const timeoutHeight = exactTimeoutHeight(await this.client.latestHeight(), req.maxTimeoutSeconds);
    const signed = buildSend(this.key, {
      chainId: this.client.chainId,
      accountNumber: info.accountNumber,
      sequence: info.sequence,
      to: req.payTo,
      amountUaeth: amount,
      denom: req.asset,
      gasLimit,
      fee,
      timeoutHeight,
      feeGranter,
    });
    const payload: ExactAetherPayload = { transaction: base64.encode(signed.txBytes) };
    return { x402Version, payload: { ...payload } };
  }
}

/** Domain of an upto voucher signature (docs/x402/scheme_upto_cosmos.md). */
export const UPTO_SIGNING_DOMAIN = "aether-x402-upto/v1\n";

export interface UptoRequestBind {
  host: string;
  method: string;
  path: string;
  body?: Uint8Array;
}

export interface UptoAetherPayload {
  account: string;
  pubKey: string;
  amount: string;
  maxAmount: string;
  nonce: number;
  validAfter: number;
  deadline: number;
  requestId: string;
  signature: string;
}

/** The bytes an upto voucher signs. Same as Go x402.UptoSigningMessage. */
export function uptoSigningMessage(f: {
  network: string; payTo: string; asset: string; amount: string; maxAmount: string;
  nonce: number; validAfter: number; deadline: number; requestId: string;
  host: string; method: string; path: string; body?: Uint8Array;
}): Uint8Array {
  const body = f.body ?? new Uint8Array();
  const hash = bytesToHex(sha256(body));
  const lines = [f.network, f.payTo, f.asset, f.amount, f.maxAmount, String(f.nonce), String(f.validAfter), String(f.deadline), f.requestId, f.host, f.method, f.path, hash];
  return new TextEncoder().encode(UPTO_SIGNING_DOMAIN + lines.map((l) => l + "\n").join(""));
}

/**
 * The x402 `upto` scheme on Aether: after one on-chain grant, each call
 * is a signed voucher. Consecutive calls under one maxAmount do not wait
 * for a block.
 */
export class UptoAetherScheme {
  readonly scheme = "upto";
  private nonce = 0;
  private bound: UptoRequestBind = { host: "", method: "GET", path: "/", body: new Uint8Array() };

  constructor(
    readonly client: AetherClient,
    readonly key: Key,
    readonly opts: { maxAmount?: Record<string, bigint>; grantSeconds?: number } = {},
  ) {}

  /** Bind the next voucher to this HTTP request. */
  bind(req: UptoRequestBind): void {
    this.bound = { host: req.host, method: req.method, path: req.path, body: req.body ?? new Uint8Array() };
  }

  findDefaultAsset = (asset: string, network: string): { asset: string; decimals: number; symbol: string } | undefined => {
    if (network !== x402Network(this.client.chainId)) return undefined;
    const a = this.client.assets.byDenom(asset);
    return a && a.symbol === "USDC" ? { asset: a.denom, decimals: a.decimals, symbol: a.symbol } : undefined;
  };

  /** Grant extra.grantee a send allowance of extra.maxAmount, payable only to payTo, if none is usable. */
  async ensureGrant(req: X402PaymentRequirements): Promise<string | undefined> {
    const extra = req.extra ?? {};
    const grantee = String(extra.grantee ?? "");
    const maxAmount = String(extra.maxAmount ?? "");
    if (!isAddress(grantee) || !/^[1-9][0-9]*$/.test(maxAmount)) throw new Error("upto offer needs extra.grantee and extra.maxAmount");
    const existing = await this.client.sendGrant(this.key.address, grantee, req.asset);
    if (existing && (existing.unlimited || existing.spendLimit >= BigInt(maxAmount))) return undefined;
    const seconds = this.opts.grantSeconds ?? 7 * 24 * 3600;
    const expiration = Math.floor(Date.now() / 1000) + seconds;
    const sent = await this.client.signAndBroadcast(this.key, [grantSendMsg(this.key.address, grantee, BigInt(maxAmount), [req.payTo], expiration, req.asset)]);
    return sent.hash;
  }

  async createPaymentPayload(
    x402Version: number,
    req: X402PaymentRequirements,
    context?: { maxAmountPerPayment?: string },
  ): Promise<{ x402Version: number; payload: Record<string, unknown> }> {
    if (x402Version !== 2) throw new Error(`x402 version ${x402Version}: the upto scheme on Aether is v2`);
    if (req.scheme !== this.scheme) throw new Error(`scheme "${req.scheme}" isn't upto`);
    const network = x402Network(this.client.chainId);
    if (req.network !== network) throw new Error(`network "${req.network}": this client pays on ${network}`);
    if (!/^[1-9][0-9]*$/.test(req.amount)) throw new Error(`amount "${req.amount}" isn't a positive integer in base units`);
    if (!isAddress(req.payTo)) throw new Error(`payTo "${req.payTo}" isn't an Aether address`);
    const extra = req.extra ?? {};
    const maxAmount = String(extra.maxAmount ?? "");
    if (!/^[1-9][0-9]*$/.test(maxAmount)) throw new Error("upto offer needs extra.maxAmount");
    const amount = BigInt(req.amount);
    if (amount > BigInt(maxAmount)) throw new Error(`${req.amount} is over the session cap ${maxAmount}`);
    const cap = this.opts.maxAmount?.[req.asset];
    if (cap !== undefined && BigInt(maxAmount) > cap) throw new Error(`session cap ${maxAmount}${req.asset} is over this client's limit of ${cap}${req.asset}`);
    if (context?.maxAmountPerPayment !== undefined && amount > BigInt(context.maxAmountPerPayment)) {
      throw new Error(`${req.amount}${req.asset} is over the spend limit of ${context.maxAmountPerPayment}`);
    }
    this.nonce += 1;
    const now = Math.floor(Date.now() / 1000);
    const timeout = Number.isFinite(req.maxTimeoutSeconds) ? Math.max(1, Math.floor(req.maxTimeoutSeconds)) : 60;
    const validAfter = now - 1;
    const deadline = now + timeout;
    const requestId = bytesToHex(sha256(new TextEncoder().encode(`${this.key.address}:${this.nonce}:${now}:${Math.random()}`))).slice(0, 32);
    const msg = uptoSigningMessage({
      network, payTo: req.payTo, asset: req.asset, amount: req.amount, maxAmount,
      nonce: this.nonce, validAfter, deadline, requestId,
      host: this.bound.host, method: this.bound.method, path: this.bound.path, body: this.bound.body,
    });
    const sig = this.key.sign(msg);
    const payload: UptoAetherPayload = {
      account: this.key.address,
      pubKey: base64.encode(this.key.publicKey),
      amount: req.amount,
      maxAmount,
      nonce: this.nonce,
      validAfter,
      deadline,
      requestId,
      signature: base64.encode(sig),
    };
    return { x402Version, payload: { ...payload } };
  }
}

