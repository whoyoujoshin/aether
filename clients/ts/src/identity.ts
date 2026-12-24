/**
 * Identity proofs (docs/AGENT-PROFILE.md, "Proving who you are"), as
 * Go's package identity makes and checks them: an agent signs a short
 * statement with its account's ML-DSA-44 key, and a verifier checks the
 * signature, that the chain says that key signs for the account, the
 * audience, the nonce and the age. Nothing goes on chain. Tested against
 * clients/testdata/identity.json.
 */
import { ml_dsa44 } from "@noble/post-quantum/ml-dsa.js";
import { base64urlnopad, bech32 } from "@scure/base";
import { PUBKEY_BYTES, type Key } from "./keys.js";
import { signsFor } from "./rotation.js";

export const IDENTITY_DOMAIN = "aether-identity/v1";
export const IDENTITY_TOKEN_PREFIX = "aid1.";
export const IDENTITY_MAX_FIELD = 128;
export const IDENTITY_MIN_NONCE = 8;
export const IDENTITY_MAX_AGE_SECONDS = 600;
export const IDENTITY_CLOCK_SKEW_SECONDS = 120;
const SIGNATURE_BYTES = 2420;

export interface IdentityStatement { account: string; audience: string; nonce: string; issued: number }

/** The exact text signed. */
export function statementText(s: IdentityStatement): string {
  return `${IDENTITY_DOMAIN}\naccount: ${s.account}\naudience: ${s.audience}\nnonce: ${s.nonce}\nissued: ${s.issued}\n`;
}

/** Why v can't be an audience or nonce, or undefined. */
export function checkIdentityField(name: string, v: string): string | undefined {
  if (v.length > IDENTITY_MAX_FIELD) return `${name} is at most ${IDENTITY_MAX_FIELD} characters`;
  for (let i = 0; i < v.length; i++) {
    const c = v.charCodeAt(i);
    if (c < 0x20 || c > 0x7e) return `${name} may hold only printable ASCII characters`;
  }
  if (v.trim() !== v) return `${name} may not start or end with a space`;
  return undefined;
}

function isLowerAetherAddress(a: string): boolean {
  if (a !== a.toLowerCase()) return false;
  try {
    return bech32.decode(a as `${string}1${string}`, 200).prefix === "aether";
  } catch {
    return false;
  }
}

function checkStatement(s: IdentityStatement): string | undefined {
  if (!isLowerAetherAddress(s.account)) return "account is not an Aether address";
  const f = checkIdentityField("audience", s.audience) ?? checkIdentityField("nonce", s.nonce);
  if (f) return f;
  if (!s.nonce) return "nonce is required: ask the verifier for one";
  if (!(s.issued > 0)) return "issued is required";
  return undefined;
}

/** Reads statementText back; throws why it isn't one. */
export function parseStatement(text: string): IdentityStatement {
  const lines = text.split("\n");
  if (lines.length !== 6 || lines[0] !== IDENTITY_DOMAIN || lines[5] !== "") throw new Error("not an aether-identity/v1 statement");
  const keys = ["account: ", "audience: ", "nonce: "];
  const vals: string[] = [];
  keys.forEach((k, i) => {
    if (!lines[i + 1].startsWith(k)) throw new Error(`line ${i + 2} is not "${k.trim()}"`);
    vals.push(lines[i + 1].slice(k.length));
  });
  const issued = lines[4].startsWith("issued: ") ? lines[4].slice(8) : "";
  if (!/^-?(0|[1-9][0-9]*)$/.test(issued)) throw new Error('line 5 is not "issued: <unix seconds>"');
  const s = { account: vals[0], audience: vals[1], nonce: vals[2], issued: Number(issued) };
  const bad = checkStatement(s);
  if (bad) throw new Error(bad);
  return s;
}

export interface IdentityProof { statement: IdentityStatement; publicKey: Uint8Array; signature: Uint8Array }

const utf8 = new TextEncoder();

/** p as one string: aid1.<statement>.<public key>.<signature>. */
export function proofToken(p: IdentityProof): string {
  return IDENTITY_TOKEN_PREFIX + [utf8.encode(statementText(p.statement)), p.publicKey, p.signature].map((b) => base64urlnopad.encode(b)).join(".");
}

