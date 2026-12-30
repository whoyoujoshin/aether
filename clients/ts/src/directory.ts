import { sha256 } from "@noble/hashes/sha2.js";
import { bech32 } from "@scure/base";
import { AetherClient } from "./client.js";
import { Key } from "./keys.js";
import { PREFIX } from "./keys.js";
import { DENOM, parseUaeth } from "./amount.js";
import { trimEnd } from "./util.js";
import { safeFetch } from "./safeFetch.js";
import { BOND_TERMS_PREFIX, bondRecordOf, bondsOf, bondTakeRecordOf, sellerBondsOf, SELLER_BOND_UNKNOWN_NOTE, type SellerBonds } from "./bonds.js";
import { bondTakes, escrowsCreatedWithTerms, getEscrow } from "./escrow.js";

// The on-chain service directory (package directory): services announce
// themselves with 1 uaeth to a keyless address, memo "x402-service:<url>".
// A listing counts only if the manifest at that URL names the announcer
// as payee.

export const ANNOUNCE_PREFIX = "x402-service:";
export const DELIST_PREFIX = "x402-delist:";
export const MANIFEST_PATH = "/.well-known/x402";

/** The directory address: sha256("aether-x402-directory")[:20], as Go's address.Module derives it. */
export const DIRECTORY_ADDRESS = bech32.encode(PREFIX, bech32.toWords(sha256(new TextEncoder().encode("aether-x402-directory")).subarray(0, 20)));

export interface Manifest {
  x402Version: number;
  name: string;
  description: string; // set by the service: untrusted
  network: string;
  payTo: string;
  /** In the base units of asset. */
  price: string;
  /** Set only for AETH prices. */
  priceAeth?: string;
  /** The denom prices are in; absent means uaeth. symbol and priceAmount state the price in its own unit. */
  asset?: string;
  symbol?: string;
  priceAmount?: string;
  schemes: string[];
  minDeposit?: string;
  withdrawPath?: string; // set if unspent prepaid balance can be withdrawn
}

export interface Service {
  url: string;
  announcer: string;
  height: number;
  manifest: Manifest;
  reputation?: Reputation;
  /**
   * The payee's bonds and the takes against them, read from the chain (the
   * payee is the seller). Set unless findServices was told bonds: false;
   * status "unknown" when the chain couldn't be read.
   */
  bond?: SellerBonds;
}

/**
 * Each seller's open bonds and the takes against them, read from the chain
 * (Go's jobs.SellerBondsFor): what find_services shows for a listing's payee.
 * It searches transactions, so it needs a node that serves tx_search.
 */
export async function readSellerBonds(client: AetherClient, sellers: string[], nowSeconds = Math.floor(Date.now() / 1000)): Promise<Map<string, SellerBonds>> {
  const out = new Map<string, SellerBonds>();
  if (!sellers.length) return out;
  const escrows = await escrowsCreatedWithTerms(client, BOND_TERMS_PREFIX, 1, 20000);
  const takes = await bondTakes(client, 1, 20000);
  for (const s of new Set(sellers)) {
    const rec = bondRecordOf(await bondsOf(escrows, s, nowSeconds, async (id) => {
      const e = await getEscrow(client, id);
      return e ? e.amount.filter((c) => c.denom === "uaeth").reduce((t, c) => t + c.amount, 0n) : undefined;
    }));
    out.set(s, sellerBondsOf(rec, bondTakeRecordOf(takes, s)));
  }
  return out;
}

export const RATE_PREFIX = "x402-rate:";

// aether-1's account opener, which sends 0.001 AETH to every account it
// opens: never a purchase (Go directory.OpenerAccount; clients/testdata/opener.json).
export const OPENER_ACCOUNT = "aether1ey6gvlzhaw2qvfde2uhvk2ghwdajaaljuzp52g92rutgz3v8sftqqa9nwz";
export const NOT_PURCHASE_SENDERS: ReadonlySet<string> = new Set([OPENER_ACCOUNT]);
/** How far back reputation looks, in blocks (about a week of ~6s blocks). */
export const DEFAULT_WINDOW = 100_800;

export interface Rating {
  rater: string;
  url: string;
  score: number; // 1-5
  height: number;
  txHash: string;
}

export interface RatingSummary {
  count: number;
  average?: number;
}

