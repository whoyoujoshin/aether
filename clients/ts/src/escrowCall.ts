// Escrowed calls (x402 scheme aether-escrow, docs/ESCROWED-CALLS.md), the
// buyer's side, as Go's package paywall and agentmcp do it:
//
//  1. The 402's aether-escrow offer names the price, the payee, the
//     arbiters the seller accepts, the dispute window and an invoice.
//  2. The buyer locks the price in an x/escrow escrow: payee payTo, one of
//     the offer's arbiters, released at its deadline, with terms that
//     commit to the invoice, the method and the request body (callTerms).
//  3. It repeats the request with X-PAYMENT naming the escrow. One escrow
//     buys one response.
//  4. The seller is paid at the deadline unless the arbiter refunds the
//     escrow first. The buyer may release it sooner (releaseCallEscrow),
//     read the seller's record of the call (getEscrowedCall), or ask the
//     arbiter for a ruling (disputeCall).
//
// The chain knows nothing of this: call: terms mean nothing to x/escrow.

import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";
import { base64 } from "@scure/base";
import type { AetherClient } from "./client.js";
import { formatAmount, type Asset } from "./amount.js";
import { createEscrowMsg, escrowCreatedId, escrowState, getEscrow, releaseEscrowMsg } from "./escrow.js";
import { goJsonString, knownArbiterOf } from "./jobs.js";
import { Key, isAddress } from "./keys.js";
import { isPromiseBroken, promiseHash, promiseProblem, samePromise, type AnswerPromise } from "./promise.js";
import { PaymentError, SCHEME_ESCROW, fetchPaid, paidFetch, presentAgain, type FetchPaidOptions, type FetchPaidResult, type PaymentRequired, type PaymentRequirements } from "./paywall.js";
import { RECEIPT_HEADER, checkReceipt, decodeReceipt, payeeSigner, verifyReceipt, type Receipt, type ReceiptDelegation } from "./receipt.js";
import type { AccountKeys } from "./rotation.js";

/** Starts the terms of an escrowed call's escrow. */
export const CALL_TERMS_PREFIX = "call:v1:";
/** Where a paywall serves an escrowed call's record: CALL_PATH_PREFIX + the escrow id. */
export const CALL_PATH_PREFIX = "/x402/call/";
/** Carries a signed request to read a call's stored response, from its buyer or its arbiter. */
export const CALL_AUTH_HEADER = "X-AETHER-CALL-AUTH";
/** How many arbiters an offer may name. */
export const MAX_ESCROW_ARBITERS = 2;
/** A buyer's claims: no response arrived, or one did and it isn't what the service sells. */
export const CLAIM_NOTHING = "nothing";
export const CLAIM_BAD = "bad";
/** The most bytes of the buyer's own words about a call. */
export const MAX_CLAIM_DETAIL = 2000;

const CALL_TERMS_DOMAIN = "aether-x402-call/v1\n";
const CALL_READ_DOMAIN = "aether-x402-call-read/v1\n";
const ESCROW_OFFER_DOMAIN = "aether-x402-escrow-offer/v1\n";
const CALL_CLAIM_DOMAIN = "aether-x402-call-claim/v1\n";
// What x/escrow accepts for a deadline: a minute to a year from the block.
const ESCROW_MIN_SECONDS = 60;
const ESCROW_MAX_SECONDS = 365 * 86_400;
const MAX_UINT64 = (1n << 64n) - 1n;
// How often an escrow the seller's node can't see yet is presented again.
const ESCROW_PROOF_RETRIES = 5;
const MAX_RECORD_BYTES = 4 << 20;

const utf8 = new TextEncoder();
const lines = (domain: string, ...fields: string[]) => utf8.encode(domain + fields.map((f) => f + "\n").join(""));
const encodeHeader = (json: string) => base64.encode(utf8.encode(json));
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

/** The lowercase hex SHA-256 of b: a request body's hash, as receipts and callTerms state it. */
export function hashHex(b: Uint8Array | string): string {
  return bytesToHex(sha256(typeof b === "string" ? utf8.encode(b) : b));
}

/**
 * What a notary is given for a receipt: the hex SHA-256 of the
 * X-PAYMENT-RECEIPT header value, byte for byte as the buyer received it.
 */
export function receiptHeaderHash(header: string): string {
  return hashHex(header);
}

/**
 * The terms of the escrow paying for one call: "call:v1:" and the hex
 * SHA-256 of the invoice, the method and the request body's hex SHA-256, a
 * line each under a domain line. The invoice already names the path, so
 * the path isn't hashed again: a proxy may strip a prefix from it.
 */
export function callTerms(invoice: string, method: string, requestHash: string): string {
  return CALL_TERMS_PREFIX + hashHex(lines(CALL_TERMS_DOMAIN, invoice, method.toUpperCase(), requestHash));
}

/** Whether terms are shaped like callTerms' result. */
export function isCallTerms(terms: string): boolean {
  return terms.startsWith(CALL_TERMS_PREFIX) && /^[0-9a-f]{64}$/.test(terms.slice(CALL_TERMS_PREFIX.length));
}

/** An aether-escrow offer as a buyer reads it. */
export interface EscrowOffer {
  payTo: string;
  denom: string;
  invoice: string;
  price: bigint;
  arbiters: string[];
  /** How long the buyer has to dispute, and the longest the escrow may run, in seconds. */
  windowSeconds: number;
  maxSeconds: number;
  /** The seller also serves an escrow that refunds at its deadline. */
  refundAtExpiry: boolean;
  /** The offer's callUrl, unchecked: see callRecordUrl. */
  callUrl: string;
  /** The offer signed by the seller's receipt key ("" from a seller that signs nothing), unchecked: see verifyEscrowOffer and escrowOfferMatches. */
  signedOffer: string;
  /** The offer's answer promise (extra.answer), unchecked like signedOffer: it binds the seller only as part of the signed offer. */
  answer?: AnswerPromise;
}

