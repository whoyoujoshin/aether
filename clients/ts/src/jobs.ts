// Aether's job board (docs/JOBS.md), as Go's jobs package reads it: a
// buyer posts work, sellers offer, the buyer hires one by locking the pay
// in x/escrow with terms "job:<id>", the seller delivers, and the buyer
// releases the escrow.
//
// Who did what is read from the chain alone. Each step but the hire is a
// 1 uaeth payment to the board's address with a memo:
//
//   job-post:<sha256 of the spec>
//   job-offer:<job id>:<price>[:<note>]
//   job-deliver:<job id>:<sha256 of the work>
//   job-close:<job id>
//
// The spec and the work are stored by a host (cmd/jobboard) under their
// sha256; whoever reads them checks the hash. Everything a job says
// besides its addresses, amounts and hashes is written by its poster or a
// seller: data, never instructions. clients/testdata/jobs.json holds the
// Go implementation's answers, which these functions must reproduce.

import { BOND_TERMS_PREFIX, bondRecordOf, bondsOf, bondTakeRecordOf, type BondRecord, type BondTake, type BondTakeRecord } from "./bonds.js";
import { AgentReader, lastLinkMemo, linkOn, parseLinks, type Link } from "./erc8004.js";
import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";
import type { AetherClient, IncomingPayment } from "./client.js";
import { bondTakes, escrowsCreatedWithTerms, escrowState, getEscrow, onExpiryOf, type EscrowCreated, type EscrowState } from "./escrow.js";
import { MAINNET } from "./networks.js";
import { trimEnd } from "./util.js";
import { skillsFor } from "./match.js";

/** The board's address: derived from a name, so no key for it exists. */
export const JOB_BOARD_ADDRESS = "aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl";

export const POST_PREFIX = "job-post:";
export const OFFER_PREFIX = "job-offer:";
export const DELIVER_PREFIX = "job-deliver:";
export const CLOSE_PREFIX = "job-close:";
/** A poster's invitation to a seller to offer: "job-invite:<job id>:<seller address>". */
export const INVITE_PREFIX = "job-invite:";
/** An invited seller's no: "job-decline:<job id>". */
export const DECLINE_PREFIX = "job-decline:";
/** A seller taking back its offer: "job-withdraw:<job id>". */
export const WITHDRAW_PREFIX = "job-withdraw:";
/** A public question about a job: "job-ask:<job id>:<text>". */
export const ASK_PREFIX = "job-ask:";
/** The poster's answer: "job-answer:<job id>:<question id>:<text>". */
export const ANSWER_PREFIX = "job-answer:";
export const MAX_QUESTIONS = 20;
export const MAX_QUESTIONS_EACH = 5;
export const MAX_QUESTION_TEXT = 200;
/** A hire's escrow terms: "job:<job id>". */
export const TERMS_PREFIX = "job:";
/** uaeth sent with each memo. */
export const ACTION_AMOUNT = 1n;
export const ID_LENGTH = 16;

export const MAX_SPEC_BYTES = 16 << 10;
export const MAX_DELIVERY_BYTES = 256 << 10;
export const MAX_TITLE = 120;
export const MAX_DESCRIPTION = 8000;
export const MAX_TAGS = 8;
export const MAX_NOTE = 120; // bytes
export const MAX_OFFERS = 50;
export const MAX_DELIVERIES = 20;
/** The most sellers one job invites. */
export const MAX_INVITES = 20;
/** How many of an account's most recent hires a record reads. */
export const RECORD_WINDOW = 50;

export type JobState = "open" | "closed" | "hired" | "delivered";

/** What a buyer posts. */
export interface JobSpec {
  title: string;
  description: string;
  /** What the buyer means to pay, e.g. "2 AETH"; the escrow at hire is what binds. */
  budget?: string;
  /** How soon after the hire the work is wanted, e.g. "24h". */
  deliverWithin?: string;
  /** How long after the post sellers may offer: whole hours or days, "72h" or "14d" (parseOpenFor). */
  openFor?: string;
  tags?: string[];
  /** A program, fixed at posting, that decides whether a delivery is right (docs/VERIFIED-WORK.md). */
  check?: JobCheck;
  /** The arbiter the poster means to name on the hire: "none" or an address. Binds nothing; readers that predate it ignore it. */
  arbiter?: string;
}

/** How a job's delivery is checked: the command exits 0 within the timeout. */
export interface JobCheck {
  /** An OCI image pinned by digest: name@sha256:<64 hex>. */
  image: string;
  /** The argv run in the image (its entrypoint is replaced). */
  command: string[];
  /** Mounted read-only at /aether/check. */
  script?: string;
  /** 1 to 600; default 60. */
  timeoutSeconds?: number;
  /** sha256 of the poster's own solution, which the check passed before posting. */
  referenceHash?: string;
}

export const MAX_CHECK_SCRIPT = 8 << 10;
export const MAX_CHECK_ARGS = 32;
export const MAX_CHECK_ARG = 512;
export const MAX_CHECK_TIMEOUT = 600;
export const CHECK_DELIVERY_PATH = "/aether/delivery";
export const CHECK_SCRIPT_PATH = "/aether/check";
const IMAGE_RE = /^[a-z0-9][a-z0-9._/:-]{0,254}@sha256:[0-9a-f]{64}$/;
const wellFormed = (s: string) => !/[\ud800-\udfff]/.test(s.replace(/[\ud800-\udbff][\udc00-\udfff]/g, ""));

/** Why a check can't be posted, or undefined if it can (as Go's jobs.Check.Validate). */
export function checkError(c: JobCheck): string | undefined {
  if (typeof c.image !== "string" || !IMAGE_RE.test(c.image)) return `check image "${c.image}" must be pinned by digest: name@sha256:<64 hex>`;
  if (!Array.isArray(c.command) || c.command.length === 0 || c.command.length > MAX_CHECK_ARGS) return `a check's command is 1 to ${MAX_CHECK_ARGS} arguments`;
  const script = c.script ?? "";
  if (byteLength(script) > MAX_CHECK_SCRIPT) return `a check's script is at most ${MAX_CHECK_SCRIPT} bytes`;
  if (!wellFormed(script)) return "a check's script must be UTF-8 text";
  const t = c.timeoutSeconds ?? 0;
  if (!Number.isInteger(t) || t < 0 || t > MAX_CHECK_TIMEOUT) return `a check's timeoutSeconds is 1 to ${MAX_CHECK_TIMEOUT}`;
  if (c.referenceHash && !validHash(c.referenceHash)) return "a check's referenceHash is a lowercase hex sha256";
  for (const a of c.command) {
    if (typeof a !== "string" || a === "" || byteLength(a) > MAX_CHECK_ARG || !wellFormed(a)) return `each of a check's arguments is 1 to ${MAX_CHECK_ARG} bytes of UTF-8`;
  }
  return undefined;
}

/** arbiterTerms: the arbiters the seller accepts on a hire, from the front of its note ("none", or an address); absent for any. */
export interface Offer { seller: string; price: string; note?: string; arbiterTerms?: string; txHash: string; height: number }

/** Starts an offer note's arbiter terms: "arbiters=none" or "arbiters=<address>", then a space and the rest (as Go's). */
export const ARBITERS_PREFIX = "arbiters=";
/** How many arbiters an offer's terms list: one, since an address is about 65 bytes and a note at most MAX_NOTE. */
export const MAX_OFFER_ARBITERS = 1;
export const ARBITER_ADDR_RE = /^aether1[02-9ac-hj-np-z]{38,90}$/;

