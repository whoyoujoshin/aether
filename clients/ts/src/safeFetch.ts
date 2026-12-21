// HTTP for URLs anyone can name (a model, a listing, a 402's resource).
//
// By default only public addresses are dialed: loopback, private,
// link-local (cloud metadata at 169.254.169.254 included), CGNAT,
// multicast and other internal addresses are refused. The check runs on the
// address actually connected to (a custom lookup on the connection), so DNS
// can't answer one address for a check and another for the connection.
// Proxy settings are ignored for the same reason, and redirects are never
// followed (a 3xx comes back as it is). allowPrivate is for local devnets
// and tests: it uses the runtime's own fetch, as before, still without
// following redirects. Matches Go's directory.SafeHTTPClient.

export const PRIVATE_ADDRESS = "PRIVATE_ADDRESS";

export class PrivateAddressError extends Error {
  readonly code = PRIVATE_ADDRESS;
  constructor(readonly host?: string) {
    super(`refusing to fetch from a private or internal address${host ? ` (${host})` : ""}`);
  }
}

function parseV4(s: string): number[] | undefined {
  const parts = s.split(".");
  if (parts.length !== 4) return undefined;
  const out = parts.map((p) => (/^\d{1,3}$/.test(p) ? Number(p) : NaN));
  return out.every((n) => n >= 0 && n <= 255) ? out : undefined;
}

/** An IPv6 address as 16 bytes (an embedded dotted quad allowed); undefined if it isn't one. */
function parseV6(s: string): number[] | undefined {
  let str = s.split("%")[0].toLowerCase();
  let tail: number[] = [];
  const lastColon = str.lastIndexOf(":");
  if (str.slice(lastColon + 1).includes(".")) {
    const v4 = parseV4(str.slice(lastColon + 1));
    if (!v4) return undefined;
    tail = v4;
    str = str.slice(0, lastColon + 1) + "0:0"; // placeholder groups, replaced below
  }
  const halves = str.split("::");
  if (halves.length > 2) return undefined;
  const groups = (h: string) => (h === "" ? [] : h.split(":"));
  const head = groups(halves[0]);
  const rest = halves.length === 2 ? groups(halves[1]) : [];
  const missing = 8 - head.length - rest.length;
  if (halves.length === 2 ? missing < 1 : missing !== 0) return undefined;
  const all = [...head, ...Array(halves.length === 2 ? missing : 0).fill("0"), ...rest];
  const bytes: number[] = [];
  for (const g of all) {
    if (!/^[0-9a-f]{1,4}$/.test(g)) return undefined;
    const v = parseInt(g, 16);
    bytes.push(v >> 8, v & 0xff);
  }
  if (tail.length) bytes.splice(12, 4, ...tail);
  return bytes;
}

function internalV4([a, b]: number[]): boolean {
  return a === 0 || a === 10 || a === 127 || (a === 100 && b >= 64 && b < 128) || (a === 169 && b === 254) ||
    (a === 172 && b >= 16 && b < 32) || (a === 192 && b === 168) || a >= 224;
}

/**
 * Whether ip is loopback, private, link-local, CGNAT, multicast, unspecified
 * or reserved; IPv4-mapped and NAT64 (64:ff9b::/96) IPv6 addresses are judged
 * by the IPv4 inside. Anything that isn't an IP address counts as internal.
 */
export function isInternalAddress(ip: string): boolean {
  const host = ip.replace(/^\[|\]$/g, "");
  const v4 = parseV4(host);
  if (v4) return internalV4(v4);
  const b = parseV6(host);
  if (!b) return true;
  const zero = (from: number, to: number) => b.slice(from, to).every((x) => x === 0);
  if (zero(0, 10) && b[10] === 0xff && b[11] === 0xff) return internalV4(b.slice(12)); // ::ffff:a.b.c.d
  if (b[0] === 0x00 && b[1] === 0x64 && b[2] === 0xff && b[3] === 0x9b && zero(4, 12)) return internalV4(b.slice(12)); // NAT64
  if (zero(0, 15) && (b[15] === 0 || b[15] === 1)) return true; // :: and ::1
  return (b[0] & 0xfe) === 0xfc || (b[0] === 0xfe && (b[1] & 0xc0) === 0x80) || b[0] === 0xff; // ULA, link-local, multicast
}

/** A URL safeFetch won't fetch: not http(s). */
export class UnsupportedUrlError extends TypeError {
  readonly code = "INVALID_ARGUMENT";
}

export interface SafeFetchOptions {
  /** Dial internal addresses too (local devnets and tests). */
  allowPrivate?: boolean;
  /** Inactivity timeout of a request, in milliseconds (default 30 s). */
  timeoutMs?: number;
  /** Replaces isInternalAddress as the check (tests); ignored with allowPrivate. */
  isInternal?: (address: string) => boolean;
}

type LookupCallback = (err: NodeJS.ErrnoException | null, address?: string | { address: string; family: number }[], family?: number) => void;

