// Verified receipts (docs/VERIFIED-RECEIPTS.md): claims about Aether an
// agent, a seller or a browser can check with no trust in the node that
// answers, only in a light client's trusted header.
//
//   const light = await LightClient.create({ rpc, trust: { height, hash } });
//   const paid = await light.verifyPayment(txHash, { to: me, amount: 500000n, memo });
//
// Everything here stands on LightClient.verifyTx: a transaction's bytes
// proven in a verified block, and its result (code, data, gas) proven by
// the next block's header. What a transaction did is read from its own
// bytes and its result's data, never from events, which no header covers.
// State (an escrow, a bond) is read with ICS-23 proofs against the app
// hash, as balances are.

import { sha256 } from "@noble/hashes/sha2.js";
import { first, readFields, text } from "./proto.js";
import { DENOM } from "./amount.js";
import { MSG_SEND_TYPE_URL } from "./tx.js";
import { decodeEscrow, onExpiryOf, MSG_CREATE_ESCROW_TYPE_URL, MSG_REFUND_ESCROW_TYPE_URL, MSG_RELEASE_ESCROW_TYPE_URL, type Escrow } from "./escrow.js";
import { JOB_BOARD_ADDRESS, POST_PREFIX, TERMS_PREFIX, validHash, validJobId } from "./jobs.js";
import { parseBondTerms } from "./bonds.js";
import { LightClientError, concatBytes, toHex } from "./tendermint.js";
import type { TxMessage } from "./txProof.js";

/**
 * Why a claim doesn't hold although everything the node served checked
 * out: the transaction failed, paid too little, isn't what it was said to
 * be. (A node caught serving something false is a LightClientError.) code
 * is stable; the shared vectors name it.
 */
export class ReceiptError extends Error {
  constructor(readonly code: string, message: string) {
    super(`${code}: ${message}`);
    this.name = "ReceiptError";
  }
}

const refuse = (code: string, message: string): never => {
  throw new ReceiptError(code, message);
};

/** A transaction proven to be in a block, with the part of its result headers commit to. */
export interface VerifiedTx {
  /** Upper-case hex. */
  hash: string;
  height: number;
  /** Its place in the block. */
  index: number;
  /** The block's time, Unix seconds. */
  time: number;
  /** 0: every message ran. Anything else: the transaction is in the block and did nothing but pay its fee. */
  code: number;
  /** The result's data: the messages' responses when it succeeded. */
  data: Uint8Array;
  gasWanted: bigint;
  gasUsed: bigint;
  /** The transaction's own bytes. */
  tx: Uint8Array;
  memo: string;
  timeoutHeight: bigint;
  messages: TxMessage[];
  /** One response per message, when the transaction succeeded. */
  responses: TxMessage[];
}

/** What the checks below need from a light client. */
export interface ReceiptSource {
  readonly chainId: string;
  verifyTx(hash: string): Promise<VerifiedTx>;
  /** The state one block below the newest verified header: every read from one snapshot is of the same block. */
  stateSnapshot(): Promise<StateSnapshot>;
}

export interface StateSnapshot {
  /** The height whose state this is. */
  height: number;
  /** The value under key in a module's store, proven (empty when the key holds nothing). */
  get(store: string, key: Uint8Array): Promise<Uint8Array>;
}

// ---- payments

export interface PaymentWanted {
  /** Who must have been paid. */
  to: string;
  /** At least this much, in base units of denom. */
  amount: bigint;
  /** uaeth unless given. */
  denom?: string;
  /** The memo the transaction must carry (for the paywall's aether-memo scheme: memoFor(invoice)). */
  memo?: string;
  /** Count only sends from this account. */
  from?: string;
}

export interface VerifiedPayment {
  txHash: string;
  height: number;
  /** The block's time, Unix seconds. */
  time: number;
  /** The sender of the first send counted. */
  from: string;
  to: string;
  /** What reached `to` in denom, across the transaction's sends. */
  amount: bigint;
  denom: string;
  memo: string;
}

