// A transaction in a block, and its result, checked against headers
// (docs/VERIFIED-RECEIPTS.md). CometBFT v0.38 commits to both:
//
//   - a header's data_hash is the Merkle root of the SHA-256 of each
//     transaction in its block, so a node's /tx?prove=true proof shows a
//     transaction is in the block at that height;
//   - the *next* header's last_results_hash is the Merkle root of each
//     transaction's result, of which only code, data, gas_wanted and
//     gas_used are hashed. Events, the log, info and the codespace are in
//     no hash a header carries: a node can serve any it likes, so nothing
//     here reads them.
//
// The rules follow CometBFT's types/tx.go (TxProof.Validate),
// crypto/merkle/proof.go and types/results.go; shared vectors in
// clients/testdata/receipts.json hold this to the Go code.

import { sha256 } from "@noble/hashes/sha2.js";
import { base64 } from "@scure/base";
import { first, readFields, text } from "./proto.js";
import { LightClientError, concatBytes, equalBytes, fromHex, merkleRoot } from "./tendermint.js";

const fail = (code: string, message: string): never => {
  throw new LightClientError(code, message);
};

const INT64_MAX = (1n << 63n) - 1n;
const INT64_MIN = -(1n << 63n);

function obj(v: unknown, what: string): Record<string, unknown> {
  if (typeof v !== "object" || v === null || Array.isArray(v)) fail("malformed", `${what} is not an object`);
  return v as Record<string, unknown>;
}

/** A 64-bit integer as CometBFT's JSON writes it: a string, or a number. */
function int64(v: unknown, what: string): bigint {
  const s = typeof v === "number" && Number.isSafeInteger(v) ? String(v) : v;
  if (typeof s !== "string" || !/^-?[0-9]{1,19}$/.test(s)) return fail("malformed", `${what} is not an integer`);
  const n = BigInt(s);
  if (n > INT64_MAX || n < INT64_MIN) fail("malformed", `${what} is out of range`);
  return n;
}

function b64(v: unknown, what: string): Uint8Array {
  if (v === null || v === undefined || v === "") return new Uint8Array();
  if (typeof v !== "string") fail("malformed", `${what} is not base64`);
  try {
    return base64.decode(v as string);
  } catch {
    return fail("malformed", `${what} is not base64`);
  }
}

/** What a node answers to /tx?prove=true: the transaction and its Merkle proof in the block's data hash. */
export interface TxInclusionProof {
  /** The height the node says the transaction is at. */
  height: number;
  /** The transaction's bytes. */
  tx: Uint8Array;
  /** The root the proof leads to: must be the header's data hash. */
  rootHash: Uint8Array;
  /** How many transactions the block has, and which one this is. */
  total: bigint;
  index: bigint;
  leafHash: Uint8Array;
  aunts: Uint8Array[];
}

/** Reads the result of the RPC's `tx` method called with prove=true. The node's own tx_result is not read. */
export function parseTxProof(result: unknown): TxInclusionProof {
  const r = obj(result, "the tx answer");
  const height = int64(r.height, "height");
  if (height < 1n || height > BigInt(Number.MAX_SAFE_INTEGER)) fail("malformed", "height is out of range");
  const outer = obj(r.proof, "proof");
  const inner = obj(outer.proof, "proof.proof");
  if (typeof outer.root_hash !== "string") fail("malformed", "proof.root_hash is not hex");
  const aunts = inner.aunts === null || inner.aunts === undefined ? [] : inner.aunts;
  if (!Array.isArray(aunts)) fail("malformed", "proof.proof.aunts is not a list");
  return {
    height: Number(height),
    tx: b64(outer.data, "proof.data"),
    rootHash: fromHex(outer.root_hash as string),
    total: int64(inner.total ?? "0", "proof.proof.total"),
    index: int64(inner.index ?? "0", "proof.proof.index"),
    leafHash: b64(inner.leaf_hash, "proof.proof.leaf_hash"),
    aunts: (aunts as unknown[]).map((a, i) => b64(a, `proof.proof.aunts[${i}]`)),
  };
}

const leafHash = (leaf: Uint8Array): Uint8Array => sha256(concatBytes(Uint8Array.of(0), leaf));
const innerHash = (l: Uint8Array, r: Uint8Array): Uint8Array => sha256(concatBytes(Uint8Array.of(1), l, r));

/** The largest power of two below n (n > 1): where CometBFT's tree splits. */
function splitPoint(n: bigint): bigint {
  let k = 1n;
  while (k * 2n < n) k *= 2n;
  return k;
}

/** CometBFT's computeHashFromAunts: the root a proof leads to, or undefined when its shape doesn't fit index and total. */
function rootFromAunts(index: bigint, total: bigint, leaf: Uint8Array, aunts: Uint8Array[]): Uint8Array | undefined {
  if (index >= total || index < 0n || total <= 0n) return undefined;
  if (total === 1n) return aunts.length === 0 ? leaf : undefined;
  if (aunts.length === 0) return undefined;
  const left = splitPoint(total);
  const last = aunts[aunts.length - 1];
  const rest = aunts.slice(0, -1);
  if (index < left) {
    const l = rootFromAunts(index, left, leaf, rest);
    return l && innerHash(l, last);
  }
  const r = rootFromAunts(index - left, total - left, leaf, rest);
  return r && innerHash(last, r);
}