/**
 * A fetch for URLs anyone can name: only http(s), never follows a redirect,
 * and unless allowPrivate dials only public addresses (Node only: elsewhere,
 * pass allowPrivate or your own fetch). Throws PrivateAddressError for an
 * internal address.
 */
export function safeFetch(opts: SafeFetchOptions = {}): typeof fetch {
  if (opts.allowPrivate) {
    return (async (input: string | URL | Request, init?: RequestInit) => {
      checkScheme(urlOf(input));
      return fetch(input, { ...init, redirect: "manual" });
    }) as typeof fetch;
  }
  const isInternal = opts.isInternal ?? isInternalAddress;
  return ((input: string | URL | Request, init?: RequestInit) => publicFetch(input, init, opts.timeoutMs ?? 30_000, isInternal)) as typeof fetch;
}

function urlOf(input: string | URL | Request): URL {
  return new URL(typeof input === "string" ? input : input instanceof URL ? input.href : input.url);
}

function checkScheme(u: URL) {
  if (u.protocol !== "http:" && u.protocol !== "https:") throw new UnsupportedUrlError(`${u.href} is not an http(s) URL`);
}

async function publicFetch(
  input: string | URL | Request, init: RequestInit | undefined, timeoutMs: number, isInternal: (address: string) => boolean,
): Promise<Response> {
  if (input instanceof Request) throw new TypeError("safeFetch takes a URL and init, not a Request");
  const url = urlOf(input);
  checkScheme(url);
  const host = url.hostname.replace(/^\[|\]$/g, "");
  let mods: Awaited<ReturnType<typeof loadNode>>;
  try {
    mods = await loadNode();
  } catch {
    throw new PrivateAddressError(`${host}: this runtime can't check the address it dials; pass allowPrivate or your own fetch`);
  }
  const { http, https, dns, net, Readable } = mods;
  // An IP literal is never looked up, so it's checked here.
  if (net.isIP(host) && isInternal(host)) throw new PrivateAddressError(host);

  // Every name the connection resolves goes through this: only public
  // addresses are handed back, so only they can be dialed.
  const lookup = (hostname: string, options: { family?: number; all?: boolean; hints?: number } | number | LookupCallback, cb?: LookupCallback) => {
    if (typeof options === "function") [cb, options] = [options, {}];
    const o = typeof options === "number" ? { family: options } : options;
    dns.lookup(hostname, { all: true, family: o.family ?? 0, hints: o.hints }, (err, addrs) => {
      if (err) return cb!(err);
      const ok = addrs.filter((a) => !isInternal(a.address));
      if (!ok.length) return cb!(new PrivateAddressError(hostname) as unknown as NodeJS.ErrnoException);
      if (o.all) cb!(null, ok);
      else cb!(null, ok[0].address, ok[0].family);
    });
  };

  const headers: Record<string, string> = {};
  new Headers(init?.headers).forEach((v, k) => { headers[k] = v; });
  const body = await bodyBytes(init?.body);
  if (body) headers["content-length"] = String(body.length);
  const method = (init?.method ?? "GET").toUpperCase();
  const mod = url.protocol === "https:" ? https : http;

  return new Promise<Response>((resolve, reject) => {
    const req = mod.request(url, { method, headers, lookup: lookup as never, agent: false, signal: init?.signal ?? undefined }, (res) => {
      const status = res.statusCode ?? 0;
      const h = new Headers();
      for (let i = 0; i + 1 < res.rawHeaders.length; i += 2) h.append(res.rawHeaders[i], res.rawHeaders[i + 1]);
      const empty = method === "HEAD" || [101, 204, 205, 304].includes(status);
      if (empty) res.resume();
      try {
        resolve(new Response(empty ? null : (Readable.toWeb(res) as unknown as ReadableStream), { status, statusText: res.statusMessage, headers: h }));
      } catch (e) {
        res.destroy();
        reject(e);
      }
    });
    req.setTimeout(timeoutMs, () => req.destroy(new Error(`no answer from ${url.host} in ${timeoutMs} ms`)));
    req.on("error", reject);
    req.end(body);
  });
}

async function loadNode() {
  const [http, https, dns, net, stream] = await Promise.all([import("node:http"), import("node:https"), import("node:dns"), import("node:net"), import("node:stream")]);
  return { http, https, dns, net, Readable: stream.Readable };
}

async function bodyBytes(b: BodyInit | null | undefined): Promise<Uint8Array | undefined> {
  if (b === undefined || b === null) return undefined;
  if (typeof b === "string") return new TextEncoder().encode(b);
  if (b instanceof Uint8Array) return b;
  if (b instanceof ArrayBuffer) return new Uint8Array(b);
  if (ArrayBuffer.isView(b)) return new Uint8Array(b.buffer, b.byteOffset, b.byteLength);
  return new Uint8Array(await new Response(b).arrayBuffer());
}
