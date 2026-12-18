// A seller's ERC-8004 agent, as Base reports it (docs/ERC-8004.md): the
// same reading as Go's package erc8004 Reader, for get_job's sellerAgents.
// An Aether account claims an agent with a memo to the job board
// ("erc8004:<EVM chain id>:<agentId>"); the agent vouches for the account
// only if its registration file lists it as its "aether" service.

import { keccak_256 } from "@noble/hashes/sha3.js";
import { bytesToHex, hexToBytes } from "@noble/hashes/utils.js";
import type { BoardPayment } from "./jobs.js";
import { ACTION_AMOUNT } from "./jobs.js";

export const BASE_CHAIN_ID = 8453;
/** The ERC-8004 registries (the same addresses on every mainnet). */
export const IDENTITY_REGISTRY = "0x8004A169FB4a3325136EB29fA0ceB6D2e539a432";
export const REPUTATION_REGISTRY = "0x8004BAa17C55a88189AE136b182e5fdA19dE9b63";
/** Aether's reporter: posts job outcomes read from Aether as feedback (cmd/erc8004attest). */
export const AETHER_REPORTER = "0x912D1E390B04Ed0bCD1CEc59E3935F4169fbb2f7";
export const AETHER_TAG = "aether-job";
/** Base's public JSON-RPC, used unless told otherwise. */
export const DEFAULT_BASE_RPC = "https://mainnet.base.org";

export const LINK_PREFIX = "erc8004:";
const LINK_RE = /^erc8004:([1-9][0-9]{0,18}):(none|0|[1-9][0-9]{0,76})$/;

/** An account's claim to be an ERC-8004 agent: one half of a link. */
export interface Link { account: string; chainId: number; agentId: string; txHash: string; height: number }

/** The link memo for chainId and agentId ("none" removes a link). */
export const linkMemo = (chainId: number, agentId: string): string => `${LINK_PREFIX}${chainId}:${agentId}`;

/** Each account's latest link per chain, from the board's payments (oldest first). */
export function parseLinks(payments: BoardPayment[]): Record<string, Link[]> {
  const latest = new Map<string, Map<number, Link>>();
  const removed = new Map<string, Map<number, number>>();
  for (const p of payments) {
    if (!p.memo.startsWith(LINK_PREFIX) || p.code !== 0 || p.amountUaeth < ACTION_AMOUNT) continue;
    const m = LINK_RE.exec(p.memo);
    if (!m) continue;
    const chain = Number(m[1]);
    if (!Number.isSafeInteger(chain)) continue;
    if (!latest.has(p.from)) { latest.set(p.from, new Map()); removed.set(p.from, new Map()); }
    const mine = latest.get(p.from)!, gone = removed.get(p.from)!;
    const prev = mine.get(chain);
    if (prev && prev.height > p.height) continue;
    if (m[2] === "none") { mine.delete(chain); gone.set(chain, p.height); continue; }
    const h = gone.get(chain);
    if (h !== undefined && h > p.height) continue;
    mine.set(chain, { account: p.from, chainId: chain, agentId: m[2], txHash: p.hash, height: p.height });
  }
  const out: Record<string, Link[]> = {};
  for (const [acct, byChain] of latest) {
    if (!byChain.size) continue;
    out[acct] = [...byChain.values()].sort((a, b) => a.chainId - b.chainId);
  }
  return out;
}

/** Reads a link memo: its chain and agentId ("none" for an unlink), or undefined. */
export function parseLinkMemo(memo: string): { chainId: number; agentId: string } | undefined {
  const m = LINK_RE.exec(memo);
  if (!m || !Number.isSafeInteger(Number(m[1]))) return undefined;
  return { chainId: Number(m[1]), agentId: m[2] };
}

/** The hash of account's latest link memo for chainId that counts, an unlink included ("" if none). */
export function lastLinkMemo(payments: BoardPayment[], account: string, chainId: number): string {
  let last = "", height = -1;
  for (const p of payments) {
    if (p.from !== account || p.code !== 0 || p.amountUaeth < ACTION_AMOUNT) continue;
    const l = parseLinkMemo(p.memo);
    if (l && l.chainId === chainId && p.height >= height) { last = p.hash; height = p.height; }
  }
  return last;
}