interface Send { from: string; to: string; coins: { denom: string; amount: bigint }[] }

function coinsOf(fields: ReturnType<typeof readFields>, n: number): { denom: string; amount: bigint }[] {
  return fields.filter((f) => f.field === n && f.bytes).map((c) => {
    const cf = readFields(c.bytes!);
    const amount = text(first(cf, 2)?.bytes);
    if (!/^[0-9]{1,78}$/.test(amount)) throw new LightClientError("malformed", "a coin's amount is not a number");
    return { denom: text(first(cf, 1)?.bytes), amount: BigInt(amount) };
  });
}

/** The bank sends at a transaction's top level (a send inside another message, such as an authz exec, is not counted). */
export function sendsIn(tx: Pick<VerifiedTx, "messages">): Send[] {
  return tx.messages.filter((m) => m.typeUrl === MSG_SEND_TYPE_URL).map((m) => {
    const f = readFields(m.value);
    return { from: text(first(f, 1)?.bytes), to: text(first(f, 2)?.bytes), coins: coinsOf(f, 3) };
  });
}

/**
 * The payment a verified transaction made to want.to, or a ReceiptError:
 * "tx_failed", "no_payment" (no send to that account, or none from
 * want.from), "memo_mismatch", "underpaid".
 */
export function paymentIn(tx: VerifiedTx, want: PaymentWanted): VerifiedPayment {
  const denom = want.denom ?? DENOM;
  if (tx.code !== 0) refuse("tx_failed", `the transaction is in block ${tx.height} but failed (code ${tx.code}): nothing was paid`);
  const sends = sendsIn(tx).filter((s) => s.to === want.to && (!want.from || s.from === want.from));
  if (sends.length === 0) refuse("no_payment", `the transaction sends nothing to ${want.to}${want.from ? ` from ${want.from}` : ""}`);
  if (want.memo && tx.memo !== want.memo) refuse("memo_mismatch", "the transaction carries another memo");
  let amount = 0n;
  for (const s of sends) for (const c of s.coins) if (c.denom === denom) amount += c.amount;
  if (amount < want.amount) refuse("underpaid", `the transaction pays ${amount} ${denom}, not ${want.amount}`);
  return { txHash: tx.hash, height: tx.height, time: tx.time, from: sends[0].from, to: want.to, amount, denom, memo: tx.memo };
}

/** Checks that the transaction txHash paid want, with no trust in the node. */
export async function verifyPayment(light: ReceiptSource, txHash: string, want: PaymentWanted): Promise<VerifiedPayment> {
  return paymentIn(await light.verifyTx(txHash), want);
}

// ---- the notary (docs/NOTARY.md)

/** A notary receipt, as the notary serves it. */
export interface NotaryReceipt {
  version: number;
  hash: string;
  agent?: string;
  leaf: string;
  index: number;
  treeSize: number;
  path: string[];
  root: string;
  chainId: string;
  txHash: string;
  height: number;
  time?: string;
  notary: string;
}

export interface VerifiedNotarization {
  /** proof, anchored, trustedNotary and dataMatches all hold. */
  valid: boolean;
  /** The path leads from the hash (and agent) to the root. */
  proof: boolean;
  /** The root and tree size are the memo of a successful send from the receipt's notary to itself, at the receipt's height: proven. */
  anchored: boolean;
  /** The notary is one the caller trusts. */
  trustedNotary: boolean;
  /** The receipt is for the hash the caller holds (true when none was given). */
  dataMatches: boolean;
  notary: string;
  /** The anchoring block's height and time (Unix seconds), from its verified header; 0 when not anchored. */
  height: number;
  time: number;
  problems: string[];
}

