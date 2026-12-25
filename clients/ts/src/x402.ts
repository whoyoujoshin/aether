import { base64 } from "@scure/base";
import { AetherClient } from "./client.js";
import { Key, isAddress } from "./keys.js";
import { buildSend, DEFAULT_GAS_LIMIT } from "./tx.js";
import type { Fee } from "./fees.js";
import { paidFetch, PaymentError } from "./paywall.js";
import { checkReceipt, inspectReceipt, receiptHeader, type ReceiptInspection } from "./receipt.js";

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
    const gasLimit = this.opts.gasLimit ?? DEFAULT_GAS_LIMIT;
    // The exact scheme's fee is in uaeth (the facilitator's feeDenom).
    const fee = this.opts.fee !== undefined ? (this.opts.fee ?? undefined) : await this.client.fee(gasLimit, "uaeth");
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
    });
    const payload: ExactAetherPayload = { transaction: base64.encode(signed.txBytes) };
    return { x402Version, payload: { ...payload } };
  }
}

export const HEADER_PAYMENT_REQUIRED = "PAYMENT-REQUIRED";
export const HEADER_PAYMENT_SIGNATURE = "PAYMENT-SIGNATURE";
export const HEADER_PAYMENT_RESPONSE = "PAYMENT-RESPONSE";

export interface PaymentRequiredV2 {
  x402Version: number;
  error?: string;
  resource?: { url?: string; description?: string; mimeType?: string; serviceName?: string };
  accepts: X402PaymentRequirements[];
  extensions?: Record<string, unknown>;
}

export interface SettleResponseV2 {
  success: boolean;
  errorReason?: string;
  payer?: string;
  transaction: string;
  network: string;
  amount?: string;
}

const encodeHeader = (v: unknown) => base64.encode(new TextEncoder().encode(JSON.stringify(v)));

function decodeHeader(s: string): unknown {
  return JSON.parse(new TextDecoder().decode(base64.decode(s)));
}

/** Reads a 402's PAYMENT-REQUIRED header, or its JSON body when the header is absent. */
export async function parsePaymentRequired(resp: Response): Promise<PaymentRequiredV2> {
  const header = resp.headers.get(HEADER_PAYMENT_REQUIRED) ?? resp.headers.get(HEADER_PAYMENT_REQUIRED.toLowerCase());
  let raw: unknown;
  if (header) {
    try {
      raw = decodeHeader(header);
    } catch {
      throw new PaymentError("PAYMENT_UNSUPPORTED", "the PAYMENT-REQUIRED header isn't base64 JSON");
    }
  } else {
    try {
      raw = await resp.clone().json();
    } catch {
      throw new PaymentError("PAYMENT_UNSUPPORTED", "the server asked for payment (HTTP 402) but sent no x402 v2 PAYMENT-REQUIRED");
    }
  }
  const body = raw as PaymentRequiredV2;
  if (body?.x402Version !== 2 || !Array.isArray(body.accepts)) {
    throw new PaymentError("PAYMENT_UNSUPPORTED", "the 402 isn't an x402 v2 PaymentRequired");
  }
  return body;
}

export interface FetchExactOptions {
  maxAmount: string;
  method?: string;
  body?: string | Uint8Array;
  headers?: Record<string, string>;
  allowPrivate?: boolean;
  fetch?: typeof fetch;
  /** How many times to retry the same PAYMENT-SIGNATURE while settlement is pending. */
  retries?: number;
}

export interface FetchExactResult {
  status: "ok" | "paid";
  response: Response;
  scheme?: string;
  txHash?: string;
  amount?: bigint;
  receipt?: ReceiptInspection;
  settlement?: SettleResponseV2;
}

/**
 * Pays a standard x402 v2 402 (exact on cosmos:<chainId>) with no @x402/*
 * dependency: signs a send of exactly the price, retries with
 * PAYMENT-SIGNATURE, and inspects the seller's X-PAYMENT-RECEIPT.
 */