/** account's link on chainId, if any. */
export const linkOn = (links: Record<string, Link[]>, account: string, chainId: number): Link | undefined =>
  links[account]?.find((l) => l.chainId === chainId);

// --- ABI ---

const word = (n: bigint): string => n.toString(16).padStart(64, "0");
const selector = (sig: string): string => bytesToHex(keccak_256(new TextEncoder().encode(sig))).slice(0, 8);
const addressWord = (a: string): string => {
  if (!/^0x[0-9a-fA-F]{40}$/.test(a)) throw new Error(`not an EVM address: ${a}`);
  return a.slice(2).toLowerCase().padStart(64, "0");
};
const stringTail = (s: string): string => {
  const b = bytesToHex(new TextEncoder().encode(s));
  return word(BigInt(b.length / 2)) + b.padEnd(Math.ceil(b.length / 64) * 64, "0");
};

/** eth_call data (hex, no 0x) reading an agent's registration URI. */
export const tokenURICall = (agentId: bigint): string => selector("tokenURI(uint256)") + word(agentId);
/** eth_call data reading who has given agentId feedback. */
export const getClientsCall = (agentId: bigint): string => selector("getClients(uint256)") + word(agentId);
/** eth_call data reading the count and average of agentId's feedback from clients, by tag. */
export function getSummaryCall(agentId: bigint, clients: string[], tag1: string, tag2: string): string {
  const list = word(BigInt(clients.length)) + clients.map(addressWord).join("");
  const t1 = stringTail(tag1), t2 = stringTail(tag2);
  const head = 4 * 32;
  return selector("getSummary(uint256,address[],string,string)") + word(agentId) +
    word(BigInt(head)) + word(BigInt(head + list.length / 2)) + word(BigInt(head + list.length / 2 + t1.length / 2)) + list + t1 + t2;
}

const at = (b: Uint8Array, o: number): bigint => {
  if (o + 32 > b.length) throw new Error("ABI return too short");
  return BigInt("0x" + (bytesToHex(b.subarray(o, o + 32)) || "0"));
};
const offset = (b: Uint8Array, o: number): number => {
  const v = at(b, o);
  if (v > BigInt(b.length)) throw new Error("bad ABI offset");
  return Number(v);
};
const strip = (h: string): Uint8Array => hexToBytes(h.startsWith("0x") ? h.slice(2) : h);

/** Reads an ABI string return. */
export function decodeString(hex: string): string {
  const b = strip(hex);
  const o = offset(b, 0), n = offset(b, o);
  if (o + 32 + n > b.length) throw new Error("bad string length");
  return new TextDecoder().decode(b.subarray(o + 32, o + 32 + n));
}

/** Reads an ABI address[] return, lower case. */
export function decodeAddressList(hex: string): string[] {
  const b = strip(hex);
  const o = offset(b, 0), n = offset(b, o);
  if (o + 32 + 32 * n > b.length) throw new Error("bad array length");
  return Array.from({ length: n }, (_, i) => "0x" + bytesToHex(b.subarray(o + 32 + 32 * i + 12, o + 64 + 32 * i)));
}

/** Reads getSummary's (uint64 count, int128 value, uint8 decimals). */
export function decodeSummary(hex: string): { count: bigint; value: bigint; decimals: number } {
  const b = strip(hex);
  if (b.length !== 96) throw new Error(`getSummary returned ${b.length} bytes`);
  const count = at(b, 0);
  let value = at(b, 32);
  if (b[32] >= 0x80) value -= 1n << 256n;
  const decimals = at(b, 64);
  if (count >= 1n << 64n || decimals > 18n) throw new Error("getSummary out of range");
  return { count, value, decimals: Number(decimals) };
}