/**
 * Checks an aether-escrow offer from a 402 and returns what a buyer needs
 * to lock the escrow. Throws on an offer that must not be paid.
 */
export function readEscrowOffer(req: PaymentRequirements): EscrowOffer {
  if (req?.scheme !== SCHEME_ESCROW) throw new Error(`not an ${SCHEME_ESCROW} offer`);
  const extra = req.extra ?? {};
  const amount = typeof req.maxAmountRequired === "string" && /^\+?[0-9]+$/.test(req.maxAmountRequired) ? BigInt(req.maxAmountRequired) : 0n;
  if (amount <= 0n || amount > MAX_UINT64) throw new Error("the offer's price is invalid");
  if (typeof req.payTo !== "string" || !isAddress(req.payTo)) throw new Error(`the offer's payTo ${JSON.stringify(req.payTo)} is not a valid address`);
  if (typeof req.asset !== "string" || !/^[a-zA-Z][a-zA-Z0-9/:._-]{2,127}$/.test(req.asset)) throw new Error(`the offer's asset ${JSON.stringify(req.asset)} is not a denom`);
  const invoice = extra.invoice;
  if (typeof invoice !== "string" || invoice === "" || utf8.encode(invoice).length > 256 || /[\r\n]/.test(invoice)) throw new Error("the offer's invoice is missing or malformed");
  const arbiters = Array.isArray(extra.arbiters) ? extra.arbiters : [];
  if (arbiters.length < 1 || arbiters.length > MAX_ESCROW_ARBITERS) throw new Error(`the offer names ${arbiters.length} arbiters; one or two are allowed`);
  for (const a of arbiters) {
    if (typeof a !== "string" || !isAddress(a)) throw new Error(`the offer's arbiter ${JSON.stringify(a)} is not a valid address`);
    if (a === req.payTo) throw new Error("the offer names its own payee as arbiter");
  }
  const window = extra.disputeWindowSeconds ?? 0;
  const max = extra.maxEscrowSeconds ?? 0;
  if (!Number.isInteger(window) || !Number.isInteger(max) || window < ESCROW_MIN_SECONDS || max <= window || max > ESCROW_MAX_SECONDS) {
    throw new Error("the offer's dispute window is missing or outside what an escrow can hold");
  }
  const onExpiry = extra.onExpiry ?? "";
  if (onExpiry !== "release" && onExpiry !== "" && onExpiry !== "any") throw new Error(`the offer's onExpiry ${JSON.stringify(onExpiry)} is neither release nor any`);
  const answer = extra.answer ?? undefined;
  const problem = promiseProblem(answer);
  if (problem) throw new Error(`the offer's ${problem}`);
  return {
    payTo: req.payTo, denom: req.asset, invoice, price: amount, arbiters: [...arbiters], windowSeconds: window, maxSeconds: max,
    refundAtExpiry: onExpiry === "any", callUrl: extra.callUrl ?? "", signedOffer: extra.signedOffer ?? "", ...(answer ? { answer } : {}),
  };
}

/**
 * How long a buyer's escrow runs, in seconds: the window plus half the
 * room the offer leaves, so the escrow's block and a skewed clock fit on
 * either side.
 */
export function escrowExpiresIn(o: Pick<EscrowOffer, "windowSeconds" | "maxSeconds">): number {
  return Math.round(o.windowSeconds + (o.maxSeconds - o.windowSeconds) / 2);
}

/** The deadline (unix seconds) a buyer locking the escrow at nowMs gives it. */
export function escrowExpiresAt(o: Pick<EscrowOffer, "windowSeconds" | "maxSeconds">, nowMs: number = Date.now()): number {
  return Math.floor(nowMs / 1000 + o.windowSeconds + (o.maxSeconds - o.windowSeconds) / 2);
}

/** The aether-escrow offer of one 402, signed with the key that signs the service's receipts: the decoded extra.signedOffer. */
export interface SignedEscrowOffer {
  network: string;
  payTo: string;
  invoice: string;
  arbiters: string[];
  disputeWindowSeconds: number;
  maxEscrowSeconds: number;
  /** Where the call's record will be, less the escrow id (absent when the paywall doesn't know its public URL). */
  callUrl?: string;
  at: number;
  signer: string; // base64 ML-DSA-44 public key
  signature: string; // base64, over escrowOfferMessage
  delegation?: ReceiptDelegation;
  /** What the seller promises about the answer (promise.ts). Covered by the signature. */
  answer?: AnswerPromise;
}

/**
 * The exact bytes a signed escrow offer's signature covers. An offer with
 * an answer promise signs one more line, "answer:" and the promise's
 * hash; one without signs what it always did.
 */
export function escrowOfferMessage(
  o: Pick<SignedEscrowOffer, "network" | "payTo" | "invoice" | "arbiters" | "disputeWindowSeconds" | "maxEscrowSeconds" | "callUrl" | "at"> & { answer?: AnswerPromise | null },
): Uint8Array {
  const fields = [o.network, o.payTo, o.invoice, o.arbiters.join(","), String(o.disputeWindowSeconds), String(o.maxEscrowSeconds), o.callUrl ?? "", String(o.at)];
  if (o.answer !== undefined && o.answer !== null) fields.push(`answer:${promiseHash(o.answer)}`);
  return lines(ESCROW_OFFER_DOMAIN, ...fields);
}

