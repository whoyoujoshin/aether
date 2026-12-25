// CometBFT v0.38 headers, commits and validator sets, and the light
// client's verification of one against another (docs/LIGHT-CLIENT.md):
// the hashes and signing bytes are computed here from the fields, so
// nothing a node says about its own blocks is taken on trust. The rules
// follow CometBFT's light/verifier.go and types/validation.go; shared
// vectors in clients/testdata/lightclient.json hold both to the Go code.

import { sha256 } from "@noble/hashes/sha2.js";
import { ed25519 } from "@noble/curves/ed25519.js";
import { base64 } from "@scure/base";

/**
 * Why a header, a commit or a proof was refused. code is stable (the
 * vectors name it); the message says more.
 */
export class LightClientError extends Error {
  constructor(readonly code: string, message: string) {
    super(`${code}: ${message}`);
    this.name = "LightClientError";
  }
}

const fail = (code: string, message: string): never => {
  throw new LightClientError(code, message);
};

/** A time as CometBFT keeps it: nanoseconds since the Unix epoch. */
export type Nanos = bigint;

export interface BlockId {
  hash: Uint8Array;
  partsTotal: number;
  partsHash: Uint8Array;
}

export interface Header {
  versionBlock: bigint;
  versionApp: bigint;
  chainId: string;
  height: number;
  time: Nanos;
  lastBlockId: BlockId;
  lastCommitHash: Uint8Array;
  dataHash: Uint8Array;
  validatorsHash: Uint8Array;
  nextValidatorsHash: Uint8Array;
  consensusHash: Uint8Array;
  /** The state root after the block before this one: what state proofs at height-1 are checked against. */
  appHash: Uint8Array;
  lastResultsHash: Uint8Array;
  evidenceHash: Uint8Array;
  proposerAddress: Uint8Array;
}

export const FLAG_ABSENT = 1;
/** A precommit for the block: the only kind that counts. */
export const FLAG_COMMIT = 2;
/** A precommit for nil: signed, and never counted. */
export const FLAG_NIL = 3;

/** Go's zero time (0001-01-01T00:00:00Z): what an absent commit entry carries as its time. */
export const ZERO_TIME: Nanos = -62135596800n * 1_000_000_000n;
/** The largest signature CometBFT v0.38.27 lets a commit entry carry (that of its largest key type); ed25519's are 64 bytes. */
export const MAX_SIGNATURE_SIZE = 3309;

export interface CommitSig {
  flag: number;
  /** Empty in an absent entry. */
  validatorAddress: Uint8Array;
  /** ZERO_TIME in an absent entry. */
  timestamp: Nanos;
  /** Empty in an absent entry. */
  signature: Uint8Array;
}

export interface Commit {
  height: number;
  round: number;
  blockId: BlockId;
  signatures: CommitSig[];
}

export interface Validator {
  address: Uint8Array;
  /** ed25519: Aether's consensus keys are not post-quantum. */
  pubKey: Uint8Array;
  votingPower: bigint;
}

/** A header, the commit that signs it, and the validator set of its height. */
export interface LightBlock {
  header: Header;
  commit: Commit;
  validators: Validator[];
}

// ---- bytes

const utf8 = new TextEncoder();

export function concatBytes(...parts: Uint8Array[]): Uint8Array {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let o = 0;
  for (const p of parts) {
    out.set(p, o);
    o += p.length;
  }
  return out;
}

export function equalBytes(a: Uint8Array, b: Uint8Array): boolean {
  if (a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) diff |= a[i] ^ b[i];
  return diff === 0;
}

/** -1, 0 or 1: byte order, a shorter prefix first (Go's bytes.Compare). */
export function compareBytes(a: Uint8Array, b: Uint8Array): number {
  const n = Math.min(a.length, b.length);
  for (let i = 0; i < n; i++) if (a[i] !== b[i]) return a[i] < b[i] ? -1 : 1;
  return a.length === b.length ? 0 : a.length < b.length ? -1 : 1;
}

