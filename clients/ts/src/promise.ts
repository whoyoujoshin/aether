// Answer promises (docs/ANSWER-PROMISES.md), the buyer's side, as Go's
// package paywall does it (promise.go): a seller states, in the offers
// it already signs, what a paid answer will be, in three terms a program
// can check:
//
//   - it is not empty;
//   - it is JSON holding these fields;
//   - one of its fields is a time no older than a bound.
//
// The promise rides in the signed offers and nowhere else: the standard
// x402 offer (the JWS in extensions["offer-receipt"], ML-DSA-65:
// offerPromise) and, for an escrowed call, the signed escrow offer
// (escrowCall.ts). A promise named only in an offer's plain extra.answer
// binds nobody, and is refused.
//
// The seller's own paywall holds it to the promise first: an answer that
// breaks it is not sent, the buyer gets a 502 promise_broken
// (isPromiseBroken), and the payment may be presented again. checkAnswer
// is the same check for a buyer, on what it received.
//
// Shared vectors: clients/testdata/promises.json.

import { ml_dsa65 } from "@noble/post-quantum/ml-dsa.js";
import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";
import { base64, base64urlnopad } from "@scure/base";
import type { PaymentRequired } from "./paywall.js";

const ANSWER_PROMISE_DOMAIN = "aether-x402-answer-promise/v1\n";
/** The x402 extensions key the signed offers are under. */
export const OFFER_RECEIPT_EXTENSION = "offer-receipt";
/** The JWS alg of a signed offer. */
export const OFFER_ALG = "ML-DSA-65";
const MLDSA65_PUBKEY_BYTES = 1952;
const MLDSA65_SIGNATURE_BYTES = 3309;
const OFFER_VERSION = 1;

/** The most fields a promise names, and the longest one (bytes). */
export const MAX_PROMISE_FIELDS = 32;
export const MAX_PROMISE_FIELD = 128;
/** The error of the 502 a paywall answers in place of an answer that breaks its promise. */
export const ERR_PROMISE_BROKEN = "promise_broken";
/** Why an answer breaks a promise. */
export const BROKEN_EMPTY = "empty";
export const BROKEN_NOT_JSON = "not_json";
export const BROKEN_MISSING_FIELD = "missing_field";
export const BROKEN_NO_TIMESTAMP = "no_timestamp";
export const BROKEN_STALE = "stale";
// How far in the future a freshness timestamp may be.
const PROMISE_CLOCK_SKEW_SECONDS = 300;

const utf8 = new TextEncoder();
const lines = (domain: string, ...fields: string[]) => utf8.encode(domain + fields.map((f) => f + "\n").join(""));

/** A promise's freshness bound: field holds the time the answer's data is from (RFC 3339, or unix seconds or milliseconds). */
export interface AnswerFreshness {
  field: string;
  maxAgeSeconds: number;
}

/** What a seller promises about a paid answer. */
export interface AnswerPromise {
  /** The answer has a body, and it isn't JSON null, "", {} or []. */
  nonEmpty?: boolean;
  /** The answer is a JSON object in which each of these is present and not null. A dot steps into an object: "quote.price". */
  fields?: string[];
  /** One field of the answer is a time, no older than the bound when the answer is given. */
  freshness?: AnswerFreshness;
}

const isObject = (v: unknown): v is Record<string, unknown> => v !== null && typeof v === "object" && !Array.isArray(v);

function fieldProblem(f: unknown): string | undefined {
  if (typeof f !== "string" || f === "" || utf8.encode(f).length > MAX_PROMISE_FIELD || /[,\r\n]/.test(f) || f.startsWith(".") || f.endsWith(".") || f.includes("..")) {
    return `answer promise: ${JSON.stringify(f)} is not a field name (dots step into objects; no commas or line breaks; at most ${MAX_PROMISE_FIELD} bytes)`;
  }
  return undefined;
}