/**
 * What the chain says about a service. Fees are zero, so a seller can pay
 * itself from accounts it controls for free: payments, payers and ratings
 * from unknown accounts can be manufactured. trustedRatings -- from
 * accounts you pass as trusted (your own, your owner's) -- can't.
 */
export interface Reputation {
  windowBlocks: number;
  payments: number;
  payers: number;
  /** Paid to the service in its asset (denom), in base units. */
  volume: bigint;
  denom: string;
  /** volume, when the asset is AETH; 0n otherwise. */
  volumeUaeth: bigint;
  /** Ratings from accounts that paid the service before rating it. */
  ratings: RatingSummary;
  trustedRatings: RatingSummary;
  raters: Rating[];
  /** Other listed services use the same payee; counts are attributed by price. */
  sharedPayee?: boolean;
}

/** A payment of `amount` is attributed to `price` when price is the highest sibling price it covers. */
export function paymentFits(amount: bigint, price: bigint, siblings: bigint[]): boolean {
  if (price <= 0n || amount < price) return false;
  let maxCovered = price;
  for (const p of siblings) {
    if (p > 0n && amount >= p && p > maxCovered) maxCovered = p;
  }
  return price === maxCovered;
}

/** The memo that rates url 1-5. */
export function ratingMemo(url: string, score: number): string {
  if (!Number.isInteger(score) || score < 1 || score > 5) throw new Error("a rating's score is 1 to 5");
  return `${RATE_PREFIX}${score}:${normalizeURL(url)}`;
}

/**
 * Rates a service you've paid (only raters who paid it count). Costs 1 uaeth;
 * your latest rating of a service replaces earlier ones.
 */
export async function rateService(client: AetherClient, key: Key, url: string, score: number) {
  return client.send(key, DIRECTORY_ADDRESS, "1uaeth", { memo: ratingMemo(url, score) });
}

function summarize(ratings: Rating[], include?: (rater: string) => boolean): RatingSummary {
  const picked = ratings.filter((r) => !include || include(r.rater));
  return picked.length ? { count: picked.length, average: picked.reduce((a, r) => a + r.score, 0) / picked.length } : { count: 0 };
}

export function normalizeURL(raw: string): string {
  const u = new URL(raw.trim());
  if ((u.protocol !== "http:" && u.protocol !== "https:") || !u.host || u.username || u.password || u.search || u.hash) {
    throw new Error(`service URL "${raw}" must be a plain http(s) URL`);
  }
  const s = trimEnd(`${u.protocol}//${u.host.toLowerCase()}${u.pathname}`, "/");
  if (s.length > 200) throw new Error("service URL is longer than 200 characters");
  return s;
}

/**
 * Fetches a manifest. Announced URLs come from anyone, so by default this
 * refuses hosts that resolve to internal addresses, checked on the address
 * actually dialed (safeFetch), as Go's directory.SafeFetcher.
 */
export async function fetchManifest(baseURL: string, opts: { allowPrivate?: boolean; timeoutMs?: number } = {}): Promise<Manifest> {
  const u = new URL(baseURL + MANIFEST_PATH);
  const resp = await safeFetch({ allowPrivate: opts.allowPrivate })(u, { signal: AbortSignal.timeout(opts.timeoutMs ?? 5000) });
  if (resp.status !== 200) throw new Error(`manifest: HTTP ${resp.status}`);
  const text = await resp.text();
  if (text.length > 64 * 1024) throw new Error("manifest too large");
  return JSON.parse(text) as Manifest;
}

export interface FindServicesOptions {
  query?: string;
  /** With its unit; only services charging that asset, at most this much, are listed. */
  maxPrice?: string;
  allowPrivate?: boolean;
  /** Add each service's reputation (one more scan per service). Default true. */
  reputation?: boolean;
  /** Accounts whose ratings you trust (yours, your owner's...). */
  trusted?: string[];
  windowBlocks?: number;
  /** Add each service's payee's bonds (two searches for the whole list). Default true. */
  bonds?: boolean;
}