export function toHex(b: Uint8Array): string {
  let s = "";
  for (const x of b) s += x.toString(16).padStart(2, "0");
  return s.toUpperCase();
}

export function fromHex(s: string): Uint8Array {
  if (typeof s !== "string" || s.length % 2 !== 0 || !/^[0-9a-fA-F]*$/.test(s)) fail("malformed", "not hex");
  const out = new Uint8Array(s.length / 2);
  for (let i = 0; i < out.length; i++) out[i] = parseInt(s.slice(2 * i, 2 * i + 2), 16);
  return out;
}

// ---- protobuf, as gogoproto writes these messages (zero values left out)

function varint(v: bigint): Uint8Array {
  const out: number[] = [];
  let n = BigInt.asUintN(64, v);
  while (n >= 0x80n) {
    out.push(Number((n & 0x7fn) | 0x80n));
    n >>= 7n;
  }
  out.push(Number(n));
  return Uint8Array.from(out);
}

const tag = (field: number, wire: number): Uint8Array => varint(BigInt((field << 3) | wire));
const fVarint = (field: number, v: bigint | number): Uint8Array => (BigInt(v) === 0n ? new Uint8Array() : concatBytes(tag(field, 0), varint(BigInt(v))));
const fBytes = (field: number, b: Uint8Array): Uint8Array => (b.length === 0 ? new Uint8Array() : concatBytes(tag(field, 2), varint(BigInt(b.length)), b));
/** An embedded message that is always written, even when empty. */
const fMessage = (field: number, b: Uint8Array): Uint8Array => concatBytes(tag(field, 2), varint(BigInt(b.length)), b);
function fSfixed64(field: number, v: number): Uint8Array {
  if (v === 0) return new Uint8Array();
  const out = new Uint8Array(8);
  new DataView(out.buffer).setBigInt64(0, BigInt(v), true);
  return concatBytes(tag(field, 1), out);
}

const timestampProto = (t: Nanos): Uint8Array => {
  // Go's floor division: nanos are never negative.
  let seconds = t / 1_000_000_000n;
  let nanos = t % 1_000_000_000n;
  if (nanos < 0n) {
    nanos += 1_000_000_000n;
    seconds -= 1n;
  }
  return concatBytes(fVarint(1, seconds), fVarint(2, nanos));
};

const partSetProto = (id: BlockId): Uint8Array => concatBytes(fVarint(1, id.partsTotal), fBytes(2, id.partsHash));
const blockIdProto = (id: BlockId): Uint8Array => concatBytes(fBytes(1, id.hash), fMessage(2, partSetProto(id)));

// ---- Merkle trees (RFC 6962, as CometBFT's crypto/merkle)

const EMPTY_HASH = sha256(new Uint8Array());
const leafHash = (leaf: Uint8Array): Uint8Array => sha256(concatBytes(Uint8Array.of(0), leaf));
const innerHash = (l: Uint8Array, r: Uint8Array): Uint8Array => sha256(concatBytes(Uint8Array.of(1), l, r));

export function merkleRoot(leaves: Uint8Array[]): Uint8Array {
  if (leaves.length === 0) return EMPTY_HASH;
  if (leaves.length === 1) return leafHash(leaves[0]);
  let split = 1;
  while (split * 2 < leaves.length) split *= 2;
  return innerHash(merkleRoot(leaves.slice(0, split)), merkleRoot(leaves.slice(split)));
}

/** A header's hash: what a commit signs, and what the next header names as last_block_id. */
export function headerHash(h: Header): Uint8Array {
  const wrapped = (b: Uint8Array): Uint8Array => fBytes(1, b); // gogotypes BytesValue / StringValue; empty stays empty
  return merkleRoot([
    concatBytes(fVarint(1, h.versionBlock), fVarint(2, h.versionApp)),
    wrapped(utf8.encode(h.chainId)),
    fVarint(1, h.height),
    timestampProto(h.time),
    blockIdProto(h.lastBlockId),
    wrapped(h.lastCommitHash),
    wrapped(h.dataHash),
    wrapped(h.validatorsHash),
    wrapped(h.nextValidatorsHash),
    wrapped(h.consensusHash),
    wrapped(h.appHash),
    wrapped(h.lastResultsHash),
    wrapped(h.evidenceHash),
    wrapped(h.proposerAddress),
  ]);
}