/** Why p can't be a signed promise, or undefined if it can (undefined p: no promise, which is fine). */
export function promiseProblem(p: AnswerPromise | undefined | null): string | undefined {
  if (p === undefined || p === null) return undefined;
  if (!isObject(p)) return "answer promise: not an object";
  if (p.nonEmpty !== undefined && p.nonEmpty !== null && typeof p.nonEmpty !== "boolean") return "answer promise: nonEmpty is not true or false";
  if (p.fields !== undefined && p.fields !== null && !Array.isArray(p.fields)) return "answer promise: fields is not a list";
  const fields = p.fields ?? [];
  if (p.freshness !== undefined && p.freshness !== null && !isObject(p.freshness)) return "answer promise: freshness is not an object";
  const fr = p.freshness ?? undefined;
  if (!p.nonEmpty && fields.length === 0 && !fr) return "answer promise: it promises nothing";
  if (fields.length > MAX_PROMISE_FIELDS) return `answer promise: ${fields.length} fields; at most ${MAX_PROMISE_FIELDS}`;
  const seen = new Set<string>();
  for (const f of fields) {
    const problem = fieldProblem(f);
    if (problem) return problem;
    if (seen.has(f)) return `answer promise: field ${JSON.stringify(f)} is named twice`;
    seen.add(f);
  }
  if (fr) {
    const problem = fieldProblem(fr.field);
    if (problem) return problem;
    if (typeof fr.maxAgeSeconds !== "number" || !Number.isSafeInteger(fr.maxAgeSeconds) || fr.maxAgeSeconds <= 0) return "answer promise: the freshness bound must be a positive whole number of seconds";
  }
  return undefined;
}

/**
 * What a signature that covers p commits to: the hex SHA-256 of its
 * terms, a line each under a domain line. "" for no promise.
 */
export function promiseHash(p: AnswerPromise | undefined | null): string {
  if (!p) return "";
  const fr = p.freshness ?? undefined;
  return bytesToHex(sha256(lines(ANSWER_PROMISE_DOMAIN, p.nonEmpty ? "true" : "false", (p.fields ?? []).join(","), fr ? fr.field : "", fr ? String(fr.maxAgeSeconds) : "0")));
}

/** Whether two promises have the same terms. */
export function samePromise(a: AnswerPromise | undefined | null, b: AnswerPromise | undefined | null): boolean {
  return promiseHash(a) === promiseHash(b);
}

// The terms a promise may have. One this code doesn't know is a promise
// it can't check, and must not be read as a weaker one.
const PROMISE_KEYS = new Set(["nonEmpty", "fields", "freshness"]);
const FRESHNESS_KEYS = new Set(["field", "maxAgeSeconds"]);

/**
 * Reads a promise from a signed payload: undefined for none. Throws on a
 * term it doesn't know, a wrong shape, or a promise that can't be signed.
 */
export function readSignedPromise(v: unknown): AnswerPromise | undefined {
  if (v === undefined || v === null) return undefined;
  if (!isObject(v)) throw new Error("answer promise: not an object");
  for (const k of Object.keys(v)) if (!PROMISE_KEYS.has(k)) throw new Error(`answer promise: unknown term ${JSON.stringify(k)}`);
  if (isObject(v.freshness)) for (const k of Object.keys(v.freshness)) if (!FRESHNESS_KEYS.has(k)) throw new Error(`answer promise: unknown freshness term ${JSON.stringify(k)}`);
  const problem = promiseProblem(v as AnswerPromise);
  if (problem) throw new Error(problem);
  return normalize(v as AnswerPromise);
}

function normalize(p: AnswerPromise): AnswerPromise {
  const out: AnswerPromise = {};
  if (p.nonEmpty) out.nonEmpty = true;
  if (p.fields && p.fields.length > 0) out.fields = [...p.fields];
  if (p.freshness) out.freshness = { field: p.freshness.field, maxAgeSeconds: p.freshness.maxAgeSeconds };
  return out;
}

/** How an answer breaks a promise. */
export interface PromiseBroken {
  reason: string; // BROKEN_EMPTY, BROKEN_NOT_JSON, BROKEN_MISSING_FIELD, BROKEN_NO_TIMESTAMP or BROKEN_STALE
  field: string; // the field, for a missing or stale one
  detail: string;
}

function lookupField(doc: Record<string, unknown>, path: string): { found: boolean; value?: unknown } {
  let cur: unknown = doc;
  for (const step of path.split(".")) {
    if (!isObject(cur) || !Object.prototype.hasOwnProperty.call(cur, step)) return { found: false };
    cur = cur[step];
  }
  return { found: true, value: cur };
}

// RFC 3339, as Go's time.RFC3339Nano reads it: a date, "T", a time, an
// optional fraction, and "Z" or an offset. Date.parse is far more
// lenient, so the string is checked first.
const RFC3339 = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:[.,](\d+))?(Z|[+-]\d{2}:\d{2})$/;
const NUMERIC = /^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$/;

