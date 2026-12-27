// What a website may ask through window.aether, checked before anything is
// shown or signed. Pure functions: no chrome.* here, so they're unit-tested
// (test/requests.test.ts).
import { base64 } from "@scure/base";
import { addressBytes, x402Network, type X402PaymentRequirements } from "./chain";

/** EIP-1193's error codes, which dapp code already knows. */
export const ERR = {
  REJECTED: 4001, // the person said no
  UNAUTHORIZED: 4100, // the site isn't connected, or the wallet is locked
  UNSUPPORTED: 4200, // no such method
  INVALID_PARAMS: -32602,
  INTERNAL: -32603,
} as const;

export class ProviderError extends Error {
  constructor(readonly code: number, message: string) {
    super(message);
  }
}

export const METHODS = ["aether_requestAccounts", "aether_accounts", "aether_chainId", "aether_sendPayment", "aether_payX402"] as const;
export type Method = (typeof METHODS)[number];

export function isMethod(m: unknown): m is Method {
  return typeof m === "string" && (METHODS as readonly string[]).includes(m);
}

/**
 * Why the wallet won't send to an address, or undefined. aether-1 accounts
 * are 32 bytes (ML-DSA-44 keys). A 20-byte aether1 address is a module or
 * keyless address, or one a secp256k1 wallet (Keplr, Leap) made: no Aether
 * key signs for it, and aether-1 refuses ordinary sends to it.
 */
export function recipientProblem(to: string, from?: string): string | undefined {
  let bytes: Uint8Array;
  try {
    bytes = addressBytes(to);
  } catch {
    return "not an aether1 address";
  }
  if (bytes.length === 20) return "a 20-byte address, as Keplr or Leap make: no Aether key can sign for it, and aether-1 refuses sends to it";
  if (bytes.length !== 32) return `an address of ${bytes.length} bytes: Aether accounts have 32`;
  if (from && to === from) return "that's this account";
  return undefined;
}

export interface SendPayment {
  to: string;
  /** With its unit: "0.5 AETH" or "500000uaeth". */
  amount: string;
  memo: string;
}

const AMOUNT_RE = /^\s*(?:(\d+(?:\.\d{1,6})?)\s*AETH|(\d+)\s*uaeth)\s*$/i;

/** The amount in uaeth, or undefined if it isn't a positive AETH amount with its unit. */
export function uaethOf(amount: string): bigint | undefined {
  const m = AMOUNT_RE.exec(amount);
  if (!m) return undefined;
  let v: bigint;
  if (m[2] !== undefined) v = BigInt(m[2]);
  else {
    const [whole, frac = ""] = m[1].split(".");
    v = BigInt(whole) * 1_000_000n + BigInt((frac + "000000").slice(0, 6));
  }
  return v > 0n ? v : undefined;
}

/** "1.5 AETH" for 1500000n. */
export function aethText(uaeth: bigint): string {
  const whole = uaeth / 1_000_000n;
  const frac = (uaeth % 1_000_000n).toString().padStart(6, "0").replace(/0+$/, "");
  return `${whole}${frac ? "." + frac : ""} AETH`;
}

export function parseSendPayment(params: unknown): SendPayment {
  const p = (params ?? {}) as Record<string, unknown>;
  if (typeof p.to !== "string") throw new ProviderError(ERR.INVALID_PARAMS, "to: an aether1 address is required");
  const problem = recipientProblem(p.to);
  if (problem) throw new ProviderError(ERR.INVALID_PARAMS, `to: ${problem}`);
  if (typeof p.amount !== "string" || uaethOf(p.amount) === undefined) {
    throw new ProviderError(ERR.INVALID_PARAMS, 'amount: a positive amount with its unit, e.g. "0.5 AETH" or "500000uaeth"');
  }
  const memo = p.memo === undefined ? "" : p.memo;
  if (typeof memo !== "string" || memo.length > 256) throw new ProviderError(ERR.INVALID_PARAMS, "memo: text of at most 256 characters");
  return { to: p.to, amount: p.amount.trim(), memo };
}

/** x402 v2's PAYMENT-REQUIRED body. */
export interface PaymentRequired {
  x402Version: number;
  error?: string;
  resource?: { url?: string; description?: string; mimeType?: string };
  accepts: X402PaymentRequirements[];
}

export interface X402Request {
  requirement: X402PaymentRequirements;
  resource?: PaymentRequired["resource"];
  uaeth: bigint;
}

