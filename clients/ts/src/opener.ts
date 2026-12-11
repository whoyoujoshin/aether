import { sha256 } from "@noble/hashes/sha2.js";

// The account opener (cmd/faucet --opener; package opener in Go): it sends
// a new address 0.001 AETH once, only while the chain has no account for
// it, so the address's first mining find can land. Asking takes a small
// proof of work: a nonce whose sha256("<challenge>:<nonce>") starts with
// the challenge's number of zero bits. Shared vectors:
// clients/testdata/opener.json.

export interface OpenerReply {
  success: boolean;
  /** "account_exists" when the chain already has the account (counted as a success), "pending", or a refusal's code. */
  code: string;
  message: string;
  txHash: string;
  retryAfterSeconds: number;
}

/** Leading zero bits of b. */
export function zeroBits(b: Uint8Array): number {
  let n = 0;
  for (const x of b) {
    if (x !== 0) return n + Math.clz32(x) - 24;
    n += 8;
  }
  return n;
}

/** The first nonce (counting from 0) whose sha256("challenge:nonce") has at least bits leading zero bits. */
export function solveChallenge(challenge: string, bits: number, signal?: AbortSignal): string {
  const enc = new TextEncoder();
  for (let n = 0; ; n++) {
    if (n % 65536 === 0 && signal?.aborted) throw new Error("gave up on the account opener's challenge");
    if (zeroBits(sha256(enc.encode(`${challenge}:${n}`))) >= bits) return String(n);
  }
}

/** An opener refused (a reason in reply.code and reply.message, maybe retryAfterSeconds). */
export class OpenerRefused extends Error {
  constructor(readonly reply: OpenerReply) {
    super(`the account opener didn't open it: ${reply.message || "it refused"}${reply.retryAfterSeconds ? ` (try again in ${reply.retryAfterSeconds}s)` : ""}`);
  }
}

/**
 * Asks the opener at requestUrl (ending in /request) to open address:
 * fetches its challenge, solves it, and sends the request. An address the
 * chain already has comes back as success with code "account_exists".
 */
export async function askOpener(requestUrl: string, address: string, opts: { fetch?: typeof fetch; signal?: AbortSignal } = {}): Promise<OpenerReply> {
  const f = opts.fetch ?? fetch;
  if (!requestUrl.endsWith("/request")) throw new Error(`the opener's URL ${requestUrl} doesn't end in /request`);
  const base = requestUrl.slice(0, -"/request".length);
  const chResp = await f(`${base}/challenge?address=${encodeURIComponent(address)}`, { signal: opts.signal });
  if (!chResp.ok) throw new Error(`the account opener didn't give a challenge: HTTP ${chResp.status}`);
  const ch = (await chResp.json()) as { challenge?: string; bits?: number };
  if (!ch.challenge || typeof ch.bits !== "number" || ch.bits < 0 || ch.bits > 32) throw new Error("the account opener gave an unusable challenge");
  const nonce = solveChallenge(ch.challenge, ch.bits, opts.signal);
  const resp = await f(requestUrl, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ address, pow: { challenge: ch.challenge, nonce } }),
    signal: opts.signal,
  });
  let raw: Record<string, unknown> = {};
  try {
    raw = (await resp.json()) as Record<string, unknown>;
  } catch {
    if (!resp.ok) throw new Error(`couldn't reach the account opener: HTTP ${resp.status}`);
  }
  const reply: OpenerReply = {
    success: raw.success === true,
    code: typeof raw.code === "string" ? raw.code : "",
    message: typeof raw.message === "string" ? raw.message : "",
    txHash: typeof raw.tx_hash === "string" ? raw.tx_hash : "",
    retryAfterSeconds: typeof raw.retry_after_seconds === "number" ? raw.retry_after_seconds : 0,
  };
  if (reply.success || reply.code === "pending") return reply;
  if (reply.code === "account_exists") return { ...reply, success: true };
  throw new OpenerRefused(reply);
}