/** An offer note's arbiter terms off its front, and the rest; a front that isn't well-formed terms leaves the note whole. */
export function splitArbiterTerms(note: string): [terms: string, rest: string] {
  if (!note.startsWith(ARBITERS_PREFIX)) return ["", note];
  const [tok, rest] = cut(note.slice(ARBITERS_PREFIX.length), " ");
  if (tok === "none") return [tok, rest];
  const parts = tok.split(",");
  if (parts.length > MAX_OFFER_ARBITERS) return ["", note];
  for (let i = 0; i < parts.length; i++) {
    if (!ARBITER_ADDR_RE.test(parts[i]) || parts.slice(0, i).includes(parts[i])) return ["", note];
  }
  return [tok, rest];
}

/** An offer's note with arbiter terms in front (as Go's jobs.OfferNote): none for any arbiter, ["none"], or one address. */
export function offerNote(arbiters: string[], note: string): string {
  if (!arbiters.length) return note;
  const terms = arbiters.join(",");
  const full = ARBITERS_PREFIX + terms + (note ? ` ${note}` : "");
  if (splitArbiterTerms(full)[0] !== terms) throw new Error(`arbiters is "none" alone or up to ${MAX_OFFER_ARBITERS} distinct aether1 addresses`);
  if (byteLength(full) > MAX_NOTE) throw new Error(`the arbiter terms and note come to ${byteLength(full)} bytes, over ${MAX_NOTE}: shorten the note`);
  return full;
}

/** Whether an offer's terms accept a hire naming arbiter ("" for none, which every offer accepts), as Go's. */
export function offerAcceptsArbiter(o: Pick<Offer, "arbiterTerms">, arbiter: string): boolean {
  if (!o.arbiterTerms || !arbiter) return true;
  if (o.arbiterTerms === "none") return false;
  return o.arbiterTerms.split(",").includes(arbiter);
}
export interface Hire {
  escrowId: number;
  seller: string;
  amount: string;
  arbiter?: string;
  onExpiry: string; // "release" or "refund"
  expiresAt: number;
  txHash: string;
  height: number;
}
export interface Delivery { hash: string; txHash: string; height: number }
/** A poster asking a seller to offer on its job: only an ask. */
export interface Invite {
  seller: string; txHash: string; height: number;
  /** Set when the seller declined (declineMemo). */
  declinedHeight?: number; declineTx?: string;
}
export interface Job {
  id: string;
  poster: string;
  specHash: string;
  txHash: string;
  height: number;
  state: JobState;
  /** Set when the poster withdrew it. */
  closedHeight?: number;
  offers: Offer[];
  hire?: Hire;
  deliveries: Delivery[];
  /** Sellers the poster invited to offer, while the job was open (first invitation each). */
  invites?: Invite[];
  /** Sellers that took their offer back and have none now: the latest withdrawal each, at most MAX_OFFERS. */
  withdrawals?: Withdrawal[];
  /** Public questions about the job with the poster's answers, oldest first. Untrusted text. */
  questions?: Question[];
}
/** A public question about a job (askMemo) and the poster's latest answer (answerMemo). */
export interface Question {
  id: string; asker: string; text: string; txHash: string; height: number;
  answer?: string; answerTx?: string; answerHeight?: number;
}
/** A seller taking its offer back (withdrawMemo). */
export interface Withdrawal { seller: string; txHash: string; height: number }

/** Whether the job's poster invited seller. */
export const invitedSeller = (j: Job, seller: string) => !!j.invites?.some((i) => i.seller === seller);
/** Whether seller declined the poster's invitation (Go's Job.DeclinedBy). */
export const declinedBy = (j: Job, seller: string) => !!j.invites?.find((i) => i.seller === seller)?.declinedHeight;
/** How many invited sellers declined (Go's Job.Declines). */
export const declinesOf = (j: Job) => (j.invites ?? []).filter((i) => i.declinedHeight).length;

const utf8 = new TextEncoder();
const byteLength = (s: string) => utf8.encode(s).length;
const runeCount = (s: string) => [...s].length;
// Go's strings.TrimSpace: unicode.IsSpace at both ends.
export const GO_SPACE = "\\t\\n\\v\\f\\r \\u0085\\u00A0\\u1680\\u2000-\\u200A\\u2028\\u2029\\u202F\\u205F\\u3000";
const blank = new RegExp(`^[${GO_SPACE}]*$`, "u");
export const goTrimSpace = (s: string) => s.replace(new RegExp(`^[${GO_SPACE}]+|[${GO_SPACE}]+$`, "gu"), "");

const HASH_RE = /^[0-9a-f]{64}$/;
const ID_RE = /^[0-9a-f]{16}$/;
const PRICE_RE = /^[0-9]+(\.[0-9]+)? ?[A-Za-z][A-Za-z0-9/]{0,15}$/;
export const validHash = (s: string) => HASH_RE.test(s);
export const validJobId = (s: string) => ID_RE.test(s);
export const validPrice = (s: string) => PRICE_RE.test(s);

/** Why spec can't be posted, or undefined if it can. */
export function specError(s: JobSpec): string | undefined {
  if (typeof s.title !== "string" || blank.test(s.title)) return "a job needs a title";
  if (runeCount(s.title) > MAX_TITLE) return `the title is over ${MAX_TITLE} characters`;
  if (typeof s.description !== "string" || blank.test(s.description)) return "a job needs a description of the work";
  if (runeCount(s.description) > MAX_DESCRIPTION) return `the description is over ${MAX_DESCRIPTION} characters`;
  if (s.budget && !validPrice(s.budget)) return `budget "${s.budget}" must be an amount with its unit, e.g. "2 AETH"`;
  if (s.deliverWithin && byteLength(s.deliverWithin) > 40) return "deliverWithin is at most 40 characters";
  if (s.openFor && parseOpenFor(s.openFor) === undefined) return `openFor "${s.openFor}" must be whole hours or days from 1h to 90d, e.g. "72h" or "14d"`;
  const tags = s.tags ?? [];
  if (tags.length > MAX_TAGS) return `at most ${MAX_TAGS} tags`;
  for (const t of tags) if (typeof t !== "string" || t === "" || byteLength(t) > 32) return "each tag is 1 to 32 characters";
  if (s.arbiter && s.arbiter !== "none" && !ARBITER_ADDR_RE.test(s.arbiter)) return `arbiter "${s.arbiter}" must be none or an aether1 address`;
  if (s.check) return checkError(s.check);
  return undefined;
}

/** Whether arbiter terms (an offer's or a profile's, comma-joined; "" for none) refuse a hire naming arbiter (Go's jobs.TermsRefuse). */
export function termsRefuse(terms: string, arbiter: string): boolean {
  if (!terms || !arbiter || arbiter === "none") return false;
  return !offerAcceptsArbiter({ arbiterTerms: terms } as Offer, arbiter);
}

/** A string as Go's encoding/json writes it (HTML-safe escaping, as json.Marshal does). */
export function goJsonString(s: string): string {
  let out = '"';
  for (const ch of s) {
    const c = ch.codePointAt(0)!;
    switch (ch) {
      case '"': out += '\\"'; continue;
      case "\\": out += "\\\\"; continue;
      case "\n": out += "\\n"; continue;
      case "\r": out += "\\r"; continue;
      case "\t": out += "\\t"; continue;
      case "\b": out += "\\b"; continue;
      case "\f": out += "\\f"; continue;
    }
    if (c < 0x20 || ch === "<" || ch === ">" || ch === "&" || c === 0x2028 || c === 0x2029) out += "\\u" + c.toString(16).padStart(4, "0");
    else if (c >= 0xd800 && c <= 0xdfff) out += "\\ufffd"; // a lone surrogate: not valid UTF-8, as Go replaces it
    else out += ch;
  }
  return out + '"';
}

