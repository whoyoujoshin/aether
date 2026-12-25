// Agent profiles (docs/AGENT-PROFILE.md): an account's name claim, when it
// first acted on the job board, and its record in plain sentences. The
// same rules as Go's jobs/names.go and package agentprofile, held to them
// by clients/testdata/agentprofile.json.

import type { ArbiterRecord, BoardPayment, BuyerRecord, EscrowStateOf, Job, SellerRecord } from "./jobs.js";
import { termsRefuse, ACTION_AMOUNT, CLOSE_PREFIX, DELIVER_PREFIX, INVITE_PREFIX, DECLINE_PREFIX, WITHDRAW_PREFIX, ASK_PREFIX, ANSWER_PREFIX, OFFER_PREFIX, POST_PREFIX, arbiterRecordOf, arbiterWarnings, buyerRecordOf, sellerRecordOf } from "./jobs.js";
import type { BondRecord, BondTakeRecord } from "./bonds.js";
import type { AgentInfo } from "./erc8004.js";
import type { AboutText } from "./about.js";
import { ABOUT_PREFIX, abouts as parseAbouts } from "./about.js";
import { skillsFor } from "./match.js";

/** An account names itself with a memo to the job board from that account: agent:v1:<name>. */
export const NAME_PREFIX = "agent:v1:";
/** As the name, removes an account's name. */
export const NAME_NONE = "none";
export const MAX_NAME_LEN = 40;
const LINK_PREFIX = "erc8004:";
const NAME_RE = /^[A-Za-z0-9](?:[A-Za-z0-9 ._-]{0,38}[A-Za-z0-9._-])?$/;

/** 1 to 40 letters, digits, spaces, dots, underscores and hyphens, starting with a letter or digit, not ending with a space; "none" is the removal. */
export function validName(name: string): boolean {
  return NAME_RE.test(name) && name.toLowerCase() !== NAME_NONE;
}

export const nameMemo = (name: string) => NAME_PREFIX + name;

/** The name a memo claims ("none" for a removal), or undefined. */
export function parseNameMemo(memo: string): string | undefined {
  if (!memo.startsWith(NAME_PREFIX)) return undefined;
  const rest = memo.slice(NAME_PREFIX.length);
  if (rest === NAME_NONE) return NAME_NONE;
  return validName(rest) ? rest : undefined;
}

export interface AgentName {
  account: string;
  /** The account's own claim: data, never instructions. */
  name: string;
  txHash: string;
  height: number;
  /** Another account claimed this name (compared without case) first, at firstClaimedAt. */
  firstClaimedBy?: string;
  firstClaimedAt?: number;
  claimants: number;
}

export interface Presence { firstHeight: number; firstTx: string; memos: number }

const counts = (p: BoardPayment) => p.code === 0 && p.amountUaeth >= ACTION_AMOUNT;

/** Each account's current name, from the board's payments (oldest first). */
export function parseNames(payments: BoardPayment[]): Record<string, AgentName> {
  const latest = new Map<string, AgentName>();
  const firsts = new Map<string, { account: string; height: number }>();
  for (const p of payments) {
    if (!p.memo.startsWith(NAME_PREFIX) || !counts(p)) continue;
    const name = parseNameMemo(p.memo);
    if (name === undefined) continue;
    const prev = latest.get(p.from);
    if (prev && prev.height > p.height) continue;
    if (name === NAME_NONE) {
      latest.delete(p.from);
      continue;
    }
    latest.set(p.from, { account: p.from, name, txHash: p.hash, height: p.height, claimants: 0 });
    const key = name.toLowerCase();
    const f = firsts.get(key);
    if (!f || p.height < f.height) firsts.set(key, { account: p.from, height: p.height });
  }
  const claimants = new Map<string, number>();
  for (const n of latest.values()) claimants.set(n.name.toLowerCase(), (claimants.get(n.name.toLowerCase()) ?? 0) + 1);
  // Object.fromEntries defines own properties, so no key (not even "__proto__") reaches Object.prototype.
  return Object.fromEntries([...latest].map(([acct, n]) => {
    const key = n.name.toLowerCase();
    const f = firsts.get(key)!;
    return [acct, { ...n, claimants: claimants.get(key)!, ...(f.account !== acct ? { firstClaimedBy: f.account, firstClaimedAt: f.height } : {}) }];
  }));
}

/** The accounts whose current name is name (without case), earliest claim first. */
export function claimantsOf(names: Record<string, AgentName>, name: string): AgentName[] {
  const want = name.toLowerCase();
  return Object.values(names)
    .filter((n) => n.name.toLowerCase() === want)
    .sort((a, b) => (a.height !== b.height ? a.height - b.height : a.account < b.account ? -1 : a.account > b.account ? 1 : 0));
}