export const NOTARY_MEMO_PREFIX = "notary:v1:";
export const NOTARY_MAX_AGENT_LENGTH = 128;
/** Every account Aether's notary has used, by chain (docs/NOTARY.md). */
export const KNOWN_NOTARIES: Record<string, string[]> = {
  "aether-1": ["aether15aymgl76wkvlnnf5vkqe7738jp4e2dudsfyv5pmw7h8gjjcqw23qxu6v8j"],
};

const HEX64 = /^[0-9a-fA-F]{64}$/;
const hexBytes = (s: string): Uint8Array => Uint8Array.from(s.match(/../g)!.map((b) => parseInt(b, 16)));
const lowerHex = (b: Uint8Array): string => toHex(b).toLowerCase();

/** The leaf for a hash and the agent it names: SHA-256(0x00 || hash || agent). */
export function notaryLeaf(hash: Uint8Array, agent = ""): Uint8Array {
  return sha256(concatBytes(Uint8Array.of(0), hash, new TextEncoder().encode(agent)));
}

/** RFC 9162 §2.1.3.2: the root a leaf's audit path leads to, or undefined when the path doesn't fit the tree. */
export function notaryRootFromPath(leaf: Uint8Array, index: bigint, size: bigint, path: Uint8Array[]): Uint8Array | undefined {
  if (size <= 0n || index < 0n || index >= size) return undefined;
  let fn = index;
  let sn = size - 1n;
  let r = leaf;
  for (const p of path) {
    if (sn === 0n) return undefined;
    if ((fn & 1n) === 1n || fn === sn) {
      r = sha256(concatBytes(Uint8Array.of(1), p, r));
      while ((fn & 1n) === 0n && fn !== 0n) {
        fn >>= 1n;
        sn >>= 1n;
      }
    } else {
      r = sha256(concatBytes(Uint8Array.of(1), r, p));
    }
    fn >>= 1n;
    sn >>= 1n;
  }
  return sn === 0n ? r : undefined;
}

/** A memo "notary:v1:<root, 64 lowercase hex>:<leaves>", or undefined. */
export function parseNotaryMemo(memo: string): { root: string; size: bigint } | undefined {
  if (!memo.startsWith(NOTARY_MEMO_PREFIX)) return undefined;
  const rest = memo.slice(NOTARY_MEMO_PREFIX.length);
  const colon = rest.indexOf(":");
  if (colon < 0) return undefined;
  const root = rest.slice(0, colon);
  const sizeText = rest.slice(colon + 1);
  if (!/^[0-9a-f]{64}$/.test(root)) return undefined;
  if (!/^[1-9][0-9]{0,19}$/.test(sizeText)) return undefined;
  const size = BigInt(sizeText);
  if (size > (1n << 64n) - 1n) return undefined;
  return { root, size };
}

const uint = (v: unknown): v is number => typeof v === "number" && Number.isSafeInteger(v) && v >= 0;

/** Why a receipt's path doesn't hold on its own, or undefined when it does. Says nothing about the chain. */
export function notaryProofProblem(r: NotaryReceipt): string | undefined {
  if (r.version !== 1) return `receipt version ${r.version} isn't 1`;
  if (!HEX64.test(r.hash)) return "hash: a hash is 64 hex digits (SHA-256)";
  const agent = r.agent ?? "";
  if (agent.length > NOTARY_MAX_AGENT_LENGTH) return `agent is at most ${NOTARY_MAX_AGENT_LENGTH} characters`;
  if (!/^[\x21-\x7e]*$/.test(agent)) return "agent must be printable ASCII without spaces";
  if (!HEX64.test(r.leaf)) return "leaf: a hash is 64 hex digits (SHA-256)";
  const leaf = notaryLeaf(hexBytes(r.hash), agent);
  if (lowerHex(leaf) !== r.leaf.toLowerCase()) return "the leaf isn't SHA-256(0x00 || hash || agent)";
  for (let i = 0; i < r.path.length; i++) if (!HEX64.test(r.path[i])) return `path[${i}]: a hash is 64 hex digits (SHA-256)`;
  if (!HEX64.test(r.root)) return "root: a hash is 64 hex digits (SHA-256)";
  const got = notaryRootFromPath(leaf, BigInt(r.index), BigInt(r.treeSize), r.path.map(hexBytes));
  if (!got) return "the path doesn't fit a tree of that size";
  if (lowerHex(got) !== r.root.toLowerCase()) return "the path doesn't lead to the root";
  return undefined;
}