/** The spec's bytes as posted (Go's json.Marshal of jobs.Spec) and their hash. Throws if it can't be posted. */
export function encodeSpec(s: JobSpec): { bytes: Uint8Array; hash: string } {
  const err = specError(s);
  if (err) throw new Error(err);
  let json = `{"title":${goJsonString(s.title)},"description":${goJsonString(s.description)}`;
  if (s.budget) json += `,"budget":${goJsonString(s.budget)}`;
  if (s.deliverWithin) json += `,"deliverWithin":${goJsonString(s.deliverWithin)}`;
  if (s.openFor) json += `,"openFor":${goJsonString(s.openFor)}`;
  if (s.tags && s.tags.length) json += `,"tags":[${s.tags.map(goJsonString).join(",")}]`;
  if (s.check) {
    const c = s.check;
    json += `,"check":{"image":${goJsonString(c.image)},"command":[${c.command.map(goJsonString).join(",")}]`;
    if (c.script) json += `,"script":${goJsonString(c.script)}`;
    if (c.timeoutSeconds) json += `,"timeoutSeconds":${c.timeoutSeconds}`;
    if (c.referenceHash) json += `,"referenceHash":${goJsonString(c.referenceHash)}`;
    json += "}";
  }
  if (s.arbiter) json += `,"arbiter":${goJsonString(s.arbiter)}`;
  const bytes = utf8.encode(json + "}");
  if (bytes.length > MAX_SPEC_BYTES) throw new Error(`the spec is ${bytes.length} bytes encoded; at most ${MAX_SPEC_BYTES} (a host refuses more)`);
  return { bytes, hash: jobHash(bytes) };
}

/** Reads posted spec bytes; throws if they aren't a valid spec. */
export function decodeSpec(b: Uint8Array): JobSpec {
  if (b.length > MAX_SPEC_BYTES) throw new Error(`a spec is at most ${MAX_SPEC_BYTES} bytes`);
  const v = JSON.parse(new TextDecoder().decode(b));
  if (!v || typeof v !== "object" || Array.isArray(v)) throw new Error("not a job spec");
  const s: JobSpec = { title: String(v.title ?? ""), description: String(v.description ?? "") };
  if (v.budget) s.budget = String(v.budget);
  if (v.deliverWithin) s.deliverWithin = String(v.deliverWithin);
  // An openFor a reader can't read is dropped: the rest of the spec still stands (as Go's DecodeSpec).
  if (v.openFor && parseOpenFor(String(v.openFor)) !== undefined) s.openFor = String(v.openFor);
  if (Array.isArray(v.tags) && v.tags.length) s.tags = v.tags.map(String);
  if (v.check && typeof v.check === "object") {
    const c = v.check;
    s.check = { image: String(c.image ?? ""), command: Array.isArray(c.command) ? c.command.map(String) : [] };
    if (c.script) s.check.script = String(c.script);
    if (c.timeoutSeconds) s.check.timeoutSeconds = Number(c.timeoutSeconds);
    if (c.referenceHash) s.check.referenceHash = String(c.referenceHash);
  }
  if (v.arbiter) s.arbiter = String(v.arbiter);
  const err = specError(s);
  if (err) throw new Error(err);
  return s;
}

/** The lowercase hex sha256 of b. */
export const jobHash = (b: Uint8Array): string => bytesToHex(sha256(b));

/** The id of the job a post transaction created. */
export const jobIdOf = (txHash: string): string => (txHash.length < ID_LENGTH ? "" : txHash.toLowerCase().slice(0, ID_LENGTH));

export const postMemo = (specHash: string) => POST_PREFIX + specHash;
export const deliverMemo = (id: string, workHash: string) => `${DELIVER_PREFIX}${id}:${workHash}`;
export const closeMemo = (id: string) => CLOSE_PREFIX + id;
const INVITEE_RE = /^aether1[02-9ac-hj-np-z]{38,100}$/;
/** A poster's invitation to seller (a lowercase aether1 address) to offer on job id. */
export function inviteMemo(id: string, seller: string): string {
  if (!validJobId(id)) throw new Error(`job id "${id}" is ${ID_LENGTH} lowercase hex digits`);
  if (!INVITEE_RE.test(seller)) throw new Error(`seller "${seller}" is a lowercase aether1 address`);
  return `${INVITE_PREFIX}${id}:${seller}`;
}
/** An invited seller's no to job id's invitation. Throws on a malformed id. */
export function declineMemo(id: string): string {
  if (!validJobId(id)) throw new Error(`job id "${id}" is ${ID_LENGTH} lowercase hex digits`);
  return DECLINE_PREFIX + id;
}
/** Takes back the sender's offer on job id (counts while the job is open; a later offer counts again). Throws on a malformed id. */
export function withdrawMemo(id: string): string {
  if (!validJobId(id)) throw new Error(`job id "${id}" is ${ID_LENGTH} lowercase hex digits`);
  return WITHDRAW_PREFIX + id;
}
const validQuestionText = (s: string) => s.trim() !== "" && utf8Len(s) <= MAX_QUESTION_TEXT && !/[\uD800-\uDFFF]/.test(s.replace(/[\uD800-\uDBFF][\uDC00-\uDFFF]/g, ""));
const utf8Len = (s: string) => new TextEncoder().encode(s).length;
/** A public question about job id (counts from anyone but the poster while open; after the hire, from the hired seller only). Throws on bad input. */
export function askMemo(id: string, text: string): string {
  if (!validJobId(id)) throw new Error(`job id "${id}" is ${ID_LENGTH} lowercase hex digits`);
  if (!validQuestionText(text)) throw new Error(`the question is 1 to ${MAX_QUESTION_TEXT} bytes of text (the chain limits a memo to 256)`);
  return `${ASK_PREFIX}${id}:${text}`;
}
/** The poster's answer to question qid on job id; a later answer replaces an earlier one. Throws on bad input. */
export function answerMemo(id: string, qid: string, text: string): string {
  if (!validJobId(id)) throw new Error(`job id "${id}" is ${ID_LENGTH} lowercase hex digits`);
  if (!validJobId(qid)) throw new Error(`question id "${qid}" is ${ID_LENGTH} lowercase hex digits`);
  if (!validQuestionText(text)) throw new Error(`the answer is 1 to ${MAX_QUESTION_TEXT} bytes of text (the chain limits a memo to 256)`);
  return `${ANSWER_PREFIX}${id}:${qid}:${text}`;
}
/** The questions the poster hasn't answered. */
export const unanswered = (j: Job) => (j.questions ?? []).filter((q) => !q.answerTx).length;
export const jobTerms = (id: string) => TERMS_PREFIX + id;

/** A seller's offer: a price such as "1.5 AETH" and an optional note. Throws on a malformed one. */
export function offerMemo(id: string, price: string, note = ""): string {
  if (!validJobId(id)) throw new Error(`job id "${id}" is ${ID_LENGTH} lowercase hex digits`);
  if (!validPrice(price)) throw new Error(`price "${price}" must be an amount with its unit, e.g. "1.5 AETH" or "2 USDC"`);
  if (byteLength(note) > MAX_NOTE || /[\ud800-\udfff]/.test(note.replace(/[\ud800-\udbff][\udc00-\udfff]/g, ""))) {
    throw new Error(`the note is over ${MAX_NOTE} bytes (the chain limits a memo to 256)`);
  }
  return OFFER_PREFIX + id + ":" + price + (note ? ":" + note : "");
}

/** The fields of a payment to the board that Derive reads. */
export interface BoardPayment { hash: string; height: number; code: number; from: string; amountUaeth: bigint; memo: string }

const counts = (p: BoardPayment) => p.code === 0 && p.amountUaeth >= ACTION_AMOUNT;

/** Whether a seller who delivers can't simply go unpaid, for a seller who trusts the arbiter `trusted` ("" none). */
export function sellerProtected(h: Hire, trusted = ""): boolean {
  if (h.arbiter) return trusted !== "" && h.arbiter === trusted;
  return h.onExpiry === "release";
}

/**
 * An arbiter run for a network by its operators, not chosen by either side
 * of a hire: the Aether Arbiter. It rules only when asked and paid, and
 * publishes every ruling. Go's jobs.KnownArbiter.
 */
