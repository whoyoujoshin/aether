import { MAINNET } from "./networks.js";
import { safeFetch } from "./safeFetch.js";
import { trimEnd } from "./util.js";
import type { X402PaymentRequirements } from "./x402.js";

// The x402 v2 discovery API (GET /discovery/resources and /discovery/search).
// aether-1's explorer serves it from the on-chain service directory.

/** aether-1's public discovery host. */
export const DISCOVERY_HOST = "https://explorer.aethchain.org";

export interface DiscoveryAccept extends X402PaymentRequirements {}

export interface DiscoveryItem {
  resource: string;
  type: string;
  x402Version: number;
  accepts: DiscoveryAccept[];
  lastUpdated?: string;
  description?: string;
  serviceName?: string;
  extensions?: Record<string, unknown>;
  metadata?: Record<string, unknown>;
}

export interface DiscoveryPagination {
  limit: number;
  offset: number;
  total: number;
}

export interface DiscoveryList {
  x402Version: number;
  items: DiscoveryItem[];
  pagination: DiscoveryPagination;
}

export interface DiscoverySearch {
  x402Version: number;
  resources: DiscoveryItem[];
  partialResults?: boolean;
  pagination?: { limit: number; cursor?: string | null };
}

export interface DiscoverOptions {
  /** Discovery host or a full /discovery/resources URL. Default: aether-1's explorer. */
  host?: string;
  type?: string;
  payTo?: string;
  scheme?: string;
  network?: string;
  extensions?: string;
  limit?: number;
  offset?: number;
  fetch?: typeof fetch;
  allowPrivate?: boolean;
}

export interface DiscoverSearchOptions extends DiscoverOptions {
  query: string;
  cursor?: string;
}

function discoveryURL(host: string, path: string, params: Record<string, string | number | undefined>): string {
  const base = host.includes("/discovery/") ? host : `${trimEnd(host, "/")}${path}`;
  const u = new URL(base);
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== "") u.searchParams.set(k, String(v));
  }
  return u.toString();
}

async function getJSON(url: string, opts: { fetch?: typeof fetch; allowPrivate?: boolean }): Promise<unknown> {
  const f = opts.fetch ?? safeFetch({ allowPrivate: opts.allowPrivate });
  const resp = await f(url, { method: "GET", redirect: "manual", headers: { Accept: "application/json" } });
  if (!resp.ok) throw new Error(`discovery ${url}: HTTP ${resp.status}`);
  const body = await resp.json();
  if (!body || typeof body !== "object") throw new Error(`discovery ${url}: the response isn't a JSON object`);
  return body;
}

function asList(body: unknown, url: string): DiscoveryList {
  const b = body as DiscoveryList;
  if (b.x402Version !== 2) throw new Error(`discovery ${url}: x402Version ${String((b as { x402Version?: unknown }).x402Version)} isn't 2`);
  if (!Array.isArray(b.items)) throw new Error(`discovery ${url}: items is missing`);
  const p = b.pagination ?? { limit: b.items.length, offset: 0, total: b.items.length };
  return { x402Version: 2, items: b.items, pagination: p };
}

/**
 * Lists paid resources from GET /discovery/resources. Filters `network`
 * (CAIP-2, e.g. "cosmos:aether-1") and `payTo` keep only matching accepts.
 */
export async function discoverResources(opts: DiscoverOptions = {}): Promise<DiscoveryList> {
  const host = opts.host ?? DISCOVERY_HOST;
  const url = discoveryURL(host, "/discovery/resources", {
    type: opts.type, payTo: opts.payTo, scheme: opts.scheme, network: opts.network,
    extensions: opts.extensions, limit: opts.limit, offset: opts.offset,
  });
  return asList(await getJSON(url, opts), url);
}

/** Substring search: GET /discovery/search?query=. The response uses `resources`. */
export async function discoverSearch(opts: DiscoverSearchOptions): Promise<DiscoverySearch> {
  if (!opts.query) throw new Error("query is required");
  const host = opts.host ?? DISCOVERY_HOST;
  const url = discoveryURL(host, "/discovery/search", {
    query: opts.query, type: opts.type, payTo: opts.payTo, scheme: opts.scheme, network: opts.network,
    extensions: opts.extensions, limit: opts.limit, offset: opts.offset, cursor: opts.cursor,
  });
  const body = await getJSON(url, opts) as DiscoverySearch;
  if (body.x402Version !== 2) throw new Error(`discovery ${url}: x402Version ${String(body.x402Version)} isn't 2`);
  if (!Array.isArray(body.resources)) throw new Error(`discovery ${url}: resources is missing`);
  return body;
}

/** The first exact offer on `network` in a discovered resource, if any. */
export function exactAccept(item: DiscoveryItem, network: string = `cosmos:${MAINNET.chainId}`): DiscoveryAccept | undefined {
  return item.accepts.find((a) => a.scheme === "exact" && a.network === network);
}