/** Why a verified transaction isn't the receipt's anchor, or undefined when it is. */
export function notaryAnchorProblem(r: NotaryReceipt, tx: VerifiedTx): string | undefined {
  if (tx.code !== 0) return `the transaction failed (code ${tx.code})`;
  if (tx.height !== r.height) return `the transaction is at height ${tx.height}, the receipt says ${r.height}`;
  const memo = parseNotaryMemo(tx.memo);
  if (!memo) return "the transaction's memo is not a notary's";
  if (memo.root !== r.root.toLowerCase() || memo.size !== BigInt(r.treeSize)) return "the transaction's memo names another root or size";
  if (!r.notary) return "the receipt names no notary";
  if (!sendsIn(tx).some((s) => s.from === r.notary && s.to === r.notary)) return "the transaction isn't a send from the notary to itself";
  return undefined;
}

function readReceipt(v: unknown): NotaryReceipt {
  const o = (typeof v === "string" ? JSON.parse(v) : v) as Record<string, unknown>;
  const str = (x: unknown): x is string | undefined => x === undefined || typeof x === "string";
  if (typeof o !== "object" || o === null || !uint(o.version ?? 0) || !uint(o.index ?? 0) || !uint(o.treeSize ?? 0) || !uint(o.height ?? 0) ||
    !str(o.hash) || !str(o.agent) || !str(o.leaf) || !str(o.root) || !str(o.chainId) || !str(o.txHash) || !str(o.notary) ||
    !(o.path === undefined || o.path === null || (Array.isArray(o.path) && o.path.every((p) => typeof p === "string")))) {
    refuse("malformed", "not a notary receipt");
  }
  return {
    version: (o.version as number) ?? 0, hash: (o.hash as string) ?? "", agent: (o.agent as string) ?? "", leaf: (o.leaf as string) ?? "",
    index: (o.index as number) ?? 0, treeSize: (o.treeSize as number) ?? 0, path: (o.path as string[]) ?? [], root: (o.root as string) ?? "",
    chainId: (o.chainId as string) ?? "", txHash: (o.txHash as string) ?? "", height: (o.height as number) ?? 0, notary: (o.notary as string) ?? "",
  };
}

export interface NotarizationOptions {
  /** The SHA-256 of the data you hold (hex): the receipt must be for it. */
  hash?: string;
  /** The notary accounts you trust; Aether's own (KNOWN_NOTARIES) for this chain unless given. */
  trusted?: string[];
}

/**
 * Checks a notary receipt with no trust in the node: the path from the
 * hash to the root, and the root's anchoring transaction, proven in a
 * verified block with a successful result. valid means the hash existed by
 * that block's time, as attested by a notary you trust. A node that says it
 * doesn't have the transaction leaves the receipt unanchored: a node can
 * always withhold. A node that serves a false transaction or result throws
 * a LightClientError.
 */