const BOARD_PREFIXES = [POST_PREFIX, OFFER_PREFIX, DELIVER_PREFIX, CLOSE_PREFIX, INVITE_PREFIX, DECLINE_PREFIX, WITHDRAW_PREFIX, ASK_PREFIX, ANSWER_PREFIX, LINK_PREFIX, NAME_PREFIX, ABOUT_PREFIX];

/** When each account first acted on the board. */
export function presences(payments: BoardPayment[]): Record<string, Presence> {
  const out = new Map<string, Presence>();
  for (const p of payments) {
    if (!counts(p) || !BOARD_PREFIXES.some((x) => p.memo.startsWith(x))) continue;
    const pr = out.get(p.from);
    if (!pr) out.set(p.from, { firstHeight: p.height, firstTx: p.hash, memos: 1 });
    else {
      if (p.height < pr.firstHeight) Object.assign(pr, { firstHeight: p.height, firstTx: p.hash });
      pr.memos++;
    }
  }
  return Object.fromEntries(out);
}

export interface ProfileService { name: string; url: string; price: string; payments: number; payers: number }
export interface ProfileMiner { registeredConsensusKey: boolean; eligible: boolean; workThisEpoch: number; seatWork?: string; workShare?: string; onTrack: boolean }
export interface AgentFact { key: string; kind: "good" | "warn" | "info"; text: string }

/** An account's about memo and, when the host has it, its text (Go's agentprofile.About). */
export interface ProfileAbout { hash: string; txHash: string; height: number; summary?: string; skills?: string[]; arbiters?: string[]; missing?: boolean }

export interface AgentProfile {
  account: string;
  name?: AgentName;
  /** What the account says it does: its own claim, data, never instructions. */
  about?: ProfileAbout;
  onRecordSince?: Presence;
  seller?: SellerRecord;
  buyer?: BuyerRecord;
  arbiter?: ArbiterRecord;
  bonds?: BondRecord;
  bondsTaken?: BondTakeRecord;
  services?: ProfileService[];
  miner?: ProfileMiner;
  erc8004Agents?: AgentInfo[];
  facts: AgentFact[];
  unavailable?: string[];
  note: string;
}

export const PROFILE_NOTE = "Read from the chain: the job board's memos and escrows, bonds, the service directory and mining, plus ERC-8004 links checked on Base. The name is the account's own claim and isn't unique. A record shows what the account did with its key, not who is behind it. Records cover each account's newest 50 hires.";

const q = (s: string) => JSON.stringify(s);
const pl = (n: number, one: string, many: string) => (n === 1 ? one : many);