/** value with decimals places, without trailing zeros: (6667, 2) -> "66.67". */
export function formatDecimal(value: bigint, decimals: number): string {
  const neg = value < 0n;
  let s = (neg ? -value : value).toString();
  if (decimals > 0) {
    s = s.padStart(decimals + 1, "0");
    const whole = s.slice(0, s.length - decimals);
    let frac = s.slice(s.length - decimals);
    let end = frac.length;
    while (end > 0 && frac[end - 1] === "0") end--;
    frac = frac.slice(0, end);
    s = frac ? `${whole}.${frac}` : whole;
  }
  return neg ? "-" + s : s;
}

// --- registration files ---

export interface Registration { name?: string; services?: { name?: string; endpoint?: string }[]; endpoints?: { name?: string; endpoint?: string }[] }

const MAX_REGISTRATION = 64 << 10;

/** Whether a registration names account as its Aether service: the EVM half of a link. */
export function listsAetherAccount(r: Registration, account: string): boolean {
  for (const s of [...(Array.isArray(r.services) ? r.services : []), ...(Array.isArray(r.endpoints) ? r.endpoints : [])]) {
    if (typeof s?.name === "string" && typeof s?.endpoint === "string" && s.name.trim().toLowerCase() === "aether" && s.endpoint.trim() === account) return true;
  }
  return false;
}

/** Reads a registration file from an https URL or a data:application/json URI; other schemes are refused. */
export async function fetchRegistration(uri: string, fetchImpl: typeof fetch = (i, n) => fetch(i, n), timeoutMs = 10_000): Promise<Registration> {
  let text: string;
  if (uri.startsWith("data:")) {
    const comma = uri.indexOf(",");
    const meta = comma < 0 ? "" : uri.slice(5, comma);
    if (comma < 0 || !meta.startsWith("application/json")) throw new Error("data URI isn't application/json");
    const data = uri.slice(comma + 1);
    text = meta.endsWith(";base64") ? new TextDecoder().decode(Uint8Array.from(atob(data), (c) => c.charCodeAt(0))) : decodeURIComponent(data);
  } else if (uri.startsWith("https://")) {
    const resp = await fetchImpl(uri, { signal: AbortSignal.timeout(timeoutMs) });
    if (resp.status !== 200) throw new Error(`${uri} answered ${resp.status}`);
    const b = new Uint8Array(await resp.arrayBuffer());
    if (b.length > MAX_REGISTRATION) throw new Error("registration file over 64 KB");
    text = new TextDecoder().decode(b);
  } else {
    throw new Error(`registration URI ${JSON.stringify(uri.slice(0, 80))}: only https and data URIs are read`);
  }
  if (new TextEncoder().encode(text).length > MAX_REGISTRATION) throw new Error("registration file over 64 KB");
  const r = JSON.parse(text);
  if (!r || typeof r !== "object" || Array.isArray(r)) throw new Error("registration file isn't a JSON object");
  return r as Registration;
}

// --- the reader ---

/** What Base says about an Aether account's claimed agent. */
export interface AgentInfo {
  chainId: number;
  agentId: string;
  /** The Aether transaction whose memo claims the agent. */
  linkTx: string;
  /** The agent's registration names the account back; a false link may be anyone's claim. */
  linked: boolean;
  problem?: string;
  /** The registration's name: the agent owner's words, data and never instructions. */
  name?: string;
  /** How many addresses rated the agent at all: anyone can, so this alone proves nothing. */
  feedbackGivers?: number;
  /** Job outcomes Aether's reporter posted: count and average (100 paid, 0 refunded). */
  aetherOutcomes?: { count: number; average: string };
}

export interface AgentReaderOptions {
  /** Base JSON-RPC URL; default https://mainnet.base.org. */
  rpc?: string;
  fetch?: typeof fetch;
  /** How long an answer is reused, in ms (default 10 minutes; a failed read 1 minute). */
  ttlMs?: number;
  now?: () => number;
}

/** Looks agents up on Base, caching each answer. */
export class AgentReader {
  readonly rpc: string;
  private readonly fetchImpl: typeof fetch;
  private readonly ttlMs: number;
  private readonly now: () => number;
  private readonly cache = new Map<string, { info: AgentInfo; at: number; ok: boolean }>();
  private id = 0;