/** A validator set's hash: what a header names as validators_hash. Keys and powers, in the set's order. */
export function validatorsHash(vals: Validator[]): Uint8Array {
  return merkleRoot(vals.map((v) => concatBytes(fMessage(1, fBytes(1, v.pubKey)), fVarint(2, v.votingPower))));
}

export const totalPower = (vals: Validator[]): bigint => vals.reduce((s, v) => s + v.votingPower, 0n);

/** What signature idx of a commit signs: the canonical precommit, length-prefixed. */
export function voteSignBytes(chainId: string, commit: Commit, idx: number): Uint8Array {
  const sig = commit.signatures[idx];
  const body = concatBytes(
    fVarint(1, 2), // a precommit
    fSfixed64(2, commit.height),
    fSfixed64(3, commit.round),
    sig.flag === FLAG_COMMIT ? fMessage(4, blockIdProto(commit.blockId)) : new Uint8Array(), // nil votes name no block
    fMessage(5, timestampProto(sig.timestamp)),
    fBytes(6, utf8.encode(chainId)),
  );
  return concatBytes(varint(BigInt(body.length)), body);
}

/** An ed25519 signature check as CometBFT makes it (ZIP-215): false for anything that isn't a valid signature. */
export function verifySignature(pubKey: Uint8Array, message: Uint8Array, signature: Uint8Array): boolean {
  if (signature.length !== 64 || pubKey.length !== 32) return false;
  try {
    // ZIP-215 rules, as CometBFT verifies.
    return ed25519.verify(signature, message, pubKey, { zip215: true });
  } catch {
    return false;
  }
}

// ---- reading a node's JSON

type Json = Record<string, unknown>;

function obj(v: unknown, what: string): Json {
  if (typeof v !== "object" || v === null || Array.isArray(v)) fail("malformed", `${what} is not an object`);
  return v as Json;
}

function int(v: unknown, what: string): number {
  const s = typeof v === "number" ? String(v) : v;
  if (typeof s !== "string" || !/^-?[0-9]{1,16}$/.test(s)) fail("malformed", `${what} is not an integer`);
  const n = Number(s);
  if (!Number.isSafeInteger(n)) fail("malformed", `${what} is out of range`);
  return n;
}

function big(v: unknown, what: string): bigint {
  const s = typeof v === "number" ? String(v) : v;
  if (typeof s !== "string" || !/^-?[0-9]{1,19}$/.test(s)) fail("malformed", `${what} is not an integer`);
  return BigInt(s as string);
}

/** Any length: the commit's own checks judge it, after the trusting period, as CometBFT's do. */
const ANY_SIZE = Array.from({ length: 65 }, (_, n) => n);

function hexField(v: unknown, what: string, sizes: number[]): Uint8Array {
  if (typeof v !== "string") fail("malformed", `${what} is not hex`);
  const b = fromHex(v as string);
  if (!sizes.includes(b.length)) fail("malformed", `${what} is ${b.length} bytes`);
  return b;
}

function b64Field(v: unknown, what: string): Uint8Array {
  if (typeof v !== "string") fail("malformed", `${what} is not base64`);
  try {
    return base64.decode(v as string);
  } catch {
    return fail("malformed", `${what} is not base64`);
  }
}

/** Days from 1970-01-01 to a civil date (proleptic Gregorian), for any year. */
function daysFromCivil(y: number, m: number, d: number): number {
  y -= m <= 2 ? 1 : 0;
  const era = Math.floor(y / 400);
  const yoe = y - era * 400;
  const doy = Math.floor((153 * (m + (m > 2 ? -3 : 9)) + 2) / 5) + d - 1;
  const doe = yoe * 365 + Math.floor(yoe / 4) - Math.floor(yoe / 100) + doy;
  return era * 146097 + doe - 719468;
}