export async function verifyNotarization(light: ReceiptSource, receipt: NotaryReceipt | string, opts: NotarizationOptions = {}): Promise<VerifiedNotarization> {
  const r = readReceipt(receipt);
  const trusted = opts.trusted ?? KNOWN_NOTARIES[light.chainId] ?? [];
  const out: VerifiedNotarization = {
    valid: false, proof: false, anchored: false, trustedNotary: r.notary !== "" && trusted.includes(r.notary),
    dataMatches: !opts.hash || opts.hash.toLowerCase() === r.hash.toLowerCase(), notary: r.notary, height: 0, time: 0, problems: [],
  };
  const proofProblem = notaryProofProblem(r);
  if (proofProblem) out.problems.push(`proof: ${proofProblem}`);
  else out.proof = true;
  if (r.chainId !== light.chainId) out.problems.push(`the receipt is for chain "${r.chainId}", not ${light.chainId}`);
  else if (!r.txHash) out.problems.push("the receipt names no transaction");
  else {
    let tx: VerifiedTx | undefined;
    try {
      tx = await light.verifyTx(r.txHash);
    } catch (e) {
      if (!(e instanceof LightClientError) || e.code !== "tx_not_found") throw e;
      out.problems.push("the node has no such transaction");
    }
    if (tx) {
      const anchorProblem = notaryAnchorProblem(r, tx);
      if (anchorProblem) out.problems.push(`anchor: ${anchorProblem}`);
      else {
        out.anchored = true;
        out.height = tx.height;
        out.time = tx.time;
      }
    }
  }
  if (!out.trustedNotary) out.problems.push(`the notary ${r.notary} isn't one this checker trusts`);
  if (!out.dataMatches) out.problems.push("the receipt is for other data than the hash given");
  out.valid = out.proof && out.anchored && out.trustedNotary && out.dataMatches;
  return out;
}

// ---- escrows (x/escrow)

/** The "escrow" store's key for the id the next escrow gets. */
export const ESCROW_NEXT_ID_KEY = Uint8Array.of(1);

/** The "escrow" store's key for an escrow. */
export function escrowStoreKey(id: bigint): Uint8Array {
  const key = new Uint8Array(9);
  key[0] = 2;
  new DataView(key.buffer).setBigUint64(1, id);
  return key;
}

export interface VerifiedEscrowState {
  /** The chain has given this id out. */
  existed: boolean;
  /** It holds money now. An escrow that existed and isn't open was settled: released, refunded, or taken to nothing as a bond. */
  open: boolean;
  /** The escrow as the chain holds it, when open. */
  escrow?: Escrow;
  /** The height whose state this is: one below the newest verified header. */
  height: number;
}

async function escrowAt(state: StateSnapshot, id: bigint): Promise<VerifiedEscrowState> {
  const out: VerifiedEscrowState = { existed: false, open: false, height: state.height };
  const nextBytes = await state.get("escrow", ESCROW_NEXT_ID_KEY);
  if (nextBytes.length !== 0 && nextBytes.length !== 8) throw new LightClientError("malformed", "the escrow module's next id is not 8 bytes");
  const next = nextBytes.length === 0 ? 1n : new DataView(nextBytes.buffer, nextBytes.byteOffset, 8).getBigUint64(0);
  if (id <= 0n || id >= next) return out;
  out.existed = true;
  const value = await state.get("escrow", escrowStoreKey(id));
  if (value.length === 0) return out;
  let escrow: Escrow;
  try {
    escrow = decodeEscrow(value);
  } catch (e) {
    throw new LightClientError("malformed", `the stored escrow doesn't decode: ${(e as Error).message}`);
  }
  if (escrow.id !== id) throw new LightClientError("malformed", "the stored escrow has another id");
  out.open = true;
  out.escrow = escrow;
  return out;
}

/**
 * An escrow as the chain's state holds it, proven: open with its payer,
 * payee, arbiter, amount, deadline and terms, or gone. Settled escrows are
 * deleted, so the state says that one is gone, not how; the settling
 * transaction says how (verifyEscrowSettlement).
 *
 * "unprovable_absence" (a LightClientError): the escrow is gone and no
 * escrow with a higher id is open. x/escrow keeps index entries with
 * empty values after its escrows, and ICS-23 can't prove a key absent next
 * to an empty value (docs/VERIFIED-RECEIPTS.md).
 */
export async function verifyEscrow(light: ReceiptSource, id: bigint | number): Promise<VerifiedEscrowState> {
  return escrowAt(await light.stateSnapshot(), BigInt(id));
}