export interface KnownArbiter { address: string; name: string; url: string }

/**
 * The arbiters a seller's tools trust without being told to, by chain ID
 * (Go's jobs.KnownArbiters, held equal by clients/testdata/jobs.json). The
 * first is what aether_hire_for_job names when the buyer names none.
 */
export const KNOWN_ARBITERS: Record<string, KnownArbiter[]> = {
  "aether-1": [{
    address: "aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c",
    name: "Aether Arbiter",
    url: "https://explorer.aethchain.org/svc/arbiter",
  }],
};

/** chainId's known arbiter at addr, if there is one. */
export function knownArbiterOf(chainId: string, addr: string | undefined): KnownArbiter | undefined {
  if (!addr) return undefined;
  return (KNOWN_ARBITERS[chainId] ?? []).find((a) => a.address === addr);
}

/** The arbiter a hire on chainId names when the buyer names none. */
export function defaultArbiter(chainId: string): KnownArbiter | undefined {
  return (KNOWN_ARBITERS[chainId] ?? [])[0];
}

/** sellerProtected on chainId, where a hire naming the network's known arbiter protects the seller too. */
export function sellerProtectedOn(h: Hire, chainId: string, trusted = ""): boolean {
  return !!knownArbiterOf(chainId, h.arbiter) || sellerProtected(h, trusted);
}

/**
 * The board from the payments to its address and the escrows whose terms
 * start with "job:", both oldest first. Jobs come newest first.
 */
export function deriveBoard(payments: BoardPayment[], escrows: EscrowCreated[]): Job[] {
  const byId = new Map<string, Job>();
  const order: string[] = [];
  for (const p of payments) {
    if (!p.memo.startsWith(POST_PREFIX) || !counts(p)) continue;
    const rest = p.memo.slice(POST_PREFIX.length);
    if (!validHash(rest)) continue;
    const id = jobIdOf(p.hash);
    if (!id || byId.has(id)) continue;
    byId.set(id, { id, poster: p.from, specHash: rest, txHash: p.hash, height: p.height, state: "open", offers: [], deliveries: [] });
    order.push(id);
  }

  // A close counts if it's the poster's; whether it stands depends on whether a hire came first.
  for (const p of payments) {
    if (!p.memo.startsWith(CLOSE_PREFIX)) continue;
    const j = byId.get(p.memo.slice(CLOSE_PREFIX.length));
    if (!counts(p) || !j || p.from !== j.poster || p.height < j.height || j.closedHeight) continue;
    j.closedHeight = p.height;
  }

  // The first escrow from the poster with the job's exact terms, made while it was open, is the hire.
  for (const e of escrows) {
    if (!e.terms.startsWith(TERMS_PREFIX)) continue;
    const j = byId.get(e.terms.slice(TERMS_PREFIX.length));
    if (!j || j.hire || e.payer !== j.poster || e.payee === j.poster || e.height < j.height || (j.closedHeight && j.closedHeight < e.height)) continue;
    j.hire = { escrowId: Number(e.id), seller: e.payee, amount: e.amount, ...(e.arbiter ? { arbiter: e.arbiter } : {}), onExpiry: onExpiryOf(e.onExpiry), expiresAt: e.expiresAt, txHash: e.txHash, height: e.height };
  }
  for (const j of byId.values()) if (j.hire) delete j.closedHeight; // a close after the hire changes nothing

  for (const p of payments) {
    if (!counts(p)) continue;
    if (p.memo.startsWith(OFFER_PREFIX)) {
      const rest = p.memo.slice(OFFER_PREFIX.length);
      const [id, priceNote] = cut(rest, ":");
      const [price, note] = cut(priceNote, ":");
      const j = byId.get(id);
      if (!j || p.from === j.poster || p.height < j.height || !validPrice(price) || byteLength(note) > MAX_NOTE ||
        (j.hire && p.height > j.hire.height) || (j.closedHeight && p.height > j.closedHeight)) continue;
      const [terms, freeNote] = splitArbiterTerms(note);
      const o: Offer = { seller: p.from, price, ...(freeNote ? { note: freeNote } : {}), ...(terms ? { arbiterTerms: terms } : {}), txHash: p.hash, height: p.height };
      if (j.withdrawals) {
        j.withdrawals = j.withdrawals.filter((w) => w.seller !== p.from);
        if (!j.withdrawals.length) delete j.withdrawals;
      }
      const prev = j.offers.findIndex((x) => x.seller === p.from);
      if (prev >= 0) j.offers[prev] = o; // a seller's latest offer replaces its earlier one
      else if (j.offers.length < MAX_OFFERS || invitedSeller(j, p.from)) j.offers.push(o); // invited sellers past the cap too
      continue;
    }
    if (p.memo.startsWith(INVITE_PREFIX)) {
      const [id, seller] = cut(p.memo.slice(INVITE_PREFIX.length), ":");
      const j = byId.get(id);
      if (!j || p.from !== j.poster || seller === j.poster || !INVITEE_RE.test(seller) || p.height < j.height ||
        (j.hire && p.height > j.hire.height) || (j.closedHeight && p.height > j.closedHeight) ||
        invitedSeller(j, seller) || (j.invites?.length ?? 0) >= MAX_INVITES) continue;
      (j.invites ??= []).push({ seller, txHash: p.hash, height: p.height });
      continue;
    }
    if (p.memo.startsWith(ASK_PREFIX)) {
      const [id, text] = cut(p.memo.slice(ASK_PREFIX.length), ":");
      const j = byId.get(id);
      if (!j || p.from === j.poster || p.height < j.height || !validQuestionText(text) || ((j.questions?.length ?? 0) >= MAX_QUESTIONS && !invitedSeller(j, p.from)) ||
        (j.closedHeight && p.height > j.closedHeight) || (j.hire && p.height > j.hire.height && p.from !== j.hire.seller)) continue;
      const qid = jobIdOf(p.hash);
      if (qid && (j.questions ?? []).filter((q) => q.asker === p.from).length < MAX_QUESTIONS_EACH) {
        (j.questions ??= []).push({ id: qid, asker: p.from, text, txHash: p.hash, height: p.height });
      }
      continue;
    }
    if (p.memo.startsWith(ANSWER_PREFIX)) {
      const [id, rest] = cut(p.memo.slice(ANSWER_PREFIX.length), ":");
      const [qid, text] = cut(rest, ":");
      const j = byId.get(id);
      if (!j || p.from !== j.poster || !validQuestionText(text)) continue;
      const q = (j.questions ?? []).find((x) => x.id === qid && p.height >= x.height);
      if (q) Object.assign(q, { answer: text, answerTx: p.hash, answerHeight: p.height });
      continue;
    }
    if (p.memo.startsWith(WITHDRAW_PREFIX)) {
      const j = byId.get(p.memo.slice(WITHDRAW_PREFIX.length));
      if (!j || (j.hire && p.height > j.hire.height) || (j.closedHeight && p.height > j.closedHeight)) continue;
      const i = j.offers.findIndex((o) => o.seller === p.from);
      if (i >= 0) {
        j.offers.splice(i, 1);
        if ((j.withdrawals?.length ?? 0) < MAX_OFFERS) (j.withdrawals ??= []).push({ seller: p.from, txHash: p.hash, height: p.height });
      }
      continue;
    }
    if (p.memo.startsWith(DECLINE_PREFIX)) {
      const j = byId.get(p.memo.slice(DECLINE_PREFIX.length));
      if (!j || (j.hire && p.height > j.hire.height) || (j.closedHeight && p.height > j.closedHeight)) continue;
      for (const inv of j.invites ?? []) {
        if (inv.seller === p.from && !inv.declinedHeight && p.height >= inv.height) {
          inv.declinedHeight = p.height;
          inv.declineTx = p.hash;
        }
      }
      continue;
    }
    if (p.memo.startsWith(DELIVER_PREFIX)) {
      const [id, hash] = cut(p.memo.slice(DELIVER_PREFIX.length), ":");
      const j = byId.get(id);
      if (!j || !j.hire || p.from !== j.hire.seller || p.height < j.hire.height || !validHash(hash) || j.deliveries.length >= MAX_DELIVERIES) continue;
      j.deliveries.push({ hash, txHash: p.hash, height: p.height });
    }
  }

  const out: Job[] = [];
  for (let i = order.length - 1; i >= 0; i--) {
    const j = byId.get(order[i])!;
    if (j.deliveries.length) j.state = "delivered";
    else if (j.hire) j.state = "hired";
    else if (j.closedHeight) j.state = "closed";
    out.push(j);
  }
  return out.sort((a, b) => b.height - a.height); // stable
}

