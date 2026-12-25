// About texts (docs/AGENT-PROFILE.md, "Saying what you do"): what an
// account says it does, as a summary and skills. One memo from the
// account to the job board names the text's sha256, about:v1:<hash>, and
// the job board's host stores the text. The same rules as Go's
// jobs/about.go, held to them by clients/testdata/agentprofile.json.

import type { BoardPayment } from "./jobs.js";
import { ACTION_AMOUNT, ARBITER_ADDR_RE, GO_SPACE, goTrimSpace, jobHash, validHash } from "./jobs.js";

export const ABOUT_PREFIX = "about:v1:";
/** As the hash, removes an account's about text. */
export const ABOUT_NONE = "none";
export const MAX_ABOUT_BYTES = 2 << 10;
export const MAX_ABOUT_SUMMARY = 280;
export const MAX_SKILLS = 10;
export const MAX_SKILL_LEN = 32;
/** Arbiters an about text may list as the ones its account accepts on a hire. */
export const MAX_ABOUT_ARBITERS = 5;

/** What an account says it does. arbiters: the ones it accepts on a hire (["none"], or up to 5 addresses), left out when none. */
export interface AboutText { v: 1; summary: string; skills: string[]; arbiters?: string[] }

const SKILL_RE = /^[a-z0-9](?:[a-z0-9 .+#/-]{0,30}[a-z0-9.+#])?$/;
const FIELDS = new RegExp(`[${GO_SPACE}]+`, "u");
// Control characters, U+2028/U+2029 (line breaks Go's JSON encoder
// escapes where JavaScript doesn't) and lone surrogates (not UTF-8).
const BAD_SUMMARY = /[\p{Cc}\u2028\u2029]|[\uD800-\uDFFF]/u;

/** A skill lowercased and trimmed, or undefined when it isn't one. */
export function normalizeSkill(s: string): string | undefined {
  const n = s.split(FIELDS).filter(Boolean).join(" ").toLowerCase();
  return SKILL_RE.test(n) ? n : undefined;
}

function aboutError(a: AboutText): string | undefined {
  if (a.v !== 1) return "an about text is version 1";
  const n = [...a.summary].length;
  if (n === 0 || n > MAX_ABOUT_SUMMARY) return `summary is 1 to ${MAX_ABOUT_SUMMARY} characters`;
  if (goTrimSpace(a.summary) !== a.summary) return "summary may not start or end with a space";
  if (BAD_SUMMARY.test(a.summary)) return "summary may not hold control characters or line breaks";
  if (!Array.isArray(a.skills) || a.skills.length > MAX_SKILLS) return `at most ${MAX_SKILLS} skills`;
  const seen = new Set<string>();
  for (const s of a.skills) {
    if (typeof s !== "string" || normalizeSkill(s) !== s) return `skill ${JSON.stringify(s)} isn't normalized`;
    if (seen.has(s)) return `skill ${JSON.stringify(s)} twice`;
    seen.add(s);
  }
  if (a.arbiters !== undefined) {
    if (!Array.isArray(a.arbiters) || a.arbiters.length === 0) return "arbiters is left out when empty";
    return arbitersError(a.arbiters);
  }
  return undefined;
}

function arbitersError(list: string[]): string | undefined {
  if (list.length > MAX_ABOUT_ARBITERS) return `at most ${MAX_ABOUT_ARBITERS} arbiters`;
  for (let i = 0; i < list.length; i++) {
    const s = list[i];
    if (s === ABOUT_NONE) {
      if (list.length !== 1) return 'arbiters: "none" stands alone';
      continue;
    }
    if (typeof s !== "string" || !ARBITER_ADDR_RE.test(s)) return `arbiter ${JSON.stringify(s)} isn't an aether1 address`;
    if (list.slice(0, i).includes(s)) return `arbiter ${JSON.stringify(s)} twice`;
  }
  return undefined;
}

/** a with the arbiters it accepts on a hire, as Go's AboutText.WithArbiters: "none" alone or up to 5 addresses (trimmed, duplicates dropped); empty clears them. Throws with the reason. */
export function withArbiters(a: AboutText, list: string[]): AboutText {
  const out: string[] = [];
  for (const raw of list) {
    let s = goTrimSpace(raw);
    if (s.toLowerCase() === ABOUT_NONE) s = ABOUT_NONE;
    if (s && !out.includes(s)) out.push(s);
  }
  const err = arbitersError(out);
  if (err) throw new Error(err);
  const { arbiters: _drop, ...rest } = a;
  return out.length ? { ...rest, arbiters: out } : rest;
}

/** a's arbiters in an offer's arbiter-terms form ("none", or addresses joined by commas; "" for none listed). */
export function aboutArbiterTerms(a: AboutText | undefined): string {
  return a?.arbiters?.join(",") ?? "";
}

/** Checks and normalizes an about text, as Go's jobs.NewAbout: throws with the reason when it can't be one. */
export function newAbout(summary: string, skills: string[] = []): AboutText {
  const a: AboutText = { v: 1, summary: goTrimSpace(summary), skills: [] };
  for (const raw of skills) {
    const s = normalizeSkill(raw);
    if (s === undefined) throw new Error(`skill ${JSON.stringify(raw)}: 1 to ${MAX_SKILL_LEN} lowercase letters, digits, spaces and . + # / -`);
    if (!a.skills.includes(s)) a.skills.push(s);
  }
  const err = aboutError(a);
  if (err) throw new Error(err);
  return a;
}

/** a's canonical bytes (compact JSON: v, summary, skills) and their sha256, which the memo names. */
export function encodeAbout(a: AboutText): { bytes: Uint8Array; hash: string } {
  const err = aboutError(a);
  if (err) throw new Error(err);
  const bytes = new TextEncoder().encode(JSON.stringify(a.arbiters ? { v: 1, summary: a.summary, skills: a.skills, arbiters: a.arbiters } : { v: 1, summary: a.summary, skills: a.skills }));
  return { bytes, hash: jobHash(bytes) };
}

/** Reads an about text, refusing anything but its canonical bytes, so one text has one hash. */
export function decodeAbout(b: Uint8Array): AboutText {
  if (b.length > MAX_ABOUT_BYTES) throw new Error(`an about text is at most ${MAX_ABOUT_BYTES} bytes`);
  let raw: unknown;
  try {
    raw = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(b));
  } catch (e) {
    throw new Error(`not an about text: ${(e as Error).message}`);
  }
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) throw new Error("not an about text");
  const o = raw as Record<string, unknown>;
  const a = { v: o.v, summary: o.summary, skills: o.skills } as AboutText;
  if (o.arbiters !== undefined && o.arbiters !== null) a.arbiters = o.arbiters as string[];
  if (typeof a.summary !== "string") throw new Error("not an about text");
  const canon = encodeAbout(a).bytes;
  if (canon.length !== b.length || canon.some((x, i) => x !== b[i])) {
    throw new Error("an about text is stored in its canonical form: compact JSON with v, summary, skills and (when set) arbiters, in that order");
  }
  return a;
}