export async function fetchExact(client: AetherClient, key: Key, url: string, opts: FetchExactOptions): Promise<FetchExactResult> {
  const { asset, amount: maxAmount } = client.assets.parse(opts.maxAmount);
  const method = (opts.method ?? "GET").toUpperCase();
  const body = typeof opts.body === "string" ? new TextEncoder().encode(opts.body) : opts.body ?? new Uint8Array();
  const doFetch = paidFetch(opts);
  const send = (payment?: string) =>
    doFetch(url, {
      method, redirect: "manual",
      headers: { ...(opts.headers ?? {}), ...(payment ? { [HEADER_PAYMENT_SIGNATURE]: payment } : {}), ...(body.length && !opts.headers?.["Content-Type"] ? { "Content-Type": "application/json" } : {}) },
      body: body.length ? (body as unknown as BodyInit) : undefined,
    });

  const first = await send();
  if (first.status !== 402) return { status: "ok", response: first };
  const required = await parsePaymentRequired(first);
  const network = x402Network(client.chainId);
  const req = required.accepts.find((a) => a.scheme === "exact" && a.network === network && a.asset === asset.denom);
  if (!req) {
    const other = required.accepts.find((a) => a.scheme === "exact" && a.asset === asset.denom);
    if (other) {
      throw new PaymentError("PAYMENT_UNSUPPORTED", `the 402 offers exact on ${other.network}, but this client pays on ${network}. On a devnet pass chainId or AetherClient.fromNode({ rpc })`);
    }
    throw new PaymentError("PAYMENT_UNSUPPORTED", `the server doesn't accept exact payments in ${asset.denom} on ${network}`);
  }
  if (!/^[1-9][0-9]*$/.test(req.amount)) throw new PaymentError("PAYMENT_UNSUPPORTED", `amount "${req.amount}" isn't a positive integer`);
  const price = BigInt(req.amount);
  if (price > maxAmount) throw new PaymentError("PRICE_EXCEEDS_MAX", `${req.amount}${req.asset} is over maxAmount ${opts.maxAmount}. Nothing was paid`);

  const created = await new ExactAetherScheme(client, key).createPaymentPayload(2, req);
  const signature = encodeHeader({ x402Version: 2, resource: required.resource, accepted: req, payload: created.payload });
  const retries = opts.retries ?? 8;
  let paid: Response | undefined;
  for (let attempt = 0; attempt <= retries; attempt++) {
    paid = await send(signature);
    if (paid.status !== 402) break;
    let reason = "";
    try {
      reason = (await parsePaymentRequired(paid)).error ?? "";
    } catch { /* keep retrying only on a pending settlement */ }
    if (!/not.?confirmed|pending|timeout/i.test(reason) || attempt === retries) {
      throw new PaymentError("PAYMENT_REJECTED", `the server refused the payment (${reason || `HTTP ${paid.status}`})`);
    }
    await new Promise((r) => setTimeout(r, 3000));
  }
  const response = paid!;
  const settleHeader = response.headers.get(HEADER_PAYMENT_RESPONSE) ?? response.headers.get(HEADER_PAYMENT_RESPONSE.toLowerCase());
  let settlement: SettleResponseV2 | undefined;
  if (settleHeader) {
    try { settlement = decodeHeader(settleHeader) as SettleResponseV2; } catch { /* leave unset */ }
  }
  const txHash = settlement?.transaction;
  const header = receiptHeader(response.headers);
  let receipt: ReceiptInspection | undefined;
  if (header) {
    const inspected = inspectReceipt(header);
    if (inspected.receipt && inspected.verified) {
      const u = new URL(url);
      const responseBody = new Uint8Array(await response.clone().arrayBuffer());
      const problem = checkReceipt(inspected.receipt, {
        network: client.chainId, payTo: req.payTo, payer: key.address, scheme: "exact",
        payment: txHash ?? inspected.receipt.payment, amount: price, denom: asset.denom,
        method, host: u.host, path: decodeURIComponent(u.pathname || "/"), requestBody: body,
        status: response.status, responseBody,
      });
      receipt = { ...inspected, verified: !problem, problem, status: problem ? "invalid" : "verified" };
    } else {
      receipt = inspected;
    }
  }
  return { status: "paid", response, scheme: "exact", txHash, amount: price, receipt, settlement };
}