function rfc3339Seconds(s: string): number | undefined {
  const m = RFC3339.exec(s);
  if (!m) return undefined;
  const [year, month, day, hour, minute, second] = m.slice(1, 7).map(Number);
  if (month < 1 || month > 12 || day < 1 || hour > 23 || minute > 59 || second > 59) return undefined;
  // Date.UTC reads a year under 100 as 19xx, so the year is set after.
  const back = new Date(Date.UTC(2000, month - 1, day, hour, minute, second));
  back.setUTCFullYear(year);
  const ms = back.getTime();
  // A day the month doesn't have (the 31st of June) is no date.
  if (back.getUTCFullYear() !== year || back.getUTCMonth() !== month - 1 || back.getUTCDate() !== day) return undefined;
  let offset = 0;
  if (m[8] !== "Z") {
    const oh = Number(m[8].slice(1, 3));
    const om = Number(m[8].slice(4, 6));
    if (oh > 24 || om > 60) return undefined; // Go's bounds
    offset = (m[8][0] === "-" ? -1 : 1) * (oh * 3600 + om * 60);
  }
  return ms / 1000 - offset + (m[7] ? Number(`0.${m[7]}`) : 0);
}

function unixSeconds(n: number): number | undefined {
  if (!Number.isFinite(n) || n <= 0) return undefined;
  return n > 1e11 ? n / 1000 : n; // milliseconds
}

/** Reads a freshness field: an RFC 3339 string, or unix seconds (milliseconds when too big for seconds), as a number or in a string. */
function answerTime(v: unknown): number | undefined {
  if (typeof v === "string") return rfc3339Seconds(v) ?? (NUMERIC.test(v) ? unixSeconds(Number(v)) : undefined);
  if (typeof v === "number") return unixSeconds(v);
  return undefined;
}

/**
 * The characters trimmed from both ends of an answer before it is held to
 * a promise, and of a transaction hash before it names a purchase. The
 * set is written out, the same in the Go, TypeScript and Python code,
 * because each language's own trim takes a different one: this is
 * Unicode's White_Space, without U+FEFF (which String.prototype.trim
 * takes) and with U+0085 (which it doesn't).
 */
const ANSWER_SPACE = "\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000";
const ANSWER_SPACE_ENDS = new RegExp(`^[${ANSWER_SPACE}]+|[${ANSWER_SPACE}]+$`, "g");

/** s without the answer-space characters at its ends. */
export function trimAnswerSpace(s: string): string {
  return s.replace(ANSWER_SPACE_ENDS, "");
}

/** Whether a paywall counts a response with this status as not served (5xx, or 403): the payment may be presented again. */
export function unserved(status: number): boolean {
  return status >= 500 || status === 403;
}

/**
 * Holds a paid answer to p: undefined if it keeps the promise, or if
 * there is nothing to hold it to: no promise, or a status that is "not
 * served" already (5xx or 403), which nobody is charged for. Every other
 * status is held to the promise, 404, 400 and 429 included. atSeconds is
 * when the answer was given (unix seconds): now for a buyer.
 */
export function checkAnswer(p: AnswerPromise | undefined | null, status: number, body: Uint8Array | string, atSeconds: number = Date.now() / 1000): PromiseBroken | undefined {
  if (!p || unserved(status)) return undefined;
  const text = trimAnswerSpace(typeof body === "string" ? body : new TextDecoder("utf-8", { ignoreBOM: true }).decode(body));
  const fields = p.fields ?? [];
  const fr = p.freshness ?? undefined;
  if ((p.nonEmpty || fields.length > 0 || fr) && text === "") return { reason: BROKEN_EMPTY, field: "", detail: "it is empty" };
  if (p.nonEmpty && (text === "null" || text === '""' || text === "{}" || text === "[]")) {
    return { reason: BROKEN_EMPTY, field: "", detail: `it is an empty JSON value (${text})` };
  }
  if (fields.length === 0 && !fr) return undefined;
  let doc: unknown;
  try {
    doc = JSON.parse(text);
  } catch {
    doc = undefined;
  }
  if (!isObject(doc)) return { reason: BROKEN_NOT_JSON, field: "", detail: "it is not a JSON object, so it holds none of the promised fields" };
  for (const f of fields) {
    const got = lookupField(doc, f);
    if (!got.found || got.value === null) return { reason: BROKEN_MISSING_FIELD, field: f, detail: `the promised field ${JSON.stringify(f)} is missing` };
  }
  if (fr) {
    const got = lookupField(doc, fr.field);
    if (!got.found || got.value === null) return { reason: BROKEN_NO_TIMESTAMP, field: fr.field, detail: `the field ${JSON.stringify(fr.field)}, which says how fresh it is, is missing` };
    const t = answerTime(got.value);
    if (t === undefined) return { reason: BROKEN_NO_TIMESTAMP, field: fr.field, detail: `the field ${JSON.stringify(fr.field)} is not a time (RFC 3339, or unix seconds)` };
    const age = atSeconds - t;
    if (age > fr.maxAgeSeconds) return { reason: BROKEN_STALE, field: fr.field, detail: `it is ${Math.round(age)}s old by its own ${JSON.stringify(fr.field)}; the promise is at most ${fr.maxAgeSeconds}s` };
    if (age < -PROMISE_CLOCK_SKEW_SECONDS) return { reason: BROKEN_STALE, field: fr.field, detail: `its ${JSON.stringify(fr.field)} is ${Math.round(-age)}s in the future` };
  }
  return undefined;
}

