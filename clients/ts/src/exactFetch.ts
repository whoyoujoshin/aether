import { base64 } from "@scure/base";
import { AetherClient } from "./client.js";
import { Key } from "./keys.js";
import { paidFetch, PaymentError } from "./paywall.js";
import { checkReceipt, inspectReceipt, receiptHeader, type ReceiptInspection } from "./receipt.js";
import { ExactAetherScheme, x402Network, type X402PaymentRequirements } from "./x402.js";

// Paying a standard x402 v2 402 from Node or a browser page. Kept out of
// x402.ts so the Aether Pay extension can bundle ExactAetherScheme without
// pulling in safeFetch's Node sockets.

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