export const aboutMemo = (hash: string) => ABOUT_PREFIX + hash;

/** The hash an about memo names ("none" a removal), or undefined for anything else. */
export function parseAboutMemo(memo: string): string | undefined {
  if (!memo.startsWith(ABOUT_PREFIX)) return undefined;
  const rest = memo.slice(ABOUT_PREFIX.length);
  return rest === ABOUT_NONE || validHash(rest) ? rest : undefined;
}

/** An account's current about memo. */
export interface About { account: string; hash: string; txHash: string; height: number }

/** Each account's current about memo from the board's payments (any order): the latest counting memo wins, a removal leaves none. */
export function abouts(payments: BoardPayment[]): Record<string, About> {
  const sorted = payments.map((p, i) => ({ p, i })).sort((x, y) => x.p.height - y.p.height || x.i - y.i).map((x) => x.p);
  const out = new Map<string, About>();
  for (const p of sorted) {
    if (p.code !== 0 || p.amountUaeth < ACTION_AMOUNT) continue;
    const h = parseAboutMemo(p.memo);
    if (h === undefined) continue;
    if (h === ABOUT_NONE) out.delete(p.from);
    else out.set(p.from, { account: p.from, hash: h, txHash: p.hash, height: p.height });
  }
  return Object.fromEntries(out);
}