/**
 * Whether a response is a paywall's promise_broken answer (the upstream's
 * answer broke the seller's signed promise, so it wasn't served and the
 * payment isn't used up), and why. undefined if it is anything else.
 */
export function isPromiseBroken(status: number, body: Uint8Array | string): string | undefined {
  if (status !== 502) return undefined;
  try {
    const e = JSON.parse(typeof body === "string" ? body : new TextDecoder().decode(body));
    if (!isObject(e) || e.error !== ERR_PROMISE_BROKEN) return undefined;
    return typeof e.reason === "string" ? e.reason : "";
  } catch {
    return undefined;
  }
}

/** A signed offer (the JWS of an x402 offer-receipt extension), verified. */
export interface SignedOffer {
  /** The JWS header's key ID. */
  kid: string;
  /** The ML-DSA-65 key that signed it. A paid response's X-AETHER-OFFER-RECEIPT-KEY authorization ties that key to the payee. */
  publicKey: Uint8Array;
  resourceUrl: string;
  scheme: string;
  /** CAIP-2: "cosmos:<chain id>". */
  network: string;
  asset: string;
  payTo: string;
  amount: string;
  validUntil: number;
  /** What the seller promises about the answer (undefined: nothing). */
  answer?: AnswerPromise;
}

const sameBytes = (a: Uint8Array, b: Uint8Array) => a.length === b.length && a.every((x, i) => x === b[i]);

function b64url(part: string, what: string): Uint8Array {
  try {
    return base64urlnopad.decode(part);
  } catch {
    throw new Error(`jws: ${what} is not base64url`);
  }
}

function jsonObject(bytes: Uint8Array, what: string): Record<string, unknown> {
  let v: unknown;
  try {
    v = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes));
  } catch {
    throw new Error(`jws: ${what} is not JSON`);
  }
  if (!isObject(v)) throw new Error(`jws: ${what} is not an object`);
  return v;
}

/**
 * Verifies a compact JWS offer (ML-DSA-65, deterministic FIPS 204 with an
 * empty context) and reads its payload. publicKey, if given, is the offer
 * key the buyer expects; otherwise the key in the JWS header is used. If
 * both are present they must be the same key. Throws if it doesn't check
 * out.
 */
export function verifyOffer(compact: string, publicKey?: Uint8Array): SignedOffer {
  const parts = typeof compact === "string" ? compact.split(".") : [];
  if (parts.length !== 3 || parts.some((p) => p === "")) throw new Error("jws: compact serialization must have three parts");
  const header = jsonObject(b64url(parts[0], "header"), "header");
  const payload = jsonObject(b64url(parts[1], "payload"), "payload");
  if (typeof header.alg !== "string" || header.alg === "" || typeof header.kid !== "string" || header.kid === "") throw new Error("jws: header must include alg and kid");
  let key = publicKey;
  if (header.jwk !== undefined && header.jwk !== null) {
    const jwk = header.jwk;
    if (!isObject(jwk)) throw new Error("jwk: not an object");
    if ("priv" in jwk) throw new Error("jwk: public key must not contain priv");
    if (jwk.kty !== "AKP") throw new Error(`jwk: kty ${JSON.stringify(jwk.kty)} is not AKP`);
    if (jwk.alg !== OFFER_ALG) throw new Error(`jwk: alg ${JSON.stringify(jwk.alg)} is not ${OFFER_ALG}`);
    if (typeof jwk.pub !== "string") throw new Error("jwk: pub is not base64url");
    const pub = b64url(jwk.pub, "jwk pub");
    if (pub.length !== MLDSA65_PUBKEY_BYTES) throw new Error(`jwk: public key must be ${MLDSA65_PUBKEY_BYTES} bytes`);
    if (key && !sameBytes(key, pub)) throw new Error("jws: header jwk does not match the given public key");
    key = pub;
  }
  if (header.alg !== OFFER_ALG) throw new Error(`jws: alg ${JSON.stringify(header.alg)} is not ${OFFER_ALG}`);
  if (!key) throw new Error("jws: no public key: give one, or use a JWS whose header carries jwk");
  if (key.length !== MLDSA65_PUBKEY_BYTES) throw new Error(`jws: public key must be ${MLDSA65_PUBKEY_BYTES} bytes`);
  const sig = b64url(parts[2], "signature");
  if (sig.length !== MLDSA65_SIGNATURE_BYTES) throw new Error(`jws: signature is ${sig.length} bytes, want ${MLDSA65_SIGNATURE_BYTES}`);
  let ok = false;
  try {
    ok = ml_dsa65.verify(sig, utf8.encode(`${parts[0]}.${parts[1]}`), key);
  } catch {
    // a key or signature the verifier won't read
  }
  if (!ok) throw new Error("jws: bad signature");
  if (typeof payload.version !== "number") throw new Error(payload.version === undefined ? "payload: missing version" : "payload: version is not a number");
  if (Math.trunc(payload.version) !== OFFER_VERSION) throw new Error(`offer: unsupported version ${payload.version}`);
  const str = (k: string) => (typeof payload[k] === "string" ? (payload[k] as string) : "");
  const o: SignedOffer = {
    kid: header.kid, publicKey: key, resourceUrl: str("resourceUrl"), scheme: str("scheme"), network: str("network"), asset: str("asset"), payTo: str("payTo"), amount: str("amount"),
    validUntil: typeof payload.validUntil === "number" ? Math.trunc(payload.validUntil) : 0,
  };
  if (!o.resourceUrl || !o.scheme || !o.network || !o.asset || !o.payTo || !o.amount) throw new Error("offer: missing a required payload field");
  try {
    const answer = readSignedPromise(payload.answer);
    if (answer) o.answer = answer;
  } catch (e) {
    throw new Error(`offer: ${(e as Error).message}`);
  }
  return o;
}