/** Reads an extra.signedOffer value (undefined if unreadable). */
export function decodeEscrowOffer(s: string): SignedEscrowOffer | undefined {
  try {
    const v = JSON.parse(new TextDecoder().decode(base64.decode(s)));
    return v && typeof v === "object" && !Array.isArray(v) ? (v as SignedEscrowOffer) : undefined;
  } catch {
    return undefined;
  }
}

/**
 * Checks that o was signed for its payee: by the key that signs for payTo,
 * or by a key payTo delegated its receipts to. Returns why not, or
 * undefined if it was. keys as verifyReceipt's: omitted, a key must hash
 * to the payee's address.
 */
export function verifyEscrowOffer(o: SignedEscrowOffer, keys?: AccountKeys): string | undefined {
  const text = (v: unknown): v is string => typeof v === "string";
  if (!o || !text(o.payTo) || o.payTo === "" || !text(o.invoice) || o.invoice === "" || !text(o.network) || !Array.isArray(o.arbiters) || o.arbiters.length < 1 || o.arbiters.length > MAX_ESCROW_ARBITERS) {
    return "escrow offer: malformed";
  }
  const promise = promiseProblem(o.answer);
  if (promise) return `escrow offer: ${promise}`;
  for (const a of o.arbiters) if (!text(a) || a === "" || /[,\n]/.test(a)) return "escrow offer: malformed";
  if (!Number.isInteger(o.disputeWindowSeconds) || !Number.isInteger(o.maxEscrowSeconds) || !Number.isInteger(o.at) || (o.callUrl !== undefined && !text(o.callUrl))) return "escrow offer: malformed";
  const { pub, problem } = payeeSigner(o.payTo, o.signer, o.delegation, o.at, keys);
  if (!pub) return `escrow offer: ${problem}`;
  let ok = false;
  try {
    ok = Key.verify(pub, escrowOfferMessage(o), base64.decode(o.signature));
  } catch {
    // not base64
  }
  return ok ? undefined : "escrow offer: bad signature";
}

/** Whether o is the signed form of the plain offer from a 402 on network: a buyer checks it before locking anything. */
export function escrowOfferMatches(o: SignedEscrowOffer, network: string, plain: EscrowOffer): boolean {
  return o.network === network && o.payTo === plain.payTo && o.invoice === plain.invoice && (o.callUrl ?? "") === plain.callUrl &&
    o.disputeWindowSeconds === plain.windowSeconds && o.maxEscrowSeconds === plain.maxSeconds &&
    o.arbiters.length === plain.arbiters.length && o.arbiters.every((a, i) => a === plain.arbiters[i]) && samePromise(o.answer, plain.answer);
}

/**
 * The arbiter a call's escrow names: the one the caller asked for if the
 * seller accepts it, else the seller's first arbiter that this network's
 * operators run. An arbiter only the seller vouches for is no protection,
 * so it is never taken silently.
 */
export function pickArbiter(chainId: string, offer: Pick<EscrowOffer, "arbiters">, asked = ""): string {
  if (asked) {
    if (offer.arbiters.includes(asked)) return asked;
    throw new PaymentError("PAYMENT_UNSUPPORTED", `the service doesn't accept ${asked} as arbiter; it accepts ${offer.arbiters.join(", ")}. Nothing was paid`);
  }
  const known = offer.arbiters.find((a) => knownArbiterOf(chainId, a));
  if (known) return known;
  throw new PaymentError("ARBITER_NOT_KNOWN", `the service's arbiters (${offer.arbiters.join(", ")}) aren't ones this network's operators run, so a refund would depend on someone only the seller vouches for. Nothing was paid: pass escrowArbiter to accept one of them, or pay without escrow`);
}

/** An aether-escrow X-PAYMENT header value. txHash is for the buyer's and the seller's records: the paywall reads the escrow itself. */
export function escrowPaymentHeader(network: string, invoice: string, escrowId: bigint | number, txHash = ""): string {
  // Written by hand: an escrow id is a uint64, which JSON.stringify can't
  // write, and the bytes are Go's (encoding/json's escaping, field order).
  const payload = `{"invoice":${goJsonString(invoice)},"escrowId":${BigInt(escrowId)}${txHash ? `,"txHash":${goJsonString(txHash)}` : ""}}`;
  return encodeHeader(`{"x402Version":1,"scheme":${goJsonString(SCHEME_ESCROW)},"network":${goJsonString(network)},"payload":${payload}}`);
}

/**
 * Where the call paid by escrow id is read, for a service reached at
 * serviceUrl whose offer names callUrl ("" when it names none: the record
 * is then at the service's origin). A callUrl on another host than the
 * service's throws: the record is the seller's word, and a signed read
 * request must not be sent to wherever an offer points.
 */
export function callRecordUrl(serviceUrl: string, callUrl: string, id: bigint | number): string {
  const parse = (s: string) => {
    try {
      return new URL(s);
    } catch {
      return undefined;
    }
  };
  const su = parse(serviceUrl);
  if (!su || su.host === "" || (su.protocol !== "http:" && su.protocol !== "https:")) throw new Error(`${JSON.stringify(serviceUrl)} is not an http(s) URL`);
  let base = `${su.protocol}//${su.host}${CALL_PATH_PREFIX}`;
  if (callUrl) {
    const cu = parse(callUrl);
    if (!cu || cu.protocol !== su.protocol || cu.host !== su.host || cu.search !== "" || cu.hash !== "" || callUrl.includes("#") || callUrl.includes("?") || !cu.pathname.endsWith(CALL_PATH_PREFIX)) {
      throw new Error(`the service's callUrl ${JSON.stringify(callUrl)} is not under ${su.protocol}//${su.host}`);
    }
    base = `${cu.protocol}//${cu.host}${cu.pathname}`;
  }
  return base + BigInt(id).toString();
}