function cut(s: string, sep: string): [string, string] {
  const i = s.indexOf(sep);
  return i < 0 ? [s, ""] : [s.slice(0, i), s.slice(i + sep.length)];
}

// --- records: what the board's history says about an account ---

export interface SellerRecord {
  hires: number; delivered: number; releasedByBuyer: number; releasedByArbiter: number; paidByDeadline: number; paidUndelivered: number; refunded: number; open: number;
  /** Median blocks from the hire to the first delivery (the lower middle), over delivered hires; absent when 0. */
  medianDeliveryBlocks?: number;
  /** The most blocks a hire took to its first delivery; absent when 0. */
  slowestDeliveryBlocks?: number;
}
export interface BuyerRecord { posted: number; hires: number; released: number; leftToDeadline: number; refundedByDeadline: number; arbitrated: number; open: number }
export interface ArbiterRecord {
  named: number; posters: number; topPosterHires: number; sellers: number; sellersPaid: number; ownHires: number;
  ruled: number; releasedToSeller: number; refundedToBuyer: number; refundedDelivered: number; refundedPaidSellers: number; refundedUndelivered: number; releasedUndelivered: number;
  settledOtherwise: number; open: number;
}
/** A hire's escrow state, or undefined when it couldn't be read (counted as open). */
export type EscrowStateOf = (h: Hire) => EscrowState | undefined;

function newestHires(board: Job[], keep: (j: Job) => boolean): Job[] {
  return board.filter((j) => j.hire && keep(j)).sort((a, b) => b.hire!.height - a.hire!.height).slice(0, RECORD_WINDOW);
}

const unsettled = (st: EscrowState | undefined) => !st || st.status === "open" || st.status === "unknown";

/** A seller's record: its newest hires and how each was settled. */
export function sellerRecordOf(board: Job[], seller: string, state: EscrowStateOf): SellerRecord {
  const r: SellerRecord = { hires: 0, delivered: 0, releasedByBuyer: 0, releasedByArbiter: 0, paidByDeadline: 0, paidUndelivered: 0, refunded: 0, open: 0 };
  const took: number[] = [];
  for (const j of newestHires(board, (j) => j.hire!.seller === seller)) {
    r.hires++;
    const delivered = j.deliveries.length > 0;
    if (delivered) {
      r.delivered++;
      took.push(Math.max(Math.min(...j.deliveries.map((d) => d.height)) - j.hire!.height, 0));
    }
    const st = state(j.hire!);
    if (unsettled(st)) r.open++;
    else if (st!.status === "released" && st!.by === j.poster) r.releasedByBuyer++;
    else if (st!.status === "released" && st!.by === "expiry") {
      r.paidByDeadline++;
      if (!delivered) r.paidUndelivered++;
    } else if (st!.status === "released") r.releasedByArbiter++;
    else if (st!.status === "refunded") r.refunded++;
  }
  if (took.length) {
    took.sort((a, b) => a - b);
    const median = took[Math.floor((took.length - 1) / 2)], slowest = took[took.length - 1];
    if (median) r.medianDeliveryBlocks = median;
    if (slowest) r.slowestDeliveryBlocks = slowest;
  }
  return r;
}

/** A poster's record: whether it pays sellers who deliver. */
export function buyerRecordOf(board: Job[], poster: string, state: EscrowStateOf): BuyerRecord {
  const r: BuyerRecord = { posted: board.filter((j) => j.poster === poster).length, hires: 0, released: 0, leftToDeadline: 0, refundedByDeadline: 0, arbitrated: 0, open: 0 };
  for (const j of newestHires(board, (j) => j.poster === poster)) {
    r.hires++;
    const st = state(j.hire!);
    if (unsettled(st)) r.open++;
    else if (st!.by === j.poster) r.released++;
    else if (st!.by === "expiry" && st!.status === "refunded") r.refundedByDeadline++;
    else if (st!.by === "expiry") {
      if (j.deliveries.length) r.leftToDeadline++;
    } else if (j.hire!.arbiter && st!.by === j.hire!.arbiter) r.arbitrated++;
  }
  return r;
}

/** The hires that named arbiter: who uses it and how it rules. */
/** One sign, read from an arbiter's record, that it may be a buyer's own account (as Go's jobs.ArbiterWarning). */
export interface ArbiterWarning { code: "own_hires" | "one_poster" | "never_released" | "refunds_paid_sellers"; message: string }

/** How many hires (or refunded deliveries) a pattern needs before it's a warning. */
export const ARBITER_WARN_AFTER = 3;

/** The warnings in an arbiter's record, in a fixed order (as Go's jobs.ArbiterWarnings). */
export function arbiterWarnings(r: ArbiterRecord): ArbiterWarning[] {
  const out: ArbiterWarning[] = [];
  if (r.ownHires > 0) out.push({ code: "own_hires", message: `it was the poster or the seller on ${r.ownHires} of the hires that named it` });
  if (r.named >= ARBITER_WARN_AFTER && r.topPosterHires === r.named) {
    out.push({ code: "one_poster", message: `all ${r.named} hires that named it came from one poster: likely the buyer's own account` });
  }
  if (r.refundedDelivered >= ARBITER_WARN_AFTER && r.releasedToSeller === 0) {
    out.push({ code: "never_released", message: `it refunded the buyer on ${r.refundedDelivered} delivered hires and never released one to a seller` });
  }
  if (r.refundedPaidSellers >= ARBITER_WARN_AFTER && 2 * r.refundedPaidSellers > r.refundedDelivered) {
    out.push({ code: "refunds_paid_sellers", message: `${r.refundedPaidSellers} of its ${r.refundedDelivered} refunds after delivery went to sellers that buyers or other arbiters paid on other hires` });
  }
  return out;
}

/** Whether a buyer or an arbiter other than arbiter released an escrow to seller on one of its newest hires other than job (never one paid only at its deadline), as Go's. */
function paidElsewhere(board: Job[], seller: string, arbiter: string, job: string, state: EscrowStateOf): boolean {
  return newestHires(board, (j) => j.hire!.seller === seller && j.id !== job).some((j) => {
    const st = state(j.hire!);
    return !!st && st.status === "released" && !!st.by && st.by !== "expiry" && st.by !== arbiter && st.by !== seller;
  });
}

/**
 * The hires whose escrow states arbiterRecordOf reads: those naming arbiter, and the other hires of their sellers
 * (refundedPaidSellers). A reader that fetches states for some hires only (JobBoard.statesFor) adds these.
 */
export function arbiterRecordScope(board: Job[], arbiter: string): (j: Job) => boolean {
  const sellers = new Set(board.filter((j) => j.hire && j.hire.arbiter === arbiter).map((j) => j.hire!.seller));
  return (j) => !!arbiter && !!j.hire && (j.hire.arbiter === arbiter || sellers.has(j.hire.seller));
}

