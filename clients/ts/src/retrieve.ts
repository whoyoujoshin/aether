// Pay-once retrieval (docs/PAID-RETRIEVAL.md), the buyer's side, as Go's
// package paywall does it (retrieve.go): a buyer that paid and lost the
// response reads it again instead of paying again.
//
// A seller that turned it on keeps each paid response for 24 hours and
// serves it at PAID_PATH_PREFIX + the purchase ID to the buyer alone: the
// request must be signed now by the key of the account that paid
// (PAID_AUTH_HEADER). The purchase ID is no secret and opens nothing by
// itself: it is a hash of public facts (who paid whom, with which
// payment), which a buyer computes from what it paid. Each signed request
// is good once, for five minutes.
//
// Shared vectors: clients/testdata/paidretrieval.json.

import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";
import { base64 } from "@scure/base";
import type { Key } from "./keys.js";
import { trimAnswerSpace } from "./promise.js";
import { RECEIPT_HEADER } from "./receipt.js";

/** Where a paywall serves kept paid responses: PAID_PATH_PREFIX + the purchase ID. */
export const PAID_PATH_PREFIX = "/x402/paid/";
/** The response header that carries a kept paid response's purchase ID. */
export const PURCHASE_HEADER = "X-AETHER-PURCHASE";
/** The request header that carries the buyer's signed request to read a kept paid response again. */
export const PAID_AUTH_HEADER = "X-AETHER-PAID-AUTH";
/** The response header with the HTTP status the kept response was first served with. */
export const PAID_STATUS_HEADER = "X-AETHER-PAID-STATUS";
/** How long a paid response is kept, in seconds. */
export const PAID_RESPONSE_TTL_SECONDS = 86_400;
/** Retrieval errors, in the JSON answer's "error". */
export const ERR_PAID_AUTH_REQUIRED = "auth_required";
export const ERR_PAID_AUTH_REPLAYED = "auth_replayed";
export const ERR_NO_PURCHASE = "no_purchase";

const PURCHASE_DOMAIN = "aether-x402-purchase/v1\n";
const PAID_READ_DOMAIN = "aether-x402-paid-read/v1\n";
const MAX_KEPT_BYTES = 4 << 20;
const HASH = /^[0-9a-f]{64}$/;

const utf8 = new TextEncoder();
const lines = (domain: string, ...fields: string[]) => utf8.encode(domain + fields.map((f) => f + "\n").join(""));

/**
 * Names one paid response: the hex SHA-256 of the network, the payee,
 * the scheme, the payer and the payment (a transaction hash, a request ID
 * or an escrow id), a line each under a domain line.
 */
export function purchaseId(network: string, payTo: string, scheme: string, payer: string, payment: string): string {
  return bytesToHex(sha256(lines(PURCHASE_DOMAIN, network, payTo, scheme, payer, purchasePayment(scheme, payment))));
}

/** The schemes whose payment is a transaction hash. */
const TX_HASH_SCHEMES = new Set(["aether-memo", "exact", "upto"]);

/**
 * A payment as a purchase ID names it. Where the payment is a transaction
 * hash (aether-memo, exact, upto) it is the hash as the paywall reads it:
 * without the space around it and with a to z in upper case (only those:
 * toUpperCase would also change other letters), so a hash held in lower
 * case names the same purchase. A request ID or an escrow id is taken as
 * it is.
 */
export function purchasePayment(scheme: string, payment: string): string {
  if (!TX_HASH_SCHEMES.has(scheme)) return payment;
  return trimAnswerSpace(payment).replace(/[a-z]/g, (c) => String.fromCharCode(c.charCodeAt(0) - 32));
}

/** Whether id has the form of a purchase ID. */
export function isPurchaseId(id: string): boolean {
  return typeof id === "string" && HASH.test(id);
}

/** The exact bytes account signs to read the response kept under purchase id at the service paid at payTo. */
export function paidReadMessage(network: string, payTo: string, id: string, account: string, timestamp: number): Uint8Array {
  return lines(PAID_READ_DOMAIN, network, payTo, id, account, String(timestamp));
}