/** An RFC 3339 UTC time with up to nine decimals, as CometBFT writes it. */
export function parseTime(v: unknown, what = "time"): Nanos {
  const m = typeof v === "string" ? /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?Z$/.exec(v) : null;
  if (!m) return fail("malformed", `${what} is not a UTC time`);
  const [y, mo, d, h, mi, s] = m.slice(1, 7).map(Number);
  if (mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || s > 60) fail("malformed", `${what} is not a UTC time`);
  const seconds = BigInt(daysFromCivil(y, mo, d)) * 86400n + BigInt(h * 3600 + mi * 60 + s);
  return seconds * 1_000_000_000n + BigInt((m[7] ?? "").padEnd(9, "0"));
}

function parseBlockId(v: unknown, what: string): BlockId {
  const o = obj(v, what);
  const parts = obj(o.parts, `${what}.parts`);
  const partsTotal = int(parts.total, `${what}.parts.total`);
  if (partsTotal < 0 || partsTotal > 0xffffffff) fail("malformed", `${what}.parts.total is out of range`);
  return { hash: hexField(o.hash, `${what}.hash`, [0, 32]), partsTotal, partsHash: hexField(parts.hash, `${what}.parts.hash`, [0, 32]) };
}

function parseHeader(v: unknown): Header {
  const o = obj(v, "header");
  const version = obj(o.version, "header.version");
  if (typeof o.chain_id !== "string") fail("malformed", "header.chain_id is not a string");
  const hash = (name: string): Uint8Array => hexField(o[name], `header.${name}`, [0, 32]);
  return {
    versionBlock: big(version.block ?? "0", "header.version.block"),
    versionApp: big(version.app ?? "0", "header.version.app"),
    chainId: o.chain_id as string,
    height: int(o.height, "header.height"),
    time: parseTime(o.time, "header.time"),
    lastBlockId: parseBlockId(o.last_block_id, "header.last_block_id"),
    lastCommitHash: hash("last_commit_hash"),
    dataHash: hash("data_hash"),
    validatorsHash: hash("validators_hash"),
    nextValidatorsHash: hash("next_validators_hash"),
    consensusHash: hash("consensus_hash"),
    appHash: hexField(o.app_hash, "header.app_hash", [0, 32]),
    lastResultsHash: hash("last_results_hash"),
    evidenceHash: hash("evidence_hash"),
    proposerAddress: hexField(o.proposer_address, "header.proposer_address", [20]),
  };
}

function parseCommit(v: unknown): Commit {
  const o = obj(v, "commit");
  if (!Array.isArray(o.signatures)) fail("malformed", "commit.signatures is not a list");
  const signatures = (o.signatures as unknown[]).map((raw, i): CommitSig => {
    const s = obj(raw, `commit.signatures[${i}]`);
    const flag = int(s.block_id_flag, `commit.signatures[${i}].block_id_flag`);
    if (flag !== FLAG_ABSENT && flag !== FLAG_COMMIT && flag !== FLAG_NIL) fail("malformed", `commit.signatures[${i}] has an unknown flag ${flag}`);
    // Every entry is read whole, whatever its flag: what an absent entry
    // may not carry, and what a vote must, is validateLightBlock's to say.
    const missing = (v: unknown): boolean => v === undefined || v === null || v === "";
    return {
      flag,
      validatorAddress: missing(s.validator_address) ? new Uint8Array() : hexField(s.validator_address, `commit.signatures[${i}].validator_address`, ANY_SIZE),
      timestamp: missing(s.timestamp) ? ZERO_TIME : parseTime(s.timestamp, `commit.signatures[${i}].timestamp`),
      signature: missing(s.signature) ? new Uint8Array() : b64Field(s.signature, `commit.signatures[${i}].signature`),
    };
  });
  const height = int(o.height, "commit.height");
  const round = int(o.round, "commit.round");
  if (height < 0 || round < 0 || round > 0x7fffffff) fail("malformed", "commit height or round is out of range");
  return { height, round, blockId: parseBlockId(o.block_id, "commit.block_id"), signatures };
}