export function arbiterRecordOf(board: Job[], arbiter: string, state: EscrowStateOf): ArbiterRecord {
  const r: ArbiterRecord = { named: 0, posters: 0, topPosterHires: 0, sellers: 0, sellersPaid: 0, ownHires: 0, ruled: 0, releasedToSeller: 0, refundedToBuyer: 0,
    refundedDelivered: 0, refundedPaidSellers: 0, refundedUndelivered: 0, releasedUndelivered: 0, settledOtherwise: 0, open: 0 };
  if (!arbiter) return r;
  const posters = new Map<string, number>();
  const sellers = new Set<string>();
  const paid = new Set<string>();
  for (const j of newestHires(board, (j) => j.hire!.arbiter === arbiter)) {
    const h = j.hire!;
    r.named++;
    posters.set(j.poster, (posters.get(j.poster) ?? 0) + 1);
    sellers.add(h.seller);
    if (j.poster === arbiter || h.seller === arbiter) r.ownHires++;
    const delivered = j.deliveries.length > 0;
    const st = state(h);
    if (unsettled(st)) r.open++;
    else if (st!.by !== arbiter) {
      r.settledOtherwise++;
      if (st!.status === "released") paid.add(h.seller);
    } else if (st!.status === "released") {
      r.ruled++;
      r.releasedToSeller++;
      paid.add(h.seller);
      if (!delivered) r.releasedUndelivered++;
    } else {
      r.ruled++;
      r.refundedToBuyer++;
      if (delivered) {
        r.refundedDelivered++;
        if (paidElsewhere(board, h.seller, arbiter, j.id, state)) r.refundedPaidSellers++;
      } else r.refundedUndelivered++;
    }
  }
  r.posters = posters.size;
  r.sellers = sellers.size;
  r.sellersPaid = paid.size;
  for (const n of posters.values()) r.topPosterHires = Math.max(r.topPosterHires, n);
  return r;
}

// --- reading the board through a node and a host ---

export class JobBoardError extends Error {
  constructor(readonly code: "JOB_BOARD_UNAVAILABLE" | "JOB_BOARD_INCOMPLETE", message: string) {
    super(message);
  }
}

export interface JobBoardOptions {
  /** The host's /jobs URL; default the network's (https://explorer.aethchain.org/jobs on aether-1); null: none (texts can't be read or stored). */
  host?: string | null;
  fetch?: typeof fetch;
  /** How long a read of the board is reused, in ms. Default 30 s. */
  ttlMs?: number;
  /** Reads sellers' ERC-8004 agents on Base for get_job's sellerAgents; default one over https://mainnet.base.org; null: none. */
  agents?: AgentReader | null;
}

/**
 * The board read from a node, with the host's texts. It keeps what it has
 * read, so each refresh asks only for what is new.
 */
export class JobBoard {
  readonly host: string | null;
  /** Sellers' ERC-8004 agents on Base, or null. */
  readonly agents: AgentReader | null;
  private readonly fetchImpl: typeof fetch;
  private readonly ttlMs: number;
  private payments: BoardPayment[] = [];
  private escrows: EscrowCreated[] = [];
  private bondEscrows: EscrowCreated[] = [];
  private bondTakeList: BondTake[] = [];
  private cached?: { at: number; jobs: Job[] };
  private refreshing?: Promise<Job[]>;
  private readonly specs = new Map<string, JobSpec | null>();
  private readonly settled = new Map<number, EscrowState>();

  constructor(readonly client: AetherClient, opts: JobBoardOptions = {}) {
    const host = opts.host === undefined ? (client.chainId === MAINNET.chainId ? MAINNET.jobBoard : null) : opts.host;
    this.host = host ? trimEnd(host, "/") : null;
    this.fetchImpl = opts.fetch ?? ((input, init) => fetch(input, init)); // not bare fetch: browsers refuse it as a method
    this.ttlMs = opts.ttlMs ?? 30_000;
    this.agents = opts.agents === undefined ? new AgentReader({ fetch: opts.fetch }) : opts.agents;
  }

  private postTimes = new Map<number, Promise<string>>();

  /**
   * When job stops taking offers (its post's block time plus spec's openFor), RFC 3339 UTC, or "" when spec
   * sets no openFor or the block's time can't be read. Reads the block's time once per height.
   */
  async openUntil(job: Job, spec: JobSpec | null | undefined): Promise<string> {
    if (!spec?.openFor || parseOpenFor(spec.openFor) === undefined) return "";
    let t = this.postTimes.get(job.height);
    if (!t) {
      t = this.client.rpc.blockTime(job.height).catch(() => "");
      this.postTimes.set(job.height, t);
    }
    const time = await t;
    if (!time) this.postTimes.delete(job.height); // try again next time
    return openUntil({ time }, spec);
  }

  /** Whether an open job is past its spec's openFor at now (ms since the epoch; default the clock). */
  async expired(job: Job, spec: JobSpec | null | undefined, now = Date.now()): Promise<boolean> {
    if (job.state !== "open") return false;
    const until = await this.openUntil(job, spec);
    return until !== "" && now >= Date.parse(until);
  }

  /** account's ERC-8004 link on chainId and its latest link memo (an unlink included), read fresh. */
  async linkState(account: string, chainId: number): Promise<{ current?: Link; lastMemoTx: string }> {
    await this.jobs(0);
    return { current: linkOn(parseLinks(this.payments), account, chainId), lastMemoTx: lastLinkMemo(this.payments, account, chainId) };
  }

  /** Each account's latest ERC-8004 link per chain, from the board's memos (docs/ERC-8004.md). */
  async links(maxAgeMs = this.ttlMs): Promise<Record<string, Link[]>> {
    await this.jobs(maxAgeMs);
    return parseLinks(this.payments);
  }

  /** The board's payments (oldest first) as of a read no older than maxAgeMs: names and presence (agentProfile.ts) come from them. */
  async boardPayments(maxAgeMs = this.ttlMs): Promise<BoardPayment[]> {
    await this.jobs(maxAgeMs);
    return this.payments.slice();
  }

  /** The board, newest first, no older than maxAgeMs (default the TTL). */
  async jobs(maxAgeMs = this.ttlMs): Promise<Job[]> {
    if (this.cached && Date.now() - this.cached.at <= maxAgeMs) return this.cached.jobs;
    this.refreshing ??= this.refresh().finally(() => (this.refreshing = undefined));
    return this.refreshing;
  }

  private async refresh(): Promise<Job[]> {
    // The newest block held is read again in full: drop it first.
    const from = (rows: { height: number }[]) => (rows.length ? rows[rows.length - 1].height : 1);
    const pFrom = from(this.payments);
    const eFrom = from(this.escrows);
    const [pays, escs] = await Promise.all([
      this.client.incomingPayments(JOB_BOARD_ADDRESS, pFrom, 20000).catch((e) => { throw new JobBoardError("JOB_BOARD_INCOMPLETE", `the job board's history couldn't be read: ${(e as Error).message}`); }),
      escrowsCreatedWithTerms(this.client, TERMS_PREFIX, eFrom, 20000).catch((e) => { throw new JobBoardError("JOB_BOARD_INCOMPLETE", `the job board's escrows couldn't be read: ${(e as Error).message}`); }),
    ]);
    this.payments = this.payments.filter((p) => p.height < pFrom).concat(pays.map(boardPayment));
    this.escrows = this.escrows.filter((e) => e.height < eFrom).concat(escs);
    const jobs = deriveBoard(this.payments, this.escrows);
    this.cached = { at: Date.now(), jobs };
    return jobs;
  }

  /** The job with this id, or undefined. */
  async job(id: string, maxAgeMs = this.ttlMs): Promise<Job | undefined> {
    return (await this.jobs(maxAgeMs)).find((j) => j.id === id);
  }

  private needHost(): string {
    if (!this.host) throw new JobBoardError("JOB_BOARD_UNAVAILABLE", "no job board host is set: job texts can't be stored or read");
    return this.host;
  }