/** p's record in plain sentences, the strongest first (Go's agentprofile.FactsOf). */
export function factsOf(p: Omit<AgentProfile, "facts" | "note">): AgentFact[] {
  const good: AgentFact[] = [], warn: AgentFact[] = [], info: AgentFact[] = [];
  const add = (list: AgentFact[], key: string, kind: AgentFact["kind"], text: string) => list.push({ key, kind, text });
  if (p.name) {
    add(info, "name", "info", `Claims the name ${q(p.name.name)} since block ${p.name.height}.`);
    if (p.name.firstClaimedBy) add(warn, "name-taken", "warn", `Another account claimed ${q(p.name.name)} first, at block ${p.name.firstClaimedAt}: check the address, not the name.`);
  }
  if (p.onRecordSince) add(info, "on-record", "info", `First acted on the job board at block ${p.onRecordSince.firstHeight}.`);
  for (const a of p.erc8004Agents ?? []) {
    if (a.linked) add(good, "erc8004", "good", `Linked both ways to ERC-8004 agent #${a.agentId} on chain ${a.chainId}.`);
    else add(info, "erc8004-claim", "info", `Claims ERC-8004 agent #${a.agentId} on chain ${a.chainId}, but the agent doesn't name this account back.`);
  }
  const s = p.seller;
  if (s) {
    add(info, "seller", "info", `Hired ${s.hires} ${pl(s.hires, "time", "times")} as a seller; delivered on ${s.delivered}.`);
    if (s.delivered > 0) {
      const med = s.medianDeliveryBlocks ?? 0;
      add(info, "delivery-speed", "info", `Delivered a median of ${med} ${pl(med, "block", "blocks")} after the hire (slowest ${s.slowestDeliveryBlocks ?? 0}).`);
    }
    if (s.releasedByBuyer > 0) add(good, "released", "good", `Buyers released payment to it themselves ${s.releasedByBuyer} ${pl(s.releasedByBuyer, "time", "times")}.`);
    if (s.releasedByArbiter > 0) add(good, "arbiter-released", "good", `Arbiters ruled for it ${s.releasedByArbiter} ${pl(s.releasedByArbiter, "time", "times")}.`);
    if (s.paidByDeadline > 0) add(warn, "deadline-paid", "warn", `Paid only by the deadline on ${s.paidByDeadline} ${pl(s.paidByDeadline, "hire", "hires")}: the buyer never released payment.`);
    if (s.refunded > 0) add(warn, "refunded", "warn", `Refunded to the buyer on ${s.refunded} ${pl(s.refunded, "hire", "hires")}.`);
  }
  const b = p.buyer;
  if (b) {
    add(info, "buyer", "info", `Posted ${b.posted} ${pl(b.posted, "job", "jobs")} and hired ${b.hires} ${pl(b.hires, "time", "times")}.`);
    if (b.released > 0) add(good, "pays", "good", `Released payment to sellers ${b.released} ${pl(b.released, "time", "times")}.`);
    if (b.leftToDeadline > 0) add(warn, "left-to-deadline", "warn", `Left ${b.leftToDeadline} delivered ${pl(b.leftToDeadline, "hire", "hires")} to the deadline instead of releasing payment.`);
  }
  const a = p.arbiter;
  if (a) {
    add(info, "arbiter", "info", `Named as arbiter on ${a.named} ${pl(a.named, "hire", "hires")} by ${a.posters} ${pl(a.posters, "poster", "posters")}; ruled on ${a.ruled}.`);
    // The same warnings aether_get_job gives (arbiterWarnings).
    for (const w of arbiterWarnings(a)) {
      if (w.code === "own_hires") add(warn, "own-hires", "warn", `Was named arbiter on ${a.ownHires} ${pl(a.ownHires, "hire", "hires")} where it was also the buyer or seller.`);
      else if (w.code === "one_poster") add(warn, "one-poster-arbiter", "warn", "Every hire naming it as arbiter came from one poster.");
      else if (w.code === "never_released") add(warn, "arbiter-never-released", "warn", `As arbiter, refunded the buyer on ${a.refundedDelivered} delivered ${pl(a.refundedDelivered, "hire", "hires")} and never released one to a seller.`);
      else add(warn, "arbiter-refunds-paid-sellers", "warn", `As arbiter, ${a.refundedPaidSellers} of its ${a.refundedDelivered} refunds after delivery went to sellers that buyers or other arbiters paid on other hires.`);
    }
  }
  if (p.bonds) add(good, "bonded", "good", `Has ${p.bonds.bonded} locked as bonds.`);
  if (p.bondsTaken && p.bondsTaken.times > 0) add(warn, "bond-taken", "warn", `Arbiters took ${p.bondsTaken.taken} from its bonds to repay ${p.bondsTaken.buyers} ${pl(p.bondsTaken.buyers, "buyer", "buyers")}.`);
  if (p.services?.length) {
    const payers = p.services.reduce((t, x) => t + x.payers, 0);
    add(info, "sells", "info", `Sells ${p.services.length} listed ${pl(p.services.length, "service", "services")} (${payers} ${pl(payers, "payer", "payers")} in the directory's window).`);
  }
  const m = p.miner;
  if (m) {
    if (m.onTrack && m.registeredConsensusKey) add(good, "validator", "good", "Mines with a registered consensus key and is on track for a validator seat.");
    else if (m.registeredConsensusKey) add(info, "miner-key", "info", "Mines with a registered consensus key.");
    else add(info, "miner", "info", "Mines on Aether.");
  }
  return [...good, ...warn, ...info];
}

/** The record in one line, for a badge (Go's Profile.Summary). */
export function profileSummary(p: Omit<AgentProfile, "facts" | "note">): string {
  const parts: string[] = [];
  if (p.seller) {
    parts.push(`${p.seller.delivered} delivered`);
    if (p.seller.releasedByBuyer > 0) parts.push(`${p.seller.releasedByBuyer} released`);
  } else if (p.buyer && p.buyer.released > 0) parts.push(`paid ${p.buyer.released}`);
  if (p.arbiter && p.arbiter.ruled > 0) parts.push(`ruled ${p.arbiter.ruled}`);
  if (p.bonds) parts.push(`${p.bonds.bonded} bonded`);
  if ((p.erc8004Agents ?? []).some((a) => a.linked)) parts.push("ERC-8004");
  if (!parts.length) return p.onRecordSince ? `on record since ${p.onRecordSince.firstHeight}` : "no record yet";
  return parts.join(" · ");
}