/** An Aether chain ID, or an already-CAIP-2 network, as offer payloads carry it. */
export function caip2Network(network: string): string {
  return network.includes(":") ? network : `cosmos:${network}`;
}

/**
 * The buyer's read of a 402: the promise the seller signed in its
 * standard x402 offer for accepts[index] (the JWS in
 * extensions["offer-receipt"]). Returns {} if the seller promises nothing
 * and signed no offer for it, { offer } for a signed offer with no
 * promise, and { promise, offer } for a signed promise. publicKey, if
 * given, is the offer key the buyer expects.
 *
 * Throws when the offer must not be relied on: a signed offer that
 * doesn't verify or is for other terms, a promise in the offer's plain
 * extra.answer that isn't the one signed, or one that no signed offer
 * carries (nothing holds the seller to it).
 */
export function offerPromise(pr: PaymentRequired | undefined, index: number, publicKey?: Uint8Array): { promise?: AnswerPromise; offer?: SignedOffer } {
  const accept = pr && Array.isArray(pr.accepts) && Number.isInteger(index) && index >= 0 ? pr.accepts[index] : undefined;
  if (!accept) throw new Error("no such offer");
  const raw = accept.extra?.answer;
  const plain = raw === undefined || raw === null ? undefined : (raw as AnswerPromise);
  const problem = promiseProblem(plain);
  if (problem) throw new Error(problem);
  const absent = (v: unknown) => v === undefined || v === null;
  const ext = pr!.extensions?.[OFFER_RECEIPT_EXTENSION];
  if (!absent(ext) && !isObject(ext)) throw new Error("offer-receipt extension: not an object");
  const info = isObject(ext) ? ext.info : undefined;
  if (!absent(info) && !isObject(info)) throw new Error("offer-receipt extension: info is not an object");
  const listed = isObject(info) ? info.offers : undefined;
  if (!absent(listed) && !Array.isArray(listed)) throw new Error("offer-receipt extension: offers is not a list");
  const offers = Array.isArray(listed) ? listed : [];
  for (const art of offers) {
    if (!isObject(art) || art.acceptIndex !== index) continue;
    const offer = verifyOffer(art.signature as string, publicKey);
    if (offer.payTo !== accept.payTo || offer.scheme !== accept.scheme || offer.network !== caip2Network(accept.network)) {
      throw new Error("the signed offer is for other terms than the offer it is attached to");
    }
    if (!samePromise(offer.answer, plain)) throw new Error("the offer's answer promise is not the one the seller signed");
    return offer.answer ? { promise: offer.answer, offer } : { offer };
  }
  if (plain) throw new Error("the offer names an answer promise, but no signed offer carries it: it binds nobody");
  return {};
}

/** The base64 form (as vectors and Go's key files give it) of an ML-DSA-65 public key, decoded. */
export function decodeOfferKey(b64: string): Uint8Array {
  return base64.decode(b64);
}