/** The validators in one page of a node's /validators result. */
export function parseValidators(result: unknown): { validators: Validator[]; total: number; height: number } {
  const o = obj(result, "validators result");
  if (!Array.isArray(o.validators)) fail("malformed", "validators is not a list");
  const validators = (o.validators as unknown[]).map((raw, i): Validator => {
    const v = obj(raw, `validators[${i}]`);
    const key = obj(v.pub_key, `validators[${i}].pub_key`);
    if (key.type !== "tendermint/PubKeyEd25519") fail("unsupported_key", `validators[${i}] has a ${String(key.type)} key: only ed25519 consensus keys are supported`);
    const pubKey = b64Field(key.value, `validators[${i}].pub_key.value`);
    if (pubKey.length !== 32) fail("malformed", `validators[${i}] key is ${pubKey.length} bytes`);
    const address = hexField(v.address, `validators[${i}].address`, [20]);
    // An address is the first 20 bytes of the key's hash: commits name validators by it.
    if (!equalBytes(address, sha256(pubKey).subarray(0, 20))) fail("malformed", `validators[${i}] address doesn't belong to its key`);
    const votingPower = big(v.voting_power, `validators[${i}].voting_power`);
    if (votingPower < 0n) fail("malformed", `validators[${i}] has negative power`);
    return { address, pubKey, votingPower };
  });
  return { validators, total: int(o.total ?? String(validators.length), "validators total"), height: int(o.block_height, "validators block_height") };
}

/**
 * A light block from a node's /commit result and its /validators result(s)
 * for the same height (more than one when the set spans pages).
 */
export function parseLightBlock(commitResult: unknown, ...validatorsResults: unknown[]): LightBlock {
  const signed = obj(obj(commitResult, "commit result").signed_header, "signed_header");
  const header = parseHeader(signed.header);
  const commit = parseCommit(signed.commit);
  const validators: Validator[] = [];
  for (const r of validatorsResults) {
    const page = parseValidators(r);
    if (page.height !== header.height) fail("wrong_height", `asked for the validators at ${header.height}, got those at ${page.height}`);
    validators.push(...page.validators);
  }
  return { header, commit, validators };
}

// ---- verification

export interface VerifyOptions {
  /** How long a header is trusted after its time, in seconds. */
  trustingPeriodSeconds: number;
  /** The current time, in Unix seconds. */
  now: number;
  /** How far ahead of now a header's time may be, in seconds. */
  maxClockDriftSeconds: number;
}

/** Seconds (with a fraction, as a clock gives them) in nanoseconds, rounded down. */
function seconds(n: number): Nanos {
  if (!Number.isFinite(n)) fail("malformed", "a time or period is not a number");
  const whole = Math.floor(n);
  return BigInt(whole) * 1_000_000_000n + BigInt(Math.floor((n - whole) * 1e9));
}

/** Whether a header's trust has run out: its time plus the trusting period isn't after now. */
export function headerExpired(h: Header, trustingPeriodSeconds: number, now: number): boolean {
  return h.time + seconds(trustingPeriodSeconds) <= seconds(now);
}

/**
 * That a light block is sound in itself and belongs to chainId: the
 * commit is for this header, by its hash, and the validators are the
 * ones the header names. Says nothing yet about who signed.
 */