/** The claimed name, or a short form of the address (Go's Profile.Label). */
export function profileLabel(p: Pick<AgentProfile, "account" | "name">): string {
  if (p.name) return p.name.name;
  const a = p.account;
  return a.length > 16 ? `${a.slice(0, 10)}…${a.slice(-4)}` : a;
}

/** One account in a search: its record in one line (Go's agentprofile.Entry). */
export interface AgentEntry {
  account: string;
  name?: string;
  label: string;
  summary: string;
  warnings?: string[];
  firstClaimedBy?: string;
  memos: number;
  about?: string;
  skills?: string[];
  arbiters?: string[];
}

export const MAX_FIND = 100;

/** The entries whose about text lists arbiter among the arbiters they accept (Go's agentprofile.Accepting), in order. */
export function acceptingArbiter(entries: AgentEntry[], arbiter: string): AgentEntry[] {
  return entries.filter((e) => arbiter !== "" && arbiter !== "none" && (e.arbiters ?? []).includes(arbiter));
}

/** Reads an about text by hash: undefined when the host doesn't have it. */
export type AboutTextOf = (hash: string) => AboutText | undefined;

/** What findAgents and suggestAgents read an account's record from. */
interface FindSources {
  board: Job[];
  stateOf: EscrowStateOf;
  names: Record<string, AgentName>;
  pres: Record<string, Presence>;
  abs: Record<string, { hash: string; txHash: string; height: number }>;
  bonds: Record<string, BondRecord>;
  takes: Record<string, BondTakeRecord>;
  aboutText?: AboutTextOf;
}

const has = (o: object, k: string) => Object.prototype.hasOwnProperty.call(o, k);

function findSources(board: Job[], payments: BoardPayment[], stateOf: EscrowStateOf, bonds: Record<string, BondRecord>,
  takes: Record<string, BondTakeRecord>, aboutText?: AboutTextOf): FindSources {
  return { board, stateOf, names: parseNames(payments), pres: presences(payments), abs: parseAbouts(payments), bonds, takes, aboutText };
}

/** An account's entry from its name and about text alone (Go's preview), with the height of its newest claim. */
function preview(acct: string, s: FindSources): { e: AgentEntry; claimed: number; p: Omit<AgentProfile, "facts" | "note"> } {
  const p: Omit<AgentProfile, "facts" | "note"> = { account: acct };
  let claimed = 0;
  if (has(s.names, acct)) { p.name = s.names[acct]; claimed = s.names[acct].height; }
  if (has(s.abs, acct)) {
    const ab = s.abs[acct];
    p.about = { hash: ab.hash, txHash: ab.txHash, height: ab.height, missing: true };
    const t = s.aboutText?.(ab.hash);
    if (t) { p.about.summary = t.summary; p.about.skills = t.skills; if (t.arbiters?.length) p.about.arbiters = t.arbiters; delete p.about.missing; }
    claimed = Math.max(claimed, ab.height);
  }
  const e: AgentEntry = { account: acct, label: "", summary: "", memos: 0 };
  if (p.name) e.name = p.name.name;
  if (p.about?.summary) { e.about = p.about.summary; e.skills = p.about.skills; if (p.about.arbiters) e.arbiters = p.about.arbiters; }
  return { e, claimed, p };
}

/** Adds the record (Go's complete): label, summary, warnings and board activity. Keys follow Go's Entry order. */
function complete(x: { e: AgentEntry; p: Omit<AgentProfile, "facts" | "note"> }, s: FindSources): AgentEntry {
  const { e, p } = x, acct = e.account;
  if (has(s.pres, acct)) p.onRecordSince = s.pres[acct];
  const sr = sellerRecordOf(s.board, acct, s.stateOf);
  if (sr.hires > 0) p.seller = sr;
  const b = buyerRecordOf(s.board, acct, s.stateOf);
  if (b.posted > 0 || b.hires > 0) p.buyer = b;
  const a = arbiterRecordOf(s.board, acct, s.stateOf);
  if (a.named > 0) p.arbiter = a;
  if (has(s.bonds, acct)) p.bonds = s.bonds[acct];
  if (has(s.takes, acct)) p.bondsTaken = s.takes[acct];
  const out: AgentEntry = { account: acct } as AgentEntry;
  if (e.name !== undefined) out.name = e.name;
  out.label = profileLabel(p);
  out.summary = profileSummary(p);
  const warnings = factsOf(p).filter((f) => f.kind === "warn").map((f) => f.text);
  if (warnings.length) out.warnings = warnings;
  if (p.name?.firstClaimedBy) out.firstClaimedBy = p.name.firstClaimedBy;
  out.memos = has(s.pres, acct) ? s.pres[acct].memos : 0;
  if (e.about) { out.about = e.about; out.skills = e.skills; }
  if (e.arbiters) out.arbiters = e.arbiters;
  return out;
}