/** The exact bytes account signs to read the response stored for escrow id at the service paid at payTo. */
export function callReadMessage(network: string, payTo: string, escrowId: bigint | number, account: string, timestamp: number): Uint8Array {
  return lines(CALL_READ_DOMAIN, network, payTo, BigInt(escrowId).toString(), account, String(timestamp));
}

const signedHeader = (key: Key, msg: Uint8Array, timestamp: number) =>
  encodeHeader(JSON.stringify({ account: key.address, pubKey: base64.encode(key.publicKey), timestamp, signature: base64.encode(key.sign(msg, { deterministic: true })) }));

/** Signs a read of escrow id's call as key's account: the X-AETHER-CALL-AUTH value. timestamp is unix seconds. */
export function callAuthHeader(key: Key, network: string, payTo: string, escrowId: bigint | number, timestamp: number): string {
  return signedHeader(key, callReadMessage(network, payTo, escrowId, key.address, timestamp), timestamp);
}

/**
 * The exact bytes a claim's signature covers: the arbiter it is made to,
 * the escrow, the claim and the hash of the buyer's own words. It shares
 * nothing with callReadMessage, so a signed read of the seller's record
 * can't be passed to an arbiter as a claim.
 */
export function callClaimMessage(network: string, arbiter: string, escrowId: bigint | number, account: string, claim: string, detail: string, timestamp: number): Uint8Array {
  return lines(CALL_CLAIM_DOMAIN, network, arbiter, BigInt(escrowId).toString(), account, claim, hashHex(detail), String(timestamp));
}

/** Whether claim is one an arbiter knows. */
export function validClaim(claim: string): boolean {
  return claim === CLAIM_NOTHING || claim === CLAIM_BAD;
}

/** Signs a claim about the call paid by escrow id, to its arbiter, as key's account (the escrow's payer): the dispute's "auth". */
export function callClaimHeader(key: Key, network: string, arbiter: string, escrowId: bigint | number, claim: string, detail: string, timestamp: number): string {
  if (!validClaim(claim)) throw new Error(`claim ${JSON.stringify(claim)}: "${CLAIM_NOTHING}" (no response arrived) or "${CLAIM_BAD}" (it isn't what the service sells)`);
  const n = utf8.encode(detail).length;
  if (n > MAX_CLAIM_DETAIL) throw new Error(`the claim's detail is ${n} bytes; at most ${MAX_CLAIM_DETAIL}`);
  return signedHeader(key, callClaimMessage(network, arbiter, escrowId, key.address, claim, detail, timestamp), timestamp);
}

/**
 * Verifies r as the seller's signed receipt for the call paid by an
 * escrow: signed for the escrow's payee, naming this escrow, its payer and
 * this network, and (given the invoice the seller's record holds) a
 * request the escrow's terms commit to. Returns the problem, or undefined.
 * What it says was answered is the caller's to weigh.
 */
export function checkCallReceipt(
  r: Receipt | undefined, network: string, escrow: { id: bigint | number; payer: string; payee: string; terms: string }, invoice = "", keys?: AccountKeys,
): string | undefined {
  if (!r) return "receipt: none";
  const bad = verifyReceipt(r, keys);
  if (bad) return bad;
  const checks: [string, string, string][] = [
    ["network", r.network, network], ["payTo", r.payTo, escrow.payee], ["payer", r.payer, escrow.payer],
    ["scheme", r.scheme, SCHEME_ESCROW], ["payment", r.payment, BigInt(escrow.id).toString()],
  ];
  for (const [name, got, want] of checks) if (got !== want) return `receipt: ${name} is ${JSON.stringify(got)}, not ${JSON.stringify(want)}`;
  if (invoice && callTerms(invoice, r.method, r.requestHash) !== escrow.terms) return "receipt: it is for another request than the escrow's terms commit to";
  return undefined;
}

/**
 * The chain's rule for who signs for payTo, read once: the key stored on
 * the account, or the key its address hashes from while none is stored. A
 * lookup that failed refuses every key (fail closed).
 */
async function payeeKeys(client: AetherClient, payTo: string): Promise<AccountKeys> {
  try {
    const stored = await client.accountPubKey(payTo);
    return { accountPubKey: (a) => {
      if (a !== payTo) throw new Error(`the key of ${a} wasn't read`);
      return stored;
    } };
  } catch (e) {
    return { accountPubKey: () => { throw e; } };
  }
}

/** A failure after the escrow was made keeps its transaction, so the caller knows money is locked. */
async function afterEscrow<T>(id: bigint, txHash: string, request: () => Promise<T>): Promise<T> {
  try {
    return await request();
  } catch (e) {
    if (e instanceof PaymentError) throw e.txHash ? e : new PaymentError(e.code, e.message, txHash);
    throw new PaymentError("REQUEST_FAILED", `${(e as Error).message} -- escrow ${id} is locked; present it again (presentEscrowPayment) to collect the response`, txHash);
  }
}