/** An escrow a transaction made: its terms as asked, and the id the chain gave it. */
export interface CreatedEscrow extends Escrow {
  txHash: string;
  /** The creating block's time, Unix seconds. */
  time: number;
  /** The transaction's place in its block. */
  index: number;
}

const MSG_CREATE_ESCROW_RESPONSE_TYPE_URL = "/aether.escrow.v1.MsgCreateEscrowResponse";
const ON_EXPIRY_NAMES = ["ON_EXPIRY_UNSPECIFIED", "ON_EXPIRY_REFUND", "ON_EXPIRY_RELEASE"];

/** The escrows a verified transaction made, in order; a ReceiptError "tx_failed" or "no_escrow_created" otherwise. */
export function escrowsCreatedIn(tx: VerifiedTx): CreatedEscrow[] {
  if (tx.code !== 0) refuse("tx_failed", `the transaction is in block ${tx.height} but failed (code ${tx.code}): no escrow was made`);
  const out: CreatedEscrow[] = [];
  tx.messages.forEach((m, i) => {
    if (m.typeUrl !== MSG_CREATE_ESCROW_TYPE_URL) return;
    const resp = tx.responses[i];
    if (!resp || resp.typeUrl !== MSG_CREATE_ESCROW_RESPONSE_TYPE_URL) throw new LightClientError("malformed", "the result has no response for the escrow message");
    const f = readFields(m.value);
    out.push({
      id: first(readFields(resp.value), 1)?.varint ?? 0n,
      payer: text(first(f, 1)?.bytes),
      payee: text(first(f, 2)?.bytes),
      arbiter: text(first(f, 3)?.bytes),
      amount: coinsOf(f, 4),
      expiresAt: Number(BigInt.asIntN(64, first(f, 5)?.varint ?? 0n)),
      onExpiry: onExpiryOf(ON_EXPIRY_NAMES[Number(first(f, 6)?.varint ?? 0n)] ?? ""),
      terms: text(first(f, 7)?.bytes),
      createdHeight: tx.height,
      txHash: tx.hash,
      time: tx.time,
      index: tx.index,
    });
  });
  if (out.length === 0) refuse("no_escrow_created", "the transaction makes no escrow");
  return out;
}

/** The escrows the transaction txHash made, each with the id the chain gave it (from the transaction's proven result). */
export async function verifyEscrowCreated(light: ReceiptSource, txHash: string): Promise<CreatedEscrow[]> {
  return escrowsCreatedIn(await light.verifyTx(txHash));
}

export interface VerifiedSettlement {
  id: bigint;
  /** released: paid to the payee. refunded: back to the payer. */
  outcome: "released" | "refunded";
  /** Who settled it: x/escrow lets only the payer or the arbiter release, and only the payee or the arbiter refund. */
  by: string;
  txHash: string;
  height: number;
  time: number;
  index: number;
}

/** The settlement of escrow id in a verified transaction; a ReceiptError "tx_failed" or "no_settlement" otherwise. */
export function settlementIn(tx: VerifiedTx, id: bigint | number): VerifiedSettlement {
  if (tx.code !== 0) refuse("tx_failed", `the transaction is in block ${tx.height} but failed (code ${tx.code}): nothing was settled`);
  for (const m of tx.messages) {
    if (m.typeUrl !== MSG_RELEASE_ESCROW_TYPE_URL && m.typeUrl !== MSG_REFUND_ESCROW_TYPE_URL) continue;
    const f = readFields(m.value);
    if ((first(f, 2)?.varint ?? 0n) !== BigInt(id)) continue;
    return {
      id: BigInt(id), outcome: m.typeUrl === MSG_RELEASE_ESCROW_TYPE_URL ? "released" : "refunded", by: text(first(f, 1)?.bytes),
      txHash: tx.hash, height: tx.height, time: tx.time, index: tx.index,
    };
  }
  return refuse("no_settlement", `the transaction doesn't settle escrow ${id}`);
}