function decodeHeader(h: string): unknown {
  try {
    return JSON.parse(new TextDecoder().decode(base64.decode(h.trim())));
  } catch {
    throw new ProviderError(ERR.INVALID_PARAMS, "paymentRequired: the PAYMENT-REQUIRED header isn't base64 JSON");
  }
}

/**
 * The requirement the wallet will pay from a 402: params.paymentRequired is
 * the PAYMENT-REQUIRED header as the server sent it (or its decoded JSON).
 * Only the exact scheme, in uaeth, on this wallet's chain, to a 32-byte
 * account.
 */
export function parseX402(params: unknown, chainId: string): X402Request {
  const p = (params ?? {}) as Record<string, unknown>;
  const raw = typeof p.paymentRequired === "string" ? decodeHeader(p.paymentRequired) : p.paymentRequired;
  const pr = raw as PaymentRequired | undefined;
  if (!pr || typeof pr !== "object" || !Array.isArray(pr.accepts)) {
    throw new ProviderError(ERR.INVALID_PARAMS, "paymentRequired: the server's PAYMENT-REQUIRED header (x402 v2) is required");
  }
  if (pr.x402Version !== 2) throw new ProviderError(ERR.INVALID_PARAMS, `x402 version ${pr.x402Version}: this wallet pays x402 v2`);
  const network = x402Network(chainId);
  const req = pr.accepts.find((a) => a && a.scheme === "exact" && a.network === network && a.asset === "uaeth");
  if (!req) throw new ProviderError(ERR.INVALID_PARAMS, `none of the server's payment options is the exact scheme in AETH on ${network}`);
  if (typeof req.amount !== "string" || !/^[1-9][0-9]{0,30}$/.test(req.amount)) throw new ProviderError(ERR.INVALID_PARAMS, "the requirement's amount isn't a positive whole number of uaeth");
  if (typeof req.payTo !== "string") throw new ProviderError(ERR.INVALID_PARAMS, "the requirement has no payTo");
  const problem = recipientProblem(req.payTo);
  if (problem) throw new ProviderError(ERR.INVALID_PARAMS, `payTo: ${problem}`);
  let resource: PaymentRequired["resource"];
  if (pr.resource && typeof pr.resource === "object") {
    resource = {};
    for (const k of ["url", "description", "mimeType"] as const) {
      const v = str(pr.resource[k]);
      if (v !== undefined) resource[k] = v;
    }
  }
  return { requirement: req, resource, uaeth: BigInt(req.amount) };
}

function str(v: unknown): string | undefined {
  return typeof v === "string" ? v.slice(0, 500) : undefined;
}

/** The PAYMENT-SIGNATURE header for a signed exact payment (x402 v2: base64 of the PaymentPayload's JSON). */
export function paymentSignature(req: X402Request, payload: Record<string, unknown>): string {
  const body = { x402Version: 2, ...(req.resource ? { resource: req.resource } : {}), accepted: req.requirement, payload };
  return base64.encode(new TextEncoder().encode(JSON.stringify(body)));
}

/** A site's origin as the person should read it: scheme and host, nothing else. */
export function originOf(url: string | undefined): string | undefined {
  if (!url) return undefined;
  try {
    const u = new URL(url);
    if (u.protocol !== "https:" && u.protocol !== "http:") return undefined;
    return u.origin;
  } catch {
    return undefined;
  }
}

/**
 * Which of the wallet's own pages a message came from, by the sender's URL
 * (the caller has already checked it is one of the extension's pages).
 */
export type OwnPage = "popup" | "approve" | "other";

export function ownPageOf(url: string | undefined): OwnPage {
  let path = "";
  try {
    path = new URL(url ?? "").pathname;
  } catch {
    return "other";
  }
  if (path === "/popup.html") return "popup";
  if (path === "/approve.html") return "approve";
  return "other";
}

/**
 * Whether a message counts as the person using the wallet, which pushes
 * the auto-lock out (audit3 WAL-4).
 *
 * The popup opens only when the person clicks the toolbar button and closes
 * when it loses focus, so everything it asks counts. The approval window is
 * opened by a website's request and keeps the worker awake on a timer while
 * it waits, so there only the person's own answers count: unlocking, and
 * approving or rejecting. A website's requests never count (the caller
 * doesn't ask this for them): any page, connected or not, could otherwise
 * keep the wallet unlocked by asking for the chain ID every few minutes, or
 * by leaving an approval window open.
 */
export function countsAsUse(page: OwnPage, op: string): boolean {
  if (page === "popup") return true;
  if (page === "approve") return op === "unlock" || op === "decide";
  return false;
}