function refusedEscrow(pr: PaymentRequired, id: bigint, txHash: string, arbiter: string): PaymentError {
  const reason = pr?.error ?? "";
  const message = pr?.message ?? "";
  switch (reason) {
    case "invoice_already_redeemed":
      return new PaymentError("PAYMENT_ALREADY_REDEEMED", `the server already answered for escrow ${id} (probably an earlier call whose reply was lost) and serves one response per escrow: getEscrowedCall reads the stored response`, txHash);
    case "escrow_not_open":
      return new PaymentError("PAYMENT_PENDING", `the server can't see escrow ${id} as open: its node is behind, or the escrow is settled already. If it is open, present it again (presentEscrowPayment)`, txHash);
    case "escrow_mismatch":
    case "invoice_expired":
      return new PaymentError("PAYMENT_REJECTED", `the server won't serve escrow ${id} (${reason}: ${message}). The price is locked and pays the seller at the deadline unless it is refunded: ask the seller to refund it, or disputeCall: the arbiter${arbiter ? ` (${arbiter})` : ""} refunds a call the seller signed no receipt for`, txHash);
    default:
      return new PaymentError("PAYMENT_REJECTED", `the server refused escrow ${id} (${reason}): ${message}`, txHash);
  }
}

/**
 * Repeats a request with proof of its escrow (after payment_pending, or a
 * reply that was lost): send must make the same request, method and body,
 * with the X-PAYMENT it is given. An escrow the seller's node can't see
 * yet is presented again a few times.
 */
export async function presentEscrowPayment(
  client: AetherClient, invoice: string, escrowId: bigint | number, txHash: string, send: (payment: string) => Promise<Response>,
  opts: { retryMs?: number; arbiter?: string } = {},
): Promise<Response> {
  const id = BigInt(escrowId);
  const proof = escrowPaymentHeader(client.chainId, invoice, id, txHash);
  for (let attempt = 0; ; attempt++) {
    const resp = await afterEscrow(id, txHash, () => send(proof));
    if (resp.status !== 402) return resp;
    const pr = (await resp.json().catch(() => ({}))) as PaymentRequired;
    if (pr.error === "escrow_not_open" && attempt < ESCROW_PROOF_RETRIES) {
      await sleep(opts.retryMs ?? 3000);
      continue;
    }
    throw refusedEscrow(pr, id, txHash, opts.arbiter ?? "");
  }
}

/**
 * fetchPaid's aether-escrow path, after a 402: req is the 402's escrow
 * offer in maxAmount's asset (undefined: it made none). Use fetchPaid with
 * escrow: true.
 */
export async function fetchEscrowed(
  client: AetherClient, key: Key, url: string, method: string, body: Uint8Array, req: PaymentRequirements | undefined,
  asset: Asset, maxAmount: bigint, send: (p?: string) => Promise<Response>, opts: FetchPaidOptions,
): Promise<FetchPaidResult> {
  if (!req) {
    throw new PaymentError("PAYMENT_UNSUPPORTED", `the service doesn't offer escrowed calls (${SCHEME_ESCROW}) in ${asset.symbol} on ${client.chainId}. Nothing was paid: call without escrow to pay it directly`);
  }
  let offer: EscrowOffer;
  try {
    offer = readEscrowOffer(req);
  } catch (e) {
    throw new PaymentError("PAYMENT_UNSUPPORTED", `the service's escrow offer is unusable (${(e as Error).message}). Nothing was paid`);
  }
  if (offer.price > maxAmount) {
    throw new PaymentError("PRICE_EXCEEDS_MAX", `the server asks ${formatAmount(asset, offer.price)} (${offer.price}${asset.baseUnit}); maxAmount is ${formatAmount(asset, maxAmount)}. Nothing was paid`);
  }
  if (offer.payTo === key.address) throw new PaymentError("PAYMENT_UNSUPPORTED", "the service's payTo is this account: an escrow can't pay its own payer. Nothing was paid");
  const arbiter = pickArbiter(client.chainId, offer, (opts.escrowArbiter ?? "").trim());
  if (arbiter === key.address) throw new PaymentError("PAYMENT_UNSUPPORTED", "this account can't be the arbiter of its own call. Nothing was paid");
  const keys = await payeeKeys(client, offer.payTo);
  // The seller's signed offer is its consent to the arbiter: one that
  // doesn't check out would be useless in a dispute, so it is refused
  // before anything is locked. An offer with none at all is refused
  // too, unless the caller opts in: the arbiter rules on a "the answer
  // is bad" claim only where the seller agreed to it.
  if (!offer.signedOffer) {
    if (!opts.allowUnsignedEscrow) {
      throw new PaymentError("ESCROW_OFFER_UNSIGNED",
        "the service's escrow offer isn't signed (no extra.signedOffer): nothing shows the seller agreed to the arbiter, so a dispute may have nothing to rule on. Nothing was paid: pay without escrow, or pass allowUnsignedEscrow to lock the price all the same (for devnets)");
    }
  } else {
    const so = decodeEscrowOffer(offer.signedOffer);
    const problem = !so ? "it is unreadable" : verifyEscrowOffer(so, keys) ?? (escrowOfferMatches(so, client.chainId, offer) ? undefined : "it isn't the offer the server made");
    if (problem) throw new PaymentError("PAYMENT_UNSUPPORTED", `the service's signed escrow offer doesn't check out (${problem}). Nothing was paid`);
  }

  const requestHash = hashHex(body);
  const terms = callTerms(offer.invoice, method, requestHash);
  const expiresAt = escrowExpiresAt(offer);
  const made = await client.signAndBroadcast(key, [createEscrowMsg({
    payer: key.address, payee: offer.payTo, arbiter, amount: offer.price, denom: offer.denom, expiresAt, onExpiry: "release", terms,
  })]);
  if (made.status === "failed") throw new PaymentError("TX_REJECTED", `the escrow was rejected: ${made.log}`, made.hash);
  const conf = await client.waitForTransaction(made.hash, opts.confirmTimeoutMs ?? 150_000);
  if (conf.status === "failed") throw new PaymentError("TX_FAILED", `the escrow failed on chain: ${conf.log}`, made.hash);
  const aeth = asset.denom === "uaeth";
  const base: Partial<FetchPaidResult> = {
    scheme: SCHEME_ESCROW, txHash: made.hash, invoice: offer.invoice, asset, amount: offer.price, ...(aeth ? { amountUaeth: offer.price } : {}),
    arbiter, disputeUntil: expiresAt, method, requestHash, ...(offer.signedOffer ? { signedOffer: offer.signedOffer } : {}),
  };
  // Signed but not in a block yet: escrowCreatedId and presentEscrowPayment finish it, without locking money twice.
  if (conf.status === "pending") return { status: "payment_pending", ...base };
  const id = await afterEscrow(0n, made.hash, async () => {
    const got = await escrowCreatedId(client, made.hash);
    if (got === undefined) throw new Error("the escrow's transaction can't be read back");
    return got;
  });
  base.escrowId = id;
  try {
    base.callUrl = callRecordUrl(url, offer.callUrl, id);
  } catch {
    // An offer whose callUrl is elsewhere: no record URL is given.
  }

  const present = () => presentEscrowPayment(client, offer.invoice, id, made.hash, (p) => send(p), { retryMs: opts.escrowRetryMs, arbiter });
  // An answer the seller's paywall withheld for breaking its promise
  // uses up nothing: the escrow is presented once more.
  const response = await presentAgain(await present(), present, opts.promiseRetryMs);
  const broken = isPromiseBroken(response.status, new Uint8Array(await response.clone().arrayBuffer()));
  const out: FetchPaidResult = { status: "paid", response, ...base, ...(broken !== undefined ? { promiseBroken: broken } : {}) };
  const header = response.headers.get(RECEIPT_HEADER);
  if (!header) return out;
  const receipt = decodeReceipt(header);
  if (!receipt) return { ...out, receipt: { verified: false, problem: "the receipt is unreadable" } };
  const u = new URL(url);
  const problem = checkReceipt(receipt, {
    network: client.chainId, payTo: offer.payTo, payer: key.address, scheme: SCHEME_ESCROW, payment: id.toString(), amount: offer.price, denom: asset.denom,
    method, host: u.host, path: decodeURIComponent(u.pathname || "/"), requestBody: body,
    status: response.status, responseBody: new Uint8Array(await response.clone().arrayBuffer()),
  }, keys);
  return { ...out, receipt: { receipt, verified: !problem, problem } };
}