export function validateLightBlock(chainId: string, b: LightBlock): void {
  const h = b.header;
  if (h.versionBlock !== 11n) fail("malformed", `block protocol ${h.versionBlock}, want 11`);
  if (h.chainId.length > 50) fail("malformed", "chain ID is too long");
  if (h.height <= 0) fail("malformed", "header height is not positive");
  if (b.commit.signatures.length === 0) fail("invalid_commit", "the commit has no signatures");
  if (b.commit.blockId.hash.length !== 32 || b.commit.blockId.partsHash.length !== 32) fail("invalid_commit", "the commit names no block");
  // CometBFT's CommitSig.ValidateBasic, for every entry, read or not: an
  // absent one is empty; a vote names its 20-byte validator and carries a
  // signature no longer than the largest CometBFT knows.
  for (const [i, s] of b.commit.signatures.entries()) {
    if (s.flag === FLAG_ABSENT) {
      if (s.validatorAddress.length !== 0 || s.signature.length !== 0 || s.timestamp !== ZERO_TIME) fail("invalid_commit", `commit entry ${i} is marked absent but is not empty`);
    } else if (s.flag !== FLAG_COMMIT && s.flag !== FLAG_NIL) {
      fail("invalid_commit", `commit entry ${i} has an unknown flag ${s.flag}`);
    } else {
      if (s.validatorAddress.length !== 20) fail("invalid_commit", `commit entry ${i} names no validator`);
      if (s.signature.length === 0 || s.signature.length > MAX_SIGNATURE_SIZE) fail("invalid_commit", `signature ${i} is ${s.signature.length} bytes`);
    }
  }
  if (h.chainId !== chainId) fail("chain_id_mismatch", `header is for chain ${h.chainId}, not ${chainId}`);
  if (b.commit.height !== h.height) fail("invalid_commit", `the commit is for height ${b.commit.height}, the header for ${h.height}`);
  if (!equalBytes(b.commit.blockId.hash, headerHash(h))) fail("header_hash_mismatch", `the commit at ${h.height} signs ${toHex(b.commit.blockId.hash)}, but the header hashes to ${toHex(headerHash(h))}`);
}

/**
 * CometBFT verifies a commit of two or more entries as a batch: it first
 * gathers the entries it needs (refusing a signature of the wrong size, a
 * misplaced or repeated validator), then checks that they hold enough
 * power, and only then checks the signatures themselves. A commit of one
 * entry is checked signature first. The order decides which refusal a
 * block with two faults gets, and so whether a client looks for a block in
 * between ("insufficient_trust") or stops ("bad_signature").
 */
function tally(
  chainId: string, commit: Commit, needed: bigint, short: string, shortMessage: (tallied: bigint) => string,
  validatorOf: (i: number, sig: CommitSig) => Validator | undefined,
): void {
  const batch = commit.signatures.length >= 2;
  const badSignature = (i: number, val: Validator): never =>
    fail("bad_signature", `signature ${i} (${toHex(val.address)}) at height ${commit.height} is not valid`);
  const gathered: [number, Validator][] = [];
  let tallied = 0n;
  for (const [i, sig] of commit.signatures.entries()) {
    if (sig.flag !== FLAG_COMMIT) continue;
    const val = validatorOf(i, sig);
    if (!val) continue;
    if (batch) {
      if (sig.signature.length !== 64) badSignature(i, val);
      gathered.push([i, val]);
    } else if (!verifySignature(val.pubKey, voteSignBytes(chainId, commit, i), sig.signature)) {
      badSignature(i, val);
    }
    tallied += val.votingPower;
    if (tallied > needed) break;
  }
  if (tallied <= needed) fail(short, shortMessage(tallied));
  for (const [i, val] of gathered) {
    if (!verifySignature(val.pubKey, voteSignBytes(chainId, commit, i), commit.signatures[i].signature)) badSignature(i, val);
  }
}

/**
 * That more than two thirds of vals' power signed commit for its block,
 * counting only precommits for the block (never nil ones), in the commit's
 * order, stopping once enough is reached: CometBFT's VerifyCommitLight.
 */