/**
 * How the transaction txHash settled escrow id: released or refunded, and
 * by whom. A successful release or refund of an id can happen only once
 * and only while the escrow is open, so this is the escrow's outcome.
 * Escrows settled at their deadline have no transaction: see
 * verifyJobOutcome.
 */
export async function verifyEscrowSettlement(light: ReceiptSource, txHash: string, id: bigint | number): Promise<VerifiedSettlement> {
  return settlementIn(await light.verifyTx(txHash), id);
}

// ---- the job board (docs/JOBS.md)

export interface JobOutcomeEvidence {
  /** The transaction that made the hire's escrow (terms "job:<id>"). */
  hireTx: string;
  /** The job, when the transaction holds more than one hire. */
  jobId?: string;
  /** The job's post: proves who posted it and the spec's hash. */
  postTx?: string;
  /** The transaction that released or refunded the hire. Without it the chain's state is read instead. */
  settleTx?: string;
}

export type JobOutcome = "released-by-buyer" | "released-by-arbiter" | "refunded-by-seller" | "refunded-by-arbiter" | "open" | "gone";

export interface VerifiedJobOutcome {
  jobId: string;
  escrowId: bigint;
  buyer: string;
  seller: string;
  arbiter: string;
  /** From the post, when given. */
  poster?: string;
  specHash?: string;
  amount: { denom: string; amount: bigint }[];
  onExpiry: string;
  /**
   * released-by-buyer, released-by-arbiter, refunded-by-seller,
   * refunded-by-arbiter: proven by the settling transaction. open: the
   * chain still holds the money. gone: the chain no longer holds it and no
   * settling transaction was given, so how it ended is not proven (at its
   * deadline it went the way onExpiry says, unless someone settled it
   * first).
   */
  outcome: JobOutcome;
  hiredHeight: number;
  hiredTime: number;
  settledHeight?: number;
  settledTime?: number;
  settledBy?: string;
}

const before = (a: { height: number; index: number }, b: { height: number; index: number }): boolean =>
  a.height < b.height || (a.height === b.height && a.index < b.index);

/**
 * A hire's outcome on the job board, with no trust in the node: who hired
 * whom for which job and how much (from the hire's transaction and the id
 * in its result), and how it ended. ReceiptError codes: "no_hire",
 * "not_the_job", "not_a_post", "not_the_poster", "no_settlement",
 * "tx_failed", "settled_before_hire", "not_a_party".
 */