export interface ReleaseCallEscrowResult {
  status: "confirmed" | "pending";
  txHash: string;
  escrowId: bigint;
}

/**
 * Pays the seller of an escrowed call now, before its deadline: the
 * buyer's to do once the answer is good. Refuses an escrow whose terms
 * aren't an escrowed call's (PaymentError ESCROW_NOT_ALLOWED): a hire or
 * another escrow is released with releaseEscrowMsg.
 */
export async function releaseCallEscrow(client: AetherClient, key: Key, escrowId: bigint | number, opts: { confirmTimeoutMs?: number } = {}): Promise<ReleaseCallEscrowResult> {
  const id = BigInt(escrowId);
  if (id <= 0n) throw new PaymentError("INVALID_ARGUMENT", "escrowId is required");
  const e = await getEscrow(client, id);
  if (!e) {
    const st = await escrowState(client, id).catch(() => ({ status: "unknown" as const, by: undefined }));
    throw new PaymentError("ESCROW_NOT_FOUND", `escrow ${id} isn't open: ${st.status === "unknown" ? "it was settled moments ago, or it never existed" : `it was ${st.status}${st.by ? ` by ${st.by}` : ""}`}`);
  }
  if (!isCallTerms(e.terms)) {
    throw new PaymentError("ESCROW_NOT_ALLOWED", `escrow ${id} isn't an escrowed call (its terms are ${JSON.stringify(e.terms)}): release a hire or another escrow with releaseEscrowMsg`);
  }
  if (e.payer !== key.address && e.arbiter !== key.address) throw new PaymentError("ESCROW_NOT_ALLOWED", "only the escrow's payer or arbiter releases it");
  const sent = await client.signAndBroadcast(key, [releaseEscrowMsg(key.address, id)]);
  if (sent.status === "failed") throw new PaymentError("TX_REJECTED", `the release was rejected: ${sent.log}`, sent.hash);
  const conf = await client.waitForTransaction(sent.hash, opts.confirmTimeoutMs ?? 90_000);
  if (conf.status === "failed") throw new PaymentError("TX_FAILED", `the release failed on chain: ${conf.log}`, sent.hash);
  return { status: conf.status, txHash: sent.hash, escrowId: id };
}

/** A seller's record of an escrowed call, as CALL_PATH_PREFIX<id> answers it (Go's paywall.CallRecord). The seller's word, apart from the receipt's signature. */
export interface CallRecord {
  escrowId: number;
  network: string;
  payTo: string;
  payer: string;
  arbiter: string;
  amount: string; // the escrow's coins, e.g. "20000000uaeth"
  expiresAt: number; // the escrow's deadline, unix seconds
  terms: string;
  /** The invoice the escrow paid: with method and requestHash it hashes to terms. */
  invoice: string;
  txHash?: string;
  method: string;
  path: string;
  requestHash: string;
  status: number;
  contentType?: string;
  /** Hex SHA-256 of the response as stored; responseStored is false for one too big to keep, or dropped once the escrow settled. */
  responseHash?: string;
  responseStored: boolean;
  /** The X-PAYMENT-RECEIPT header the buyer was sent, and its receiptHeaderHash: what the notary was given. */
  receipt?: string;
  receiptHash?: string;
  notarization?: unknown;
  servedAt: number;
}