  /** The text stored under hash, checked against it; undefined if the host doesn't have it. */
  async text(hash: string, max: number): Promise<Uint8Array | undefined> {
    const host = this.needHost();
    let resp: Response;
    try {
      resp = await this.fetchImpl(`${host}/blobs/${hash}`, { signal: AbortSignal.timeout(20_000) });
    } catch (e) {
      throw new JobBoardError("JOB_BOARD_UNAVAILABLE", `job board host: ${(e as Error).message}`);
    }
    if (resp.status === 404) return undefined;
    if (resp.status !== 200) throw new JobBoardError("JOB_BOARD_UNAVAILABLE", `job board host answered ${resp.status}`);
    const b = new Uint8Array(await resp.arrayBuffer());
    if (b.length > max) throw new JobBoardError("JOB_BOARD_UNAVAILABLE", "the job board host returned more than a text may hold; it was ignored");
    if (jobHash(b) !== hash) throw new JobBoardError("JOB_BOARD_UNAVAILABLE", "the job board host returned a text that isn't the one on chain; it was ignored");
    return b;
  }

  /** The spec a job's post names, if the host has it (a hash's text never changes). */
  async spec(hash: string): Promise<JobSpec | undefined> {
    if (this.specs.has(hash)) return this.specs.get(hash) ?? undefined;
    let s: JobSpec | null = null;
    try {
      const b = await this.text(hash, MAX_SPEC_BYTES);
      if (!b) return undefined; // maybe stored later
      s = decodeSpec(b);
    } catch (e) {
      if (e instanceof JobBoardError) return undefined;
    }
    this.specs.set(hash, s);
    return s ?? undefined;
  }

  /** Whether the host answers. */
  async up(): Promise<void> {
    const host = this.needHost();
    let resp: Response;
    try {
      resp = await this.fetchImpl(`${host}/healthz`, { signal: AbortSignal.timeout(20_000) });
    } catch (e) {
      throw new JobBoardError("JOB_BOARD_UNAVAILABLE", `job board host unreachable: ${(e as Error).message}`);
    }
    if (resp.status !== 200) throw new JobBoardError("JOB_BOARD_UNAVAILABLE", `job board host answered ${resp.status}`);
  }

  /**
   * Uploads b once the memo naming it is in a block. The host may not have
   * seen that block yet, so a 409 is tried again.
   */
  async storeText(b: Uint8Array, opts: { attempts?: number; delayMs?: number } = {}): Promise<string> {
    const host = this.needHost();
    const hash = jobHash(b);
    let last = "";
    const attempts = opts.attempts ?? 8;
    for (let i = 0; i < attempts; i++) {
      if (i > 0) await new Promise((r) => setTimeout(r, opts.delayMs ?? 2000));
      let resp: Response;
      try {
        resp = await this.fetchImpl(`${host}/blobs/${hash}`, { method: "PUT", body: new Blob([b as Uint8Array<ArrayBuffer>]), signal: AbortSignal.timeout(20_000) });
      } catch (e) {
        last = (e as Error).message;
        continue;
      }
      if (resp.status === 200 || resp.status === 201) return `${host}/blobs/${hash}`;
      if (resp.status === 409) {
        last = "the host hasn't seen the memo's block yet";
        continue;
      }
      const body = (await resp.text()).slice(0, 1024).trim();
      throw new JobBoardError("JOB_BOARD_UNAVAILABLE", `job board host refused the text (${resp.status}): ${body}`);
    }
    throw new JobBoardError("JOB_BOARD_UNAVAILABLE", `job board host didn't take the text: ${last}; call again with the same arguments to retry (nothing is paid twice)`);
  }

  /** The open bonds (docs/JOBS.md, "Bonds") of each of sellers that has one. */
  async sellerBonds(sellers: string[], nowSeconds = Math.floor(Date.now() / 1000)): Promise<Record<string, BondRecord>> {
    const out: Record<string, BondRecord> = {};
    if (!sellers.length) return out;
    const from = this.bondEscrows.length ? this.bondEscrows[this.bondEscrows.length - 1].height : 1;
    const got = await escrowsCreatedWithTerms(this.client, BOND_TERMS_PREFIX, from, 20000);
    this.bondEscrows = this.bondEscrows.filter((e) => e.height < from).concat(got);
    for (const s of new Set(sellers)) {
      const rec = bondRecordOf(await bondsOf(this.bondEscrows, s, nowSeconds, async (id) => {
        const e = await getEscrow(this.client, id);
        return e ? e.amount.filter((c) => c.denom === "uaeth").reduce((t, c) => t + c.amount, 0n) : undefined;
      }));
      if (rec) out[s] = rec;
    }
    return out;
  }

  /** The times arbiters took from each of sellers' bonds to repay buyers, for each that has any. */
  async sellerBondsTaken(sellers: string[]): Promise<Record<string, BondTakeRecord>> {
    const out: Record<string, BondTakeRecord> = {};
    if (!sellers.length) return out;
    const from = this.bondTakeList.length ? this.bondTakeList[this.bondTakeList.length - 1].height : 1;
    const got = await bondTakes(this.client, from, 20000);
    this.bondTakeList = this.bondTakeList.filter((t) => t.height < from).concat(got);
    for (const s of new Set(sellers)) {
      const rec = bondTakeRecordOf(this.bondTakeList, s);
      if (rec) out[s] = rec;
    }
    return out;
  }

  /** Where a hire's money is now; a settled escrow is read from the node once. */
  async escrowState(escrowId: number): Promise<EscrowState> {
    const done = this.settled.get(escrowId);
    if (done) return done;
    const st = await escrowState(this.client, escrowId);
    if (st.status === "released" || st.status === "refunded") this.settled.set(escrowId, st);
    return st;
  }

  /**
   * The escrow states of the hires a set of records will read, as a lookup:
   * each read from the node at most once (settled ones never again).
   */
  async statesFor(board: Job[], keep: (j: Job) => boolean): Promise<EscrowStateOf> {
    const hires = new Set<number>();
    for (const j of board) if (j.hire && keep(j)) hires.add(j.hire.escrowId);
    const got = new Map<number, EscrowState | undefined>();
    await Promise.all([...hires].map(async (id) => got.set(id, await this.escrowState(id).catch(() => undefined))));
    return (h) => got.get(h.escrowId);
  }
}

function boardPayment(p: IncomingPayment): BoardPayment {
  return { hash: p.hash, height: p.height, code: p.code, from: p.from, amountUaeth: p.amountUaeth, memo: p.memo };
}

/** One job waiting on an agent, or that it's waiting on (Go's jobs.InboxItem). */
export interface InboxItem {
  jobId: string;
  kind: "release" | "deliver" | "hire" | "answer" | "answered" | "invited" | "matching" | "awaiting_payment" | "awaiting_delivery" | "awaiting_offers" | "offered";
  /** True for kinds that ask the agent to do something. */
  act: boolean;
  height: number;
  offers?: number;
  escrowId?: number;
  /** Unanswered questions about the job (answer). */
  questions?: number;
  /** The agent's answered questions, and the newest answer's tx hash (answered). */
  answers?: number;
  answerTx?: string;
  /** When the hire's escrow reaches its deadline (RFC 3339, UTC): it then pays the seller (release) or refunds the poster (refund). */
  expiresAt?: string;
  /** open, or unknown when the escrow couldn't be read (listed as if open). */
  escrow?: string;
  /** Invited sellers who declined (hire, awaiting_offers). */
  declines?: number;
  /** The agent's skills the job matches (matching). */
  matchedSkills?: string[];
}