export async function verifyJobOutcome(light: ReceiptSource, ev: JobOutcomeEvidence): Promise<VerifiedJobOutcome> {
  const hireTx = await light.verifyTx(ev.hireTx);
  const hire = escrowsCreatedIn(hireTx).find((e) => {
    if (!e.terms.startsWith(TERMS_PREFIX)) return false;
    const id = e.terms.slice(TERMS_PREFIX.length);
    return validJobId(id) && (!ev.jobId || ev.jobId === id);
  });
  if (!hire) return refuse("no_hire", `the transaction makes no escrow for ${ev.jobId ? `job ${ev.jobId}` : "a job"}`);
  const out: VerifiedJobOutcome = {
    jobId: hire.terms.slice(TERMS_PREFIX.length), escrowId: hire.id, buyer: hire.payer, seller: hire.payee, arbiter: hire.arbiter,
    amount: hire.amount, onExpiry: hire.onExpiry, outcome: "open", hiredHeight: hireTx.height, hiredTime: hireTx.time,
  };
  if (ev.postTx) {
    const post = await light.verifyTx(ev.postTx);
    if (post.code !== 0) refuse("tx_failed", "the post's transaction failed");
    if (post.hash.toLowerCase().slice(0, 16) !== out.jobId) refuse("not_the_job", `the post is job ${post.hash.toLowerCase().slice(0, 16)}, not ${out.jobId}`);
    const specHash = post.memo.startsWith(POST_PREFIX) ? post.memo.slice(POST_PREFIX.length) : "";
    const send = sendsIn(post).find((s) => s.to === JOB_BOARD_ADDRESS && s.coins.reduce((n, c) => (c.denom === DENOM ? n + c.amount : n), 0n) >= 1n);
    if (!validHash(specHash) || !send) return refuse("not_a_post", "the transaction is not a job's post");
    if (send.from !== out.buyer) refuse("not_the_poster", "the hire's payer is not the job's poster");
    if (!before(post, hireTx)) refuse("not_a_post", "the post comes after the hire");
    out.poster = send.from;
    out.specHash = specHash;
  }
  if (ev.settleTx) {
    const s = settlementIn(await light.verifyTx(ev.settleTx), hire.id);
    if (!before(hireTx, s)) refuse("settled_before_hire", "the settling transaction comes before the hire");
    if (s.outcome === "released" && s.by === out.buyer) out.outcome = "released-by-buyer";
    else if (s.outcome === "released" && out.arbiter && s.by === out.arbiter) out.outcome = "released-by-arbiter";
    else if (s.outcome === "refunded" && s.by === out.seller) out.outcome = "refunded-by-seller";
    else if (s.outcome === "refunded" && out.arbiter && s.by === out.arbiter) out.outcome = "refunded-by-arbiter";
    else refuse("not_a_party", "the escrow was settled by an account that is none of its parties");
    out.settledHeight = s.height;
    out.settledTime = s.time;
    out.settledBy = s.by;
    return out;
  }
  const state = await escrowAt(await light.stateSnapshot(), hire.id);
  if (state.open) out.outcome = "open";
  else if (state.existed) out.outcome = "gone";
  else throw new LightClientError("malformed", "the chain's state has never given out the id the transaction's result names");
  return out;
}

// ---- bonds (docs/JOBS.md, "Bonds")

export interface VerifiedBond {
  escrowId: bigint;
  seller: string;
  /** What the bond holds now: less than it was posted with if an arbiter took from it. */
  uaeth: bigint;
  /** Unix seconds: what is left goes back to the seller then, not before. */
  unlocksAt: number;
  /** The arbiters whose refund of a hire of this seller pays the buyer from it. None: nothing can take it. */
  arbiters: string[];
  createdHeight: number;
  /** The height whose state this is. */
  height: number;
}

/**
 * A seller's bond as the chain holds it now, proven: an open escrow from
 * the seller to the job board's keyless address, no arbiter, refunded at
 * its deadline, with bond terms. ReceiptError codes: "no_bond" (no open
 * escrow with that id), "not_a_bond" (an escrow of another shape: its
 * money isn't locked against its payer), "not_the_seller".
 */
export async function verifyBond(light: ReceiptSource, id: bigint | number, seller?: string): Promise<VerifiedBond> {
  const state = await escrowAt(await light.stateSnapshot(), BigInt(id));
  const e = state.escrow;
  if (!state.open || !e) return refuse("no_bond", `no escrow ${id} is open`);
  const uaeth = e.amount.reduce((n, c) => (c.denom === DENOM ? n + c.amount : n), 0n);
  const terms = parseBondTerms(e.terms);
  if (!terms || terms.seller !== e.payer || e.payee !== JOB_BOARD_ADDRESS || e.arbiter !== "" || e.onExpiry !== "refund" || uaeth <= 0n) {
    return refuse("not_a_bond", `escrow ${id} is not shaped as its payer's bond`);
  }
  if (seller && seller !== e.payer) refuse("not_the_seller", `escrow ${id} is ${e.payer}'s bond`);
  return { escrowId: e.id, seller: e.payer, uaeth, unlocksAt: e.expiresAt, arbiters: terms.arbiters, createdHeight: e.createdHeight, height: state.height };
}