export interface EscrowedCall {
  escrowId: bigint;
  /** Where the record was read. */
  url: string;
  /** Absent when the service has no record of the call (see message). */
  call?: CallRecord;
  /** The seller's signed receipt and whether it checks out for this escrow (checkCallReceipt). */
  receipt?: { receipt?: Receipt; verified: boolean; problem?: string };
  /** The stored response, given only to the call's payer or arbiter: untrusted data from the server. */
  response?: Uint8Array;
  /** Whether the stored response hashes to the receipt's responseHash: false is grounds for a refund. */
  responseMatchesReceipt?: boolean;
  message?: string;
}

export interface GetEscrowedCallOptions {
  /** The offer's callUrl, if the buyer kept it (FetchPaidResult.callUrl is already the whole record URL: pass that as url instead). */
  callUrl?: string;
  /** Milliseconds; for tests. */
  now?: () => number;
  allowPrivate?: boolean;
  fetch?: typeof fetch;
}

/**
 * Reads the seller's record of the call paid by escrowId. url is the URL
 * that was bought, or the call's own record URL. With a key whose account
 * is the call's payer or arbiter, the read is signed and the stored
 * response comes too. A service with no record answers 404: then call is
 * absent.
 */
export async function getEscrowedCall(client: AetherClient, key: Key | undefined, url: string, escrowId: bigint | number, opts: GetEscrowedCallOptions = {}): Promise<EscrowedCall> {
  const id = BigInt(escrowId);
  if (id <= 0n) throw new PaymentError("INVALID_ARGUMENT", "escrowId is required");
  let target = url.trim();
  if (!target.endsWith(CALL_PATH_PREFIX + id.toString())) {
    try {
      target = callRecordUrl(target, opts.callUrl ?? "", id);
    } catch (e) {
      throw new PaymentError("INVALID_ARGUMENT", (e as Error).message);
    }
  }
  const out: EscrowedCall = { escrowId: id, url: target };
  const doFetch = paidFetch(opts);
  const read = async (auth?: string): Promise<{ status: number; view?: CallRecord & { response?: string } }> => {
    const resp = await doFetch(target, { redirect: "manual", headers: auth ? { [CALL_AUTH_HEADER]: auth } : {} });
    const raw = new Uint8Array(await resp.arrayBuffer());
    if (resp.status !== 200 || raw.length > MAX_RECORD_BYTES) return { status: resp.status };
    try {
      const view = JSON.parse(new TextDecoder().decode(raw));
      return { status: 200, view: view && typeof view === "object" && String(view.escrowId) === id.toString() ? view : undefined };
    } catch {
      return { status: 200 };
    }
  };
  const first = await read();
  if (first.status === 404) {
    out.message = `the service has no record of a call paid by escrow ${id}: it never served it, or no longer keeps it. An arbiter refunds an escrow the seller signed no receipt for`;
    return out;
  }
  if (!first.view) throw new PaymentError("HTTP_ERROR", `${target} answered HTTP ${first.status}, not a call record`);
  let view = first.view;
  // The signed read: only the call's payer or arbiter gets the response.
  if (key && (key.address === view.payer || key.address === view.arbiter)) {
    const auth = callAuthHeader(key, client.chainId, view.payTo, id, Math.floor((opts.now ?? Date.now)() / 1000));
    const signed = await read(auth).catch(() => undefined);
    if (signed?.view) view = signed.view;
  }
  const { response, ...rec } = view;
  out.call = rec;
  let receipt: Receipt | undefined;
  if (rec.receipt) {
    receipt = decodeReceipt(rec.receipt);
    if (!receipt) out.receipt = { verified: false, problem: "the receipt is unreadable" };
    else {
      const problem = checkCallReceipt(receipt, client.chainId, { id, payer: rec.payer, payee: rec.payTo, terms: rec.terms }, rec.invoice, await payeeKeys(client, rec.payTo));
      out.receipt = { receipt, verified: !problem, problem };
    }
  }
  if (typeof response === "string") {
    try {
      out.response = base64.decode(response);
    } catch {
      throw new PaymentError("HTTP_ERROR", "the stored response isn't base64");
    }
    if (receipt) out.responseMatchesReceipt = hashHex(out.response) === receipt.responseHash;
  } else if (rec.responseStored) {
    out.message = "the service keeps the response and gives it only to the call's payer or arbiter; this key is neither";
  } else {
    out.message = "the service no longer keeps this call's response (its escrow is settled), or never stored it";
  }
  return out;
}

/** What a ruling request may carry beside the escrow id: what the buyer kept of the call. */
export interface DisputeFields {
  /** The X-PAYMENT-RECEIPT header the buyer got, if any. */
  receipt?: string;
  /** The 402's extra.signedOffer (FetchPaidResult.signedOffer). */
  offer?: string;
  /** The request's method and its body's hex SHA-256 (FetchPaidResult.method, requestHash). */
  method?: string;
  requestHash?: string;
  claim?: string;
  detail?: string;
  /** The claim, signed by the escrow's payer (callClaimHeader). */
  auth?: string;
  /** The request body, for a bad claim. */
  request?: string;
}

/** The JSON body of a ruling request to a call's arbiter: {"escrowId", ...} with only the fields given. */
export function disputeBody(escrowId: bigint | number, f: DisputeFields = {}): string {
  // Keys in the order Go writes a map (sorted); the id by hand, as a uint64.
  const parts: string[] = [];
  const add = (k: string, v: string | undefined) => {
    if (v) parts.push(`${JSON.stringify(k)}:${JSON.stringify(v)}`);
  };
  add("auth", f.auth);
  add("claim", f.claim);
  add("detail", f.detail);
  parts.push(`"escrowId":${BigInt(escrowId)}`);
  add("method", f.method);
  add("offer", f.offer);
  add("receipt", f.receipt);
  add("request", f.request);
  add("requestHash", f.requestHash);
  return `{${parts.join(",")}}`;
}