/** The PAID_AUTH_HEADER value: key's signed request, at timestamp (unix seconds), to read purchase id again. */
export function paidAuthHeader(key: Key, network: string, payTo: string, id: string, timestamp: number): string {
  const sig = key.sign(paidReadMessage(network, payTo, id, key.address, timestamp), { deterministic: true });
  return base64.encode(utf8.encode(JSON.stringify({ account: key.address, pubKey: base64.encode(key.publicKey), timestamp, signature: base64.encode(sig) })));
}

/**
 * Where purchase id is read again, for a service reached at serviceUrl
 * whose offer names retrieveUrl ("": at the service's origin). A
 * retrieveUrl on another host than the service's throws: a signed request
 * must not be sent to wherever an offer points.
 */
export function paidRecordUrl(serviceUrl: string, retrieveUrl: string, id: string): string {
  if (!isPurchaseId(id)) throw new Error("not a purchase ID");
  const parse = (s: string) => {
    try {
      return new URL(s);
    } catch {
      return undefined;
    }
  };
  const su = parse(serviceUrl);
  if (!su || su.host === "" || (su.protocol !== "http:" && su.protocol !== "https:")) throw new Error(`${JSON.stringify(serviceUrl)} is not an http(s) URL`);
  let base = `${su.protocol}//${su.host}${PAID_PATH_PREFIX}`;
  if (retrieveUrl) {
    const cu = parse(retrieveUrl);
    if (!cu || cu.protocol !== su.protocol || cu.host !== su.host || cu.search !== "" || cu.hash !== "" || retrieveUrl.includes("#") || retrieveUrl.includes("?") || !cu.pathname.endsWith(PAID_PATH_PREFIX)) {
      throw new Error(`the service's retrieveUrl ${JSON.stringify(retrieveUrl)} is not under ${su.protocol}//${su.host}`);
    }
    base = `${cu.protocol}//${cu.host}${cu.pathname}`;
  }
  return base + id;
}

/** A paid response read again. */
export interface Retrieved {
  /** The HTTP status it was first served with. */
  status: number;
  contentType: string;
  body: Uint8Array;
  /** The X-PAYMENT-RECEIPT header it was served with ("" for none). */
  receipt: string;
}

/** retrievePaid's error when the service keeps nothing for this buyer under the ID. */
export class NotKeptError extends Error {
  constructor() {
    super("the service keeps no response for this purchase");
  }
}

/**
 * Reads purchase id again from target (paidRecordUrl), as key's account,
 * signing the request now. doFetch must not follow redirects (paidFetch).
 * Throws NotKeptError if the seller keeps nothing under the ID for this
 * account: it was never kept, it is another account's, or its 24 hours
 * are over.
 */
export async function retrievePaid(
  doFetch: typeof fetch, target: string, key: Key, network: string, payTo: string, id: string, opts: { nowMs?: number; limit?: number } = {},
): Promise<Retrieved> {
  const auth = paidAuthHeader(key, network, payTo, id, Math.floor((opts.nowMs ?? Date.now()) / 1000));
  const res = await doFetch(target, { method: "GET", redirect: "manual", headers: { [PAID_AUTH_HEADER]: auth } });
  const limit = opts.limit ?? MAX_KEPT_BYTES;
  const whole = new Uint8Array(await res.arrayBuffer());
  const body = whole.length > limit ? whole.subarray(0, limit) : whole;
  if (res.status === 200) {
    if (res.headers.get(PURCHASE_HEADER) !== id) throw new Error(`${target} answered 200 without this purchase's ID: not a kept response`);
    const status = Number.parseInt(res.headers.get(PAID_STATUS_HEADER) ?? "", 10);
    return { status: Number.isInteger(status) ? status : 0, contentType: res.headers.get("Content-Type") ?? "", body, receipt: res.headers.get(RECEIPT_HEADER) ?? "" };
  }
  if (res.status === 404) throw new NotKeptError();
  throw new Error(`${target} answered HTTP ${res.status}: ${new TextDecoder().decode(body.subarray(0, 200)).trim()}`);
}