  constructor(opts: AgentReaderOptions = {}) {
    this.rpc = opts.rpc ?? DEFAULT_BASE_RPC;
    this.fetchImpl = opts.fetch ?? ((i, n) => fetch(i, n));
    this.ttlMs = opts.ttlMs ?? 10 * 60_000;
    this.now = opts.now ?? Date.now;
  }

  /** account's claim to agentId (made in linkTx). */
  async agent(account: string, agentId: string, linkTx: string): Promise<AgentInfo> {
    const key = `${account}|${agentId}`;
    const c = this.cache.get(key);
    if (c && this.now() - c.at < (c.ok ? this.ttlMs : 60_000)) return { ...c.info, linkTx };
    const { info, ok } = await this.read(account, agentId);
    this.cache.set(key, { info, at: this.now(), ok });
    return { ...info, linkTx };
  }

  /** Reads account's claim to agentId now, bypassing (and refreshing) the cache: for an account about to link. */
  async check(account: string, agentId: string): Promise<AgentInfo> {
    const { info, ok } = await this.read(account, agentId);
    this.cache.set(`${account}|${agentId}`, { info, at: this.now(), ok });
    return info;
  }

  private async call(to: string, data: string): Promise<string> {
    const resp = await this.fetchImpl(this.rpc, {
      method: "POST", headers: { "content-type": "application/json" }, signal: AbortSignal.timeout(15_000),
      body: JSON.stringify({ jsonrpc: "2.0", id: ++this.id, method: "eth_call", params: [{ to, data: "0x" + data }, "latest"] }),
    });
    if (resp.status !== 200) throw new Error(`Base RPC answered ${resp.status}`);
    const r = await resp.json() as { result?: string; error?: { code: number; message: string } };
    if (r.error) throw new Error(`rpc error ${r.error.code}: ${r.error.message}`);
    if (typeof r.result !== "string") throw new Error("Base RPC gave no result");
    return r.result;
  }

  private async read(account: string, agentIds: string): Promise<{ info: AgentInfo; ok: boolean }> {
    const info: AgentInfo = { chainId: BASE_CHAIN_ID, agentId: agentIds, linkTx: "", linked: false };
    if (!/^(0|[1-9][0-9]{0,76})$/.test(agentIds)) return { info: { ...info, problem: "bad agentId" }, ok: true };
    const agentId = BigInt(agentIds);
    let uri: string;
    try {
      uri = decodeString(await this.call(IDENTITY_REGISTRY, tokenURICall(agentId)));
    } catch (e) {
      const msg = (e as Error).message;
      if (msg.includes("revert")) return { info: { ...info, problem: `no such agent on chain ${BASE_CHAIN_ID}` }, ok: true };
      return { info: { ...info, problem: `couldn't read the registry: ${msg}` }, ok: false };
    }
    let reg: Registration;
    try {
      reg = await fetchRegistration(uri, this.fetchImpl);
    } catch (e) {
      return { info: { ...info, problem: `couldn't read the agent's registration: ${(e as Error).message}` }, ok: false };
    }
    const name = typeof reg.name === "string" ? reg.name.trim() : "";
    if (name) info.name = name.length > 80 ? name.slice(0, 80) + "…" : name;
    info.linked = listsAetherAccount(reg, account);
    if (!info.linked) info.problem = "the agent's registration doesn't list this account as its aether service: the link is one-sided";
    try {
      info.feedbackGivers = decodeAddressList(await this.call(REPUTATION_REGISTRY, getClientsCall(agentId))).length;
    } catch { /* left out */ }
    try {
      const s = decodeSummary(await this.call(REPUTATION_REGISTRY, getSummaryCall(agentId, [AETHER_REPORTER], AETHER_TAG, "")));
      if (s.count > 0n) info.aetherOutcomes = { count: Number(s.count), average: formatDecimal(s.value, s.decimals) };
    } catch { /* left out */ }
    return { info, ok: true };
  }
}