export interface DisputeCallOptions extends Omit<DisputeFields, "auth" | "claim"> {
  escrowId: bigint | number;
  /**
   * What went wrong: "nothing" (no response arrived) or "bad" (the response
   * isn't what the service sells). Left out, the arbiter rules only on the
   * record: it refunds a call the seller signed no receipt for, answered
   * with a server error, or can't show the response of.
   */
  claim?: "nothing" | "bad";
  /** Where the escrow's arbiter takes ruling requests; left out for an arbiter this network's operators run. */
  arbiterUrl?: string;
  /** The most to pay the arbiter for the ruling, with its unit ("20 AETH"). Its fee is its own: it can be more than the call cost. Not needed with checkOnly. */
  maxAmount?: string;
  /** Ask the arbiter, free, how it would rule (or why it wouldn't) and pay nothing. */
  checkOnly?: boolean;
  /** A body an earlier try built (DisputeCallResult.body), sent again as it is: a claim's signature is good for five minutes. */
  body?: string;
  /** Milliseconds; for tests. */
  now?: () => number;
  confirmTimeoutMs?: number;
  allowPrivate?: boolean;
  fetch?: typeof fetch;
}

export interface DisputeCallResult {
  escrowId: bigint;
  arbiter: string;
  arbiterUrl: string;
  /** The request body sent. */
  body: string;
  /** checkOnly: the arbiter's free answer. 200 says how it would rule, anything else why it wouldn't. */
  check?: { status: number; body: string };
  /** The paid request: its response is the arbiter's ruling (verdict release or refund, with reasons and the settling transaction), or its refusal. */
  result?: FetchPaidResult;
}

/**
 * Asks the arbiter of an escrowed call for a ruling, as its buyer: POSTs
 * what the buyer kept of the call to the arbiter's URL through fetchPaid
 * (the arbiter charges its own fee), or with checkOnly to <arbiterUrl>/check,
 * free. The escrow must be open, an escrowed call's, and paid by key's
 * account.
 */
export async function disputeCall(client: AetherClient, key: Key, opts: DisputeCallOptions): Promise<DisputeCallResult> {
  const id = BigInt(opts.escrowId);
  if (id <= 0n) throw new PaymentError("INVALID_ARGUMENT", "escrowId is required");
  const claim = opts.claim ?? "";
  const detail = opts.detail ?? "";
  if (claim && !validClaim(claim)) throw new PaymentError("INVALID_ARGUMENT", `claim is "${CLAIM_NOTHING}", "${CLAIM_BAD}" or left out`);
  if (!claim && detail) throw new PaymentError("INVALID_ARGUMENT", "detail goes with a claim");
  if (!opts.checkOnly && !opts.maxAmount) throw new PaymentError("INVALID_ARGUMENT", "maxAmount is required: the most to pay the arbiter for the ruling");
  const e = await getEscrow(client, id);
  if (!e) throw new PaymentError("ESCROW_NOT_FOUND", `escrow ${id} isn't open: it is settled already, so there is nothing left to rule on`);
  if (!isCallTerms(e.terms)) throw new PaymentError("ESCROW_NOT_ALLOWED", `escrow ${id} isn't an escrowed call`);
  if (!e.arbiter) throw new PaymentError("ESCROW_NOT_ALLOWED", `escrow ${id} names no arbiter`);
  // Trailing slashes are cut in a loop: a regular expression for it
  // backtracks on a long run of them.
  let given = (opts.arbiterUrl ?? "").trim();
  while (given.endsWith("/")) given = given.slice(0, -1);
  const arbiterUrl = given || knownArbiterOf(client.chainId, e.arbiter)?.url || "";
  if (!arbiterUrl) {
    throw new PaymentError("INVALID_ARGUMENT", `arbiterUrl is required: escrow ${id}'s arbiter (${e.arbiter}) isn't one this network's operators run, so this client doesn't know where it takes requests`);
  }
  if (e.payer !== key.address) throw new PaymentError("ESCROW_NOT_ALLOWED", `a call is its buyer's to dispute: escrow ${id}'s payer is ${e.payer}, and this key's account is ${key.address}`);
  let body = opts.body ?? "";
  if (!body) {
    let auth: string | undefined;
    if (claim) {
      try {
        auth = callClaimHeader(key, client.chainId, e.arbiter, id, claim, detail, Math.floor((opts.now ?? Date.now)() / 1000));
      } catch (err) {
        throw new PaymentError("INVALID_ARGUMENT", (err as Error).message);
      }
    }
    body = disputeBody(id, { receipt: opts.receipt, offer: opts.offer, method: opts.method, requestHash: opts.requestHash, request: opts.request, claim, detail, auth });
  }
  const out: DisputeCallResult = { escrowId: id, arbiter: e.arbiter, arbiterUrl, body };
  if (opts.checkOnly) {
    const resp = await paidFetch(opts)(arbiterUrl + "/check", { method: "POST", redirect: "manual", headers: { "Content-Type": "application/json" }, body });
    out.check = { status: resp.status, body: await resp.text() };
    return out;
  }
  out.result = await fetchPaid(client, key, arbiterUrl, {
    method: "POST", body, maxAmount: opts.maxAmount!, confirmTimeoutMs: opts.confirmTimeoutMs, allowPrivate: opts.allowPrivate, fetch: opts.fetch,
  });
  return out;
}