/**
 * Checks that proof shows its transaction in the block whose header has
 * dataHash, at proof.index of proof.total. Throws a LightClientError:
 * "data_hash_mismatch" when the proof is for another root,
 * "invalid_tx_proof" when it doesn't lead to its own.
 *
 * As CometBFT's TxProof.Validate, it takes the proof's word for total: the
 * last of five transactions has the same one-step proof as the second of
 * two. A caller that pairs the transaction with a result by index must
 * also know how many transactions the block has; LightClient.verifyTx
 * takes that from the block's results, which the next header fixes.
 */
export function verifyTxProof(dataHash: Uint8Array, proof: TxInclusionProof): void {
  if (!equalBytes(proof.rootHash, dataHash)) fail("data_hash_mismatch", "the proof is for another list of transactions than the block's");
  if (proof.index < 0n) fail("invalid_tx_proof", "the proof's index is negative");
  if (proof.total <= 0n) fail("invalid_tx_proof", "the proof's total is not positive");
  if (!equalBytes(proof.leafHash, leafHash(sha256(proof.tx)))) fail("invalid_tx_proof", "the proof's leaf is not this transaction");
  const root = rootFromAunts(proof.index, proof.total, proof.leafHash, proof.aunts);
  if (!root || !equalBytes(root, proof.rootHash)) fail("invalid_tx_proof", "the proof doesn't lead to the block's data hash");
}

/** The part of a transaction's result that headers commit to. */
export interface ExecResult {
  /** 0 when every message ran; anything else and nothing the transaction asked for happened. */
  code: number;
  /** The messages' responses (a TxMsgData), when the transaction succeeded. */
  data: Uint8Array;
  gasWanted: bigint;
  gasUsed: bigint;
}

/** Reads the result of the RPC's `block_results` method: only what is hashed is kept. */
export function parseBlockResults(result: unknown): { height: number; results: ExecResult[] } {
  const r = obj(result, "the block_results answer");
  const height = int64(r.height, "height");
  if (height < 1n || height > BigInt(Number.MAX_SAFE_INTEGER)) fail("malformed", "height is out of range");
  const list = r.txs_results === null || r.txs_results === undefined ? [] : r.txs_results;
  if (!Array.isArray(list)) fail("malformed", "txs_results is not a list");
  const results = (list as unknown[]).map((raw, i): ExecResult => {
    const o = obj(raw, `txs_results[${i}]`);
    const code = o.code ?? 0;
    if (typeof code !== "number" || !Number.isInteger(code) || code < 0 || code > 0xffffffff) fail("malformed", `txs_results[${i}].code is not a result code`);
    return {
      code: code as number,
      data: b64(o.data, `txs_results[${i}].data`),
      gasWanted: int64(o.gas_wanted ?? "0", `txs_results[${i}].gas_wanted`),
      gasUsed: int64(o.gas_used ?? "0", `txs_results[${i}].gas_used`),
    };
  });
  return { height: Number(height), results };
}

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

/** A result as CometBFT hashes it: an ExecTxResult holding only code (1), data (2), gas_wanted (5) and gas_used (6). */
export function encodeResult(r: ExecResult): Uint8Array {
  const parts: Uint8Array[] = [];
  if (r.code !== 0) parts.push(Uint8Array.of(0x08), varint(BigInt(r.code)));
  if (r.data.length > 0) parts.push(Uint8Array.of(0x12), varint(BigInt(r.data.length)), r.data);
  if (r.gasWanted !== 0n) parts.push(Uint8Array.of(0x28), varint(r.gasWanted));
  if (r.gasUsed !== 0n) parts.push(Uint8Array.of(0x30), varint(r.gasUsed));
  return concatBytes(...parts);
}

/** What the next header's last_results_hash must be for a block with these results. */
export function resultsHash(results: ExecResult[]): Uint8Array {
  return merkleRoot(results.map(encodeResult));
}

/** One message of a transaction, or one message's response: its type and its protobuf bytes. */
export interface TxMessage {
  typeUrl: string;
  value: Uint8Array;
}

function anys(fields: ReturnType<typeof readFields>, n: number): TxMessage[] {
  return fields
    .filter((f) => f.field === n && f.bytes)
    .map((f) => {
      const a = readFields(f.bytes!);
      return { typeUrl: text(first(a, 1)?.bytes), value: first(a, 2)?.bytes ?? new Uint8Array() };
    });
}

/** What a transaction's bytes say: its messages, memo and timeout height. */
export function decodeTxBody(tx: Uint8Array): { messages: TxMessage[]; memo: string; timeoutHeight: bigint } {
  try {
    const body = readFields(first(readFields(tx), 1)?.bytes ?? new Uint8Array());
    return { messages: anys(body, 1), memo: text(first(body, 2)?.bytes), timeoutHeight: first(body, 3)?.varint ?? 0n };
  } catch (e) {
    return fail("malformed", `the transaction doesn't decode: ${(e as Error).message}`);
  }
}

/** The responses in a successful result's data (a TxMsgData): one per message, in order. */
export function decodeMsgResponses(data: Uint8Array): TxMessage[] {
  try {
    return anys(readFields(data), 2);
  } catch (e) {
    return fail("malformed", `the result's data doesn't decode: ${(e as Error).message}`);
  }
}