/** Reads a token (its form only; verifyIdentity checks the rest). Throws why it isn't one. */
export function parseProof(token: string): IdentityProof {
  const t = token.trim();
  if (!t.startsWith(IDENTITY_TOKEN_PREFIX)) throw new Error(`a proof starts ${IDENTITY_TOKEN_PREFIX}`);
  const parts = t.slice(IDENTITY_TOKEN_PREFIX.length).split(".");
  if (parts.length !== 3) throw new Error("a proof is aid1.<statement>.<public key>.<signature>");
  const raw = parts.map((p, i) => {
    try {
      return base64urlnopad.decode(p);
    } catch {
      throw new Error(`part ${i + 1} is not base64url`);
    }
  });
  const statement = parseStatement(new TextDecoder("utf-8", { fatal: true }).decode(raw[0]));
  if (raw[1].length !== PUBKEY_BYTES) throw new Error("the public key is not an ML-DSA-44 key");
  if (raw[2].length !== SIGNATURE_BYTES) throw new Error("the signature is not an ML-DSA-44 signature");
  return { statement, publicKey: raw[1], signature: raw[2] };
}

/** Makes a proof for key's account, over the verifier's audience and nonce. */
export function proveIdentity(key: Key, audience: string, nonce: string, nowSeconds = Math.floor(Date.now() / 1000)): string {
  const statement = { account: key.address, audience, nonce, issued: nowSeconds };
  const bad = checkStatement(statement);
  if (bad) throw new Error(bad);
  return proofToken({ statement, publicKey: key.publicKey, signature: key.sign(utf8.encode(statementText(statement)), { deterministic: true }) });
}

export interface IdentityExpect {
  audience?: string; // "" or undefined: any
  nonce?: string; // "" or undefined: any (never for a sign-in)
  maxAgeSeconds?: number;
  nowSeconds?: number;
}

export interface IdentityResult {
  valid: boolean;
  account?: string;
  audience: string;
  nonce?: string;
  issued?: string; // RFC 3339
  problems?: string[];
}

/** Go's time.Duration text for whole seconds ("10m0s", "1h0m0s"). */
function goDuration(sec: number): string {
  const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
  return h ? `${h}h${m}m${s}s` : m ? `${m}m${s}s` : `${s}s`;
}

/**
 * Checks token against want and the key the chain stores on the account
 * (storedKey: AetherClient.accountPubKey; undefined: none stored). A
 * failed lookup should throw: nothing is known then.
 */
export async function verifyIdentity(token: string, want: IdentityExpect, storedKey: (account: string) => Promise<Uint8Array | undefined>): Promise<IdentityResult> {
  let p: IdentityProof;
  try {
    p = parseProof(token);
  } catch (e) {
    return { valid: false, audience: "", problems: [(e as Error).message] };
  }
  const s = p.statement;
  const r: IdentityResult = { valid: false, account: s.account, audience: s.audience, nonce: s.nonce, issued: new Date(s.issued * 1000).toISOString().replace(".000Z", "Z") };
  const problems: string[] = [];
  const now = want.nowSeconds ?? Math.floor(Date.now() / 1000);
  const maxAge = want.maxAgeSeconds && want.maxAgeSeconds > 0 ? want.maxAgeSeconds : IDENTITY_MAX_AGE_SECONDS;
  if (s.issued > now + IDENTITY_CLOCK_SKEW_SECONDS) problems.push("it was made in the future: check the agent's clock");
  else if (s.issued < now - maxAge) problems.push(`it is older than ${goDuration(maxAge)}: ask for a fresh one`);
  if (want.audience && s.audience !== want.audience) problems.push(`it was made for ${JSON.stringify(s.audience)}, not ${JSON.stringify(want.audience)}`);
  if (want.nonce && s.nonce !== want.nonce) problems.push("it signs a different nonce: it was made for another request");
  else if (!want.nonce && s.nonce.length < IDENTITY_MIN_NONCE) problems.push(`its nonce is under ${IDENTITY_MIN_NONCE} characters`);
  if (!ml_dsa44.verify(p.signature, utf8.encode(statementText(s)), p.publicKey)) {
    problems.push("the signature doesn't match the statement");
    return { ...r, problems };
  }
  if (!signsFor(s.account, p.publicKey, await storedKey(s.account))) {
    problems.push(`the key that signed doesn't sign for ${s.account} (a retired key after a rotation, or another account's)`);
  }
  return problems.length ? { ...r, problems } : { ...r, valid: true };
}