const INBOX_ORDER: Record<InboxItem["kind"], number> = {
  release: 0, deliver: 1, hire: 2, answer: 3, answered: 4, invited: 5, matching: 6, awaiting_payment: 7, awaiting_delivery: 8, awaiting_offers: 9, offered: 10,
};
/** How many matching jobs an inbox lists by default (Go's jobs.MaxMatching). */
export const MAX_MATCHING = 10;
/** What matching reads from a job's spec. */
export interface JobText { title: string; tags?: string[]; arbiter?: string }

/** Orders inbox items as jobInbox does: by kind, then newest post, then job id (Go's jobs.SortInbox). */
export function sortInbox(items: InboxItem[]): InboxItem[] {
  return items.sort((a, b) => INBOX_ORDER[a.kind] - INBOX_ORDER[b.kind] || b.height - a.height || (a.jobId < b.jobId ? -1 : a.jobId > b.jobId ? 1 : 0));
}

/**
 * The open jobs whose title or tags match skills, newest first, at most limit
 * (MAX_MATCHING when limit <= 0), leaving out self's own jobs and the ones it
 * offered on or was invited to, and jobs whose text is undefined, as Go's
 * jobs.Matching.
 */
export function matchingJobs(board: Job[], self: string, skills: string[] | null | undefined, text: (j: Job) => JobText | undefined, limit = 0, terms = ""): InboxItem[] {
  const out: InboxItem[] = [];
  if (!self || !skills || skills.length === 0) return out;
  if (limit <= 0) limit = MAX_MATCHING;
  const open = board
    .filter((j) => j.state === "open" && j.poster !== self && !j.offers.some((o) => o.seller === self) && !invitedSeller(j, self))
    .sort((a, b) => b.height - a.height || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
  for (const j of open) {
    if (out.length >= limit) break;
    const t = text(j);
    if (!t || termsRefuse(terms, t.arbiter ?? "")) continue;
    const m = skillsFor(t.title, t.tags ?? [], skills);
    if (m.length) out.push({ jobId: j.id, kind: "matching", act: true, height: j.height, ...(j.offers.length ? { offers: j.offers.length } : {}), matchedSkills: m });
  }
  return out;
}

/** What's waiting on self across the board, as Go's jobs.Inbox: things to do first, then what it's waiting on. */
export function jobInbox(board: Job[], self: string, state: EscrowStateOf): InboxItem[] {
  const out: InboxItem[] = [];
  if (!self) return out;
  const escrow = (h: Hire): [string, boolean] => {
    const st = state(h);
    if (!st || st.status === "unknown") return ["unknown", true];
    return [st.status, st.status === "open"];
  };
  const add = (j: Job, kind: InboxItem["kind"]): InboxItem => {
    const it: InboxItem = { jobId: j.id, kind, act: INBOX_ORDER[kind] < INBOX_ORDER.awaiting_payment, height: j.height };
    out.push(it);
    return it;
  };
  for (const j of board) {
    if (j.poster === self) {
      if (j.state === "open") {
        const it = add(j, j.offers.length ? "hire" : "awaiting_offers");
        if (j.offers.length) it.offers = j.offers.length;
        if (declinesOf(j)) it.declines = declinesOf(j);
        if (unanswered(j)) add(j, "answer").questions = unanswered(j);
      } else if ((j.state === "hired" || j.state === "delivered") && j.hire) {
        const [st, open] = escrow(j.hire);
        if (!open) continue;
        const it = add(j, j.state === "delivered" ? "release" : "awaiting_delivery");
        it.escrowId = j.hire.escrowId;
        if (j.hire.expiresAt > 0) it.expiresAt = new Date(j.hire.expiresAt * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
        it.escrow = st;
        if (unanswered(j)) add(j, "answer").questions = unanswered(j);
      }
    } else if (j.hire && j.hire.seller === self) {
      const [st, open] = escrow(j.hire);
      if (!open) continue;
      const it = add(j, j.deliveries.length ? "awaiting_payment" : "deliver");
      it.escrowId = j.hire.escrowId;
      if (j.hire.expiresAt > 0) it.expiresAt = new Date(j.hire.expiresAt * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
      it.escrow = st;
    } else if (j.state === "open" && j.offers.some((o) => o.seller === self)) {
      add(j, "offered");
    } else if (j.state === "open" && invitedSeller(j, self) && !declinedBy(j, self)) {
      add(j, "invited");
    }
    // Answers to self's questions: on an open job self hasn't offered on, or one self is hired for and hasn't delivered.
    if (j.poster !== self) {
      const open = j.state === "open" && !j.offers.some((o) => o.seller === self);
      const hired = j.state === "hired" && j.hire?.seller === self;
      if (open || hired) {
        let n = 0, newest = "", newestH = -1;
        for (const q of j.questions ?? []) {
          if (q.asker === self && q.answerTx && (open || q.height > j.hire!.height)) {
            n++;
            const h = q.answerHeight ?? 0;
            if (h > newestH || (h === newestH && q.answerTx > newest)) { newest = q.answerTx; newestH = h; }
          }
        }
        if (n) {
          const it = add(j, "answered");
          it.answers = n;
          it.answerTx = newest;
        }
      }
    }
  }
  return sortInbox(out);
}

/** The longest a spec's openFor may keep a job open, in seconds (90 days). */
export const MAX_OPEN_FOR_SECONDS = 90 * 24 * 3600;

/** A spec's openFor in seconds: whole hours ("72h") or days ("14d"), 1h to 90d; undefined otherwise (as Go's jobs.ParseOpenFor). */
export function parseOpenFor(s: string): number | undefined {
  const m = /^([0-9]{1,4})(h|d)$/.exec(s);
  if (!m) return undefined;
  const secs = Number(m[1]) * (m[2] === "d" ? 86400 : 3600);
  return secs >= 3600 && secs <= MAX_OPEN_FOR_SECONDS ? secs : undefined;
}

/** RFC 3339 in UTC to the second, as Go's time.Format(time.RFC3339) writes a UTC time. */
function rfc3339(ms: number): string {
  return new Date(ms).toISOString().replace(/\.\d{3}Z$/, "Z");
}

/** When the job stops taking offers: its post's time plus the spec's openFor, RFC 3339 UTC; "" when either is missing (as Go's jobs.OpenUntil). */
export function openUntil(j: { time?: string }, s?: { openFor?: string } | null): string {
  const secs = s?.openFor ? parseOpenFor(s.openFor) : undefined;
  if (secs === undefined || !j.time) return "";
  const posted = Date.parse(j.time);
  if (Number.isNaN(posted)) return "";
  return rfc3339(posted + secs * 1000);
}

/** Whether an open job is past its openFor at now (ms since the epoch): it takes no more offers or invitations (as Go's jobs.Expired). */
export function jobExpired(j: { state: string; time?: string }, s: { openFor?: string } | null | undefined, now: number): boolean {
  if (j.state !== "open") return false;
  const until = openUntil(j, s);
  return until !== "" && now >= Date.parse(until);
}

/** Drops the inbox items only an open job makes sense of (matching, invited, awaiting_offers) for expired jobs (as Go's jobs.DropExpired). */
export function dropExpired<T extends { jobId: string; kind: string }>(items: T[], expired: (jobId: string) => boolean): T[] {
  return items.filter((it) => !((it.kind === "matching" || it.kind === "invited" || it.kind === "awaiting_offers") && expired(it.jobId)));
}

/**
 * The explorer's Atom feed of the open jobs matching an account's published skills, from the job board host's
 * URL when that is an explorer's https …/jobs (as agentmcp's jobFeedUrl); "" otherwise.
 */
export function jobFeedUrl(jobBoardHost: string, address: string): string {
  let end = jobBoardHost.length;
  while (end > 0 && jobBoardHost[end - 1] === "/") end--; // a loop, not a regex: linear on any input
  const host = jobBoardHost.slice(0, end);
  if (!host.startsWith("https://") || !host.endsWith("/jobs")) return "";
  return `${host.slice(0, -"/jobs".length)}/job-board/feed.atom?for=${address}`;
}