export function verifyCommitLight(chainId: string, vals: Validator[], commit: Commit): void {
  if (vals.length !== commit.signatures.length) fail("invalid_commit", `${commit.signatures.length} signatures for ${vals.length} validators`);
  const needed = (totalPower(vals) * 2n) / 3n;
  tally(chainId, commit, needed, "insufficient_voting_power",
    (tallied) => `${tallied} of ${totalPower(vals)} voting power committed at height ${commit.height}: more than ${needed} is needed`,
    (i, sig) => {
      const val = vals[i];
      if (!equalBytes(val.address, sig.validatorAddress)) fail("invalid_commit", `signature ${i} is from ${toHex(sig.validatorAddress)}, validator ${i} is ${toHex(val.address)}`);
      return val;
    });
}

/**
 * That validators holding more than a third of trusted's power signed
 * commit for its block, wherever they sit in the new set: CometBFT's
 * VerifyCommitLightTrusting at the default trust level. A third is the
 * most that can sign two blocks at one height without the chain's own
 * safety having failed. A validator counts once: a second vote from it
 * refuses the commit.
 */
export function verifyCommitLightTrusting(chainId: string, trusted: Validator[], commit: Commit): void {
  // The first of two validators with one address, as CometBFT's lookup.
  const byAddress = new Map<string, number>();
  for (const [i, v] of trusted.entries()) if (!byAddress.has(toHex(v.address))) byAddress.set(toHex(v.address), i);
  const needed = totalPower(trusted) / 3n;
  const seen = new Set<number>();
  tally(chainId, commit, needed, "insufficient_trust",
    (tallied) => `validators holding ${tallied} of the trusted ${totalPower(trusted)} voting power signed height ${commit.height}: more than ${needed} is needed`,
    (_i, sig) => {
      const at = byAddress.get(toHex(sig.validatorAddress));
      if (at === undefined) return undefined;
      if (seen.has(at)) fail("invalid_commit", `two votes from ${toHex(sig.validatorAddress)}`);
      seen.add(at);
      return trusted[at];
    });
}

/**
 * One step of the light client: that untrusted follows from trusted, a
 * block already verified, with its own validator set. Next block: its
 * validators are the ones trusted names as next. Any later block: more
 * than a third of trusted's power signed it. Either way more than two
 * thirds of its own validators signed it. Throws a LightClientError;
 * "insufficient_trust" means a block in between must be verified first.
 */
export function verifyLightBlock(chainId: string, trusted: LightBlock, untrusted: LightBlock, opts: VerifyOptions): void {
  const adjacent = untrusted.header.height === trusted.header.height + 1;
  if (headerExpired(trusted.header, opts.trustingPeriodSeconds, opts.now)) {
    fail("trust_expired", `the trusted header at ${trusted.header.height} is older than the trusting period: start again from a newer trusted header`);
  }
  validateLightBlock(chainId, untrusted);
  if (untrusted.header.height <= trusted.header.height) fail("height_not_above_trusted", `height ${untrusted.header.height} is not above the trusted ${trusted.header.height}`);
  if (untrusted.header.time <= trusted.header.time) fail("time_not_after_trusted", `the header at ${untrusted.header.height} is not later than the trusted one`);
  if (untrusted.header.time >= seconds(opts.now) + seconds(opts.maxClockDriftSeconds)) fail("header_from_future", `the header at ${untrusted.header.height} is from the future`);
  if (!equalBytes(untrusted.header.validatorsHash, validatorsHash(untrusted.validators))) {
    fail("validators_hash_mismatch", `the validators handed over for ${untrusted.header.height} are not the ones its header names`);
  }
  if (adjacent) {
    if (!equalBytes(untrusted.header.validatorsHash, trusted.header.nextValidatorsHash)) {
      fail("next_validators_mismatch", `the validators at ${untrusted.header.height} are not the ones the trusted header at ${trusted.header.height} names as next`);
    }
  } else {
    verifyCommitLightTrusting(chainId, trusted.validators, untrusted.commit);
  }
  verifyCommitLight(chainId, untrusted.validators, untrusted.commit);
}