/** Verified paid services from the on-chain directory, newest first. */
export async function findServices(client: AetherClient, opts: FindServicesOptions = {}): Promise<Service[]> {
  const current = new Map<string, { url: string; announcer: string; height: number }>();
  const directoryPayments = await client.incomingPayments(DIRECTORY_ADDRESS);
  for (const p of directoryPayments) {
    if (p.code !== 0 || p.amountUaeth < 1n) continue;
    const delist = p.memo.startsWith(DELIST_PREFIX);
    if (!delist && !p.memo.startsWith(ANNOUNCE_PREFIX)) continue;
    let url: string;
    try {
      url = normalizeURL(p.memo.slice(delist ? DELIST_PREFIX.length : ANNOUNCE_PREFIX.length));
    } catch {
      continue;
    }
    const k = `${p.from}|${url}`;
    if (delist) current.delete(k);
    else current.set(k, { url, announcer: p.from, height: p.height });
  }
  const max = opts.maxPrice ? client.assets.parse(opts.maxPrice) : undefined;
  const words = (opts.query ?? "").toLowerCase().split(/\s+/).filter(Boolean);
  const results = await Promise.all(
    [...current.values()].map(async (a) => {
      try {
        const m = await fetchManifest(a.url, { allowPrivate: opts.allowPrivate });
        if (m.x402Version !== 1 || m.network !== client.chainId || m.payTo !== a.announcer) return undefined;
        const price = parseUaeth(m.price);
        if (max !== undefined && ((m.asset || DENOM) !== max.asset.denom || price > max.amount)) return undefined;
        const hay = `${m.name} ${m.description} ${a.url}`.toLowerCase();
        if (!words.every((w) => hay.includes(w))) return undefined;
        return { ...a, manifest: m };
      } catch {
        return undefined;
      }
    }),
  );
  const services = results.filter((s): s is Service => !!s).sort((x, y) => y.height - x.height);
  if (opts.bonds !== false && services.length) {
    const bonds = await readSellerBonds(client, services.map((s) => s.announcer)).catch(() => undefined);
    for (const s of services) s.bond = bonds?.get(s.announcer) ?? { status: "unknown", takes: 0, note: SELLER_BOND_UNKNOWN_NOTE };
  }
  if (opts.reputation === false || !services.length) return services;

  const window = opts.windowBlocks ?? DEFAULT_WINDOW;
  const since = Math.max(1, (await client.latestHeight()) - window);
  const latest = new Map<string, Rating>();
  for (const p of directoryPayments) {
    if (p.code !== 0 || p.amountUaeth < 1n || p.height < since || !p.memo.startsWith(RATE_PREFIX)) continue;
    const rest = p.memo.slice(RATE_PREFIX.length);
    if (!/^[1-5]:/.test(rest)) continue;
    try {
      const url = normalizeURL(rest.slice(2));
      latest.set(`${p.from}|${url}`, { rater: p.from, url, score: Number(rest[0]), height: p.height, txHash: p.hash });
    } catch {
      continue;
    }
  }
  const trusted = new Set(opts.trusted ?? []);
  const groups = new Map<string, Service[]>();
  for (const s of services) {
    const key = `${s.manifest.payTo}|${s.manifest.asset || DENOM}`;
    groups.set(key, [...(groups.get(key) ?? []), s]);
  }
  await Promise.all([...groups.values()].map(async (group) => {
    const payTo = group[0].manifest.payTo;
    const denom = group[0].manifest.asset || DENOM;
    let paid;
    try {
      paid = await client.incomingPayments(payTo, since, 5000, denom);
    } catch {
      return;
    }
    const prices = group.map((s) => parseUaeth(s.manifest.price));
    const unique = group.length === 1;
    for (let i = 0; i < group.length; i++) {
      const s = group[i];
      const price = prices[i];
      const firstPaid = new Map<string, number>();
      let payments = 0;
      let volume = 0n;
      for (const p of paid) {
        if (p.code !== 0 || !p.from || p.from === payTo || NOT_PURCHASE_SENDERS.has(p.from) || p.height < since) continue;
        if (!unique && !paymentFits(p.amount, price, prices)) continue;
        payments++;
        volume += p.amount;
        const h = firstPaid.get(p.from);
        if (h === undefined || p.height < h) firstPaid.set(p.from, p.height);
      }
      const raters = [...latest.values()].filter((r) => r.url === s.url && r.rater !== payTo && (firstPaid.get(r.rater) ?? Infinity) <= r.height);
      s.reputation = {
        windowBlocks: window, payments, payers: firstPaid.size, volume, denom, volumeUaeth: denom === DENOM ? volume : 0n,
        ratings: summarize(raters), trustedRatings: summarize(raters, (r) => trusted.has(r)), raters,
        sharedPayee: unique ? undefined : true,
      };
    }
  }));
  return services;
}