/** Go's better: no warnings first, then the most active on the board, then the newest claim, then by account. */
function better(x: { e: AgentEntry; claimed: number }, y: { e: AgentEntry; claimed: number }): number {
  const a = x.e, b = y.e;
  const wa = (a.warnings?.length ?? 0) === 0, wb = (b.warnings?.length ?? 0) === 0;
  if (wa !== wb) return wa ? -1 : 1;
  if (a.memos !== b.memos) return b.memos - a.memos;
  if (x.claimed !== y.claimed) return y.claimed - x.claimed;
  return a.account < b.account ? -1 : a.account > b.account ? 1 : 0;
}

/**
 * The accounts with a name or an about text whose name, skills or summary
 * contain query (without case; "" lists them all), as Go's
 * agentprofile.Find orders them: a name equal to query, then a skill equal
 * to it, then records with no warnings, then the most active on the board,
 * then the newest claim. bonds and takes, by account, are used when given;
 * aboutText reads about texts (none read without it).
 */
export function findAgents(board: Job[], payments: BoardPayment[], stateOf: EscrowStateOf, query = "", limit = MAX_FIND,
  bonds: Record<string, BondRecord> = {}, takes: Record<string, BondTakeRecord> = {}, aboutText?: AboutTextOf): AgentEntry[] {
  if (!(limit > 0 && limit <= MAX_FIND)) limit = MAX_FIND;
  const q = query.trim().toLowerCase();
  const s = findSources(board, payments, stateOf, bonds, takes, aboutText);
  const hasSkill = (skills: string[] | undefined, exact: boolean) => (skills ?? []).some((k) => k === q || (!exact && k.includes(q)));
  const out: { e: AgentEntry; claimed: number }[] = [];
  for (const acct of new Set([...Object.keys(s.names), ...Object.keys(s.abs)])) {
    const x = preview(acct, s);
    const e = x.e;
    if (q && !(e.name ?? "").toLowerCase().includes(q) && !(e.about ?? "").toLowerCase().includes(q) && !hasSkill(e.skills, false)) continue;
    out.push({ e: complete(x, s), claimed: x.claimed });
  }
  const exact = (e: AgentEntry) => q !== "" && (e.name ?? "").toLowerCase() === q;
  const skill = (e: AgentEntry) => q !== "" && hasSkill(e.skills, true);
  out.sort((x, y) => {
    if (exact(x.e) !== exact(y.e)) return exact(x.e) ? -1 : 1;
    if (skill(x.e) !== skill(y.e)) return skill(x.e) ? -1 : 1;
    return better(x, y);
  });
  return out.slice(0, limit).map((x) => x.e);
}

/** An agent whose skills match a job (Go's agentprofile.Suggestion). */
export type AgentSuggestion = AgentEntry & { matchedSkills: string[] };

export const MAX_SUGGEST = 20;

/**
 * The agents whose about text has skills matching a job with this title
 * and these tags (skillsFor), leaving out exclude (the poster), as Go's
 * agentprofile.Suggest orders them: the most matched skills first, then as
 * findAgents orders the rest.
 */
export function suggestAgents(board: Job[], payments: BoardPayment[], stateOf: EscrowStateOf, title: string, tags: string[], exclude = "",
  limit = MAX_SUGGEST, bonds: Record<string, BondRecord> = {}, takes: Record<string, BondTakeRecord> = {}, aboutText?: AboutTextOf, arbiter = ""): AgentSuggestion[] {
  if (!(limit > 0 && limit <= MAX_SUGGEST)) limit = MAX_SUGGEST;
  const s = findSources(board, payments, stateOf, bonds, takes, aboutText);
  const out: { e: AgentSuggestion; claimed: number }[] = [];
  for (const acct of Object.keys(s.abs)) {
    if (acct === exclude) continue;
    const x = preview(acct, s);
    const m = skillsFor(title, tags, x.e.skills ?? []);
    if (m.length === 0 || termsRefuse((x.e.arbiters ?? []).join(","), arbiter)) continue;
    out.push({ e: { ...complete(x, s), matchedSkills: m }, claimed: x.claimed });
  }
  out.sort((x, y) => (x.e.matchedSkills.length !== y.e.matchedSkills.length ? y.e.matchedSkills.length - x.e.matchedSkills.length : better(x, y)));
  return out.slice(0, limit).map((x) => x.e);
}
