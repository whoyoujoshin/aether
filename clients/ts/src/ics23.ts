// ICS-23 proofs as the Cosmos SDK's stores give them (abci_query with
// prove=true): a key's value, or its absence, in one module's IAVL tree,
// and that tree's root in the app hash. A port of cosmos/ics23 (Go,
// v0.11) for the two tree shapes the SDK uses, and of the SDK store's
// own check of the two steps; clients/testdata/lightclient.json holds it
// to both.

import { sha256 } from "@noble/hashes/sha2.js";
import { base64 } from "@scure/base";
import { LightClientError, compareBytes, concatBytes, equalBytes } from "./tendermint.js";

const invalid = (message: string): never => {
  throw new LightClientError("invalid_proof", message);
};

interface LeafOp {
  hash: number;
  prehashKey: number;
  prehashValue: number;
  length: number;
  prefix: Uint8Array;
}

interface InnerOp {
  hash: number;
  prefix: Uint8Array;
  suffix: Uint8Array;
}

interface ExistenceProof {
  key: Uint8Array;
  value: Uint8Array;
  leaf?: LeafOp;
  path: InnerOp[];
}

interface NonExistenceProof {
  key: Uint8Array;
  left?: ExistenceProof;
  right?: ExistenceProof;
}

interface CommitmentProof {
  exist?: ExistenceProof;
  nonexist?: NonExistenceProof;
}

/** The shape a tree's proofs must have, so a proof can't pass an inner node off as a leaf. */
interface Spec {
  iavl: boolean;
  minPrefix: number;
  maxPrefix: number;
  childSize: number;
}

// HashOp SHA256 = 1, NO_HASH = 0; LengthOp VAR_PROTO = 1. Both specs: a
// leaf is sha256(prefix | len(key) | key | len(sha256(value)) | sha256(value)),
// an inner node sha256(prefix | child | suffix), two children.
const SHA256 = 1;
const NO_HASH = 0;
const VAR_PROTO = 1;
/** One module's store: an IAVL tree. */
const IAVL_SPEC: Spec = { iavl: true, minPrefix: 4, maxPrefix: 12, childSize: 33 };
/** The stores' roots under the app hash: a simple Merkle tree. */
const SIMPLE_SPEC: Spec = { iavl: false, minPrefix: 1, maxPrefix: 1, childSize: 32 };
const MAX_DEPTH = 128;

/** One decoded message: its length-delimited fields and its numbers, by field number. */
interface Message {
  bytes: Map<number, Uint8Array[]>;
  nums: Map<number, number>;
}

/**
 * Reads one protobuf message of a proof, strictly: fields maps each known
 * field to its wire type (0 a number, 2 length-delimited) and repeated
 * names the one field that may come more than once. Go's decoder refuses
 * a cut-off message, field number 0 and a known field in another wire
 * type; this one also refuses a field given twice (Go merges them) and
 * numbers past 32 bits (Go truncates them), so whatever is read here, Go
 * reads the same.
 */
function readMessage(buf: Uint8Array, fields: Record<number, 0 | 2>, repeated = -1): Message {
  const out: Message = { bytes: new Map(), nums: new Map() };
  let i = 0;
  const varint = (): bigint => {
    let x = 0n;
    for (let n = 0; ; n++) {
      if (i >= buf.length) invalid("the proof is cut short");
      if (n >= 10) invalid("a number in the proof is too long");
      const b = buf[i++];
      x |= BigInt(b & 0x7f) << BigInt(7 * n);
      if ((b & 0x80) === 0) return BigInt.asUintN(64, x);
    }
  };
  while (i < buf.length) {
    const key = varint();
    if (key >= 1n << 32n) invalid("a field number in the proof is too large");
    const field = Number(key >> 3n);
    const wire = Number(key & 7n);
    if (field === 0) invalid("the proof has a field numbered 0");
    const want = fields[field];
    if (want !== undefined && want !== wire) invalid(`field ${field} of the proof is of the wrong kind`);
    if (want !== undefined && field !== repeated && (out.bytes.has(field) || out.nums.has(field))) invalid(`field ${field} of the proof is given twice`);
    if (wire === 0) {
      const v = varint();
      if (want === undefined) continue;
      if (v >= 1n << 31n) invalid(`field ${field} of the proof is out of range`);
      out.nums.set(field, Number(v));
    } else if (wire === 2) {
      const len = varint();
      if (len > BigInt(buf.length - i)) invalid("the proof is cut short");
      const value = buf.subarray(i, i + Number(len));
      i += Number(len);
      if (want === undefined) continue;
      out.bytes.set(field, [...(out.bytes.get(field) ?? []), value]);
    } else if (wire === 1 || wire === 5) {
      i += wire === 1 ? 8 : 4;
      if (i > buf.length) invalid("the proof is cut short");
    } else {
      invalid(`the proof has a field of kind ${wire}`);
    }
  }
  return out;
}

const bytesOf = (m: Message, n: number): Uint8Array => m.bytes.get(n)?.[0] ?? new Uint8Array();
const enumOf = (m: Message, n: number): number => m.nums.get(n) ?? 0;

function decodeExistence(buf: Uint8Array): ExistenceProof {
  const f = readMessage(buf, { 1: 2, 2: 2, 3: 2, 4: 2 }, 4);
  // A field that is there but empty is still there: an empty leaf is a leaf, and refused as one.
  const leafBytes = f.bytes.get(3)?.[0];
  let leaf: LeafOp | undefined;
  if (leafBytes) {
    const l = readMessage(leafBytes, { 1: 0, 2: 0, 3: 0, 4: 0, 5: 2 });
    leaf = { hash: enumOf(l, 1), prehashKey: enumOf(l, 2), prehashValue: enumOf(l, 3), length: enumOf(l, 4), prefix: bytesOf(l, 5) };
  }
  const path = (f.bytes.get(4) ?? []).map((x): InnerOp => {
    const i = readMessage(x, { 1: 0, 2: 2, 3: 2 });
    return { hash: enumOf(i, 1), prefix: bytesOf(i, 2), suffix: bytesOf(i, 3) };
  });
  return { key: bytesOf(f, 1), value: bytesOf(f, 2), leaf, path };
}

function decodeProof(buf: Uint8Array): CommitmentProof {
  const f = readMessage(buf, { 1: 2, 2: 2, 3: 2, 4: 2 });
  // Batch and compressed proofs (3 and 4): the SDK's stores don't give them.
  if (f.bytes.has(3) || f.bytes.has(4)) invalid("a batch or compressed proof: not what a store gives");
  const exist = f.bytes.get(1)?.[0];
  const non = f.bytes.get(2)?.[0];
  if (exist && non) invalid("a proof of both existence and absence");
  if (exist) return { exist: decodeExistence(exist) };
  if (non) {
    const n = readMessage(non, { 1: 2, 2: 2, 3: 2 });
    const left = n.bytes.get(2)?.[0];
    const right = n.bytes.get(3)?.[0];
    return { nonexist: { key: bytesOf(n, 1), left: left ? decodeExistence(left) : undefined, right: right ? decodeExistence(right) : undefined } };
  }
  return invalid("not an existence or non-existence proof");
}

function lengthPrefix(n: number): Uint8Array {
  const out: number[] = [];
  while (n >= 0x80) {
    out.push((n & 0x7f) | 0x80);
    n >>>= 7;
  }
  out.push(n);
  return Uint8Array.from(out);
}

/**
 * IAVL nodes begin with three varints (height, size, version); a leaf has
 * nothing after them, an inner node one child-length byte or a whole
 * 34-byte left child. ics23's validateIavlOps.
 */
function checkIavlPrefix(prefix: Uint8Array, layer: number): void {
  let at = 0;
  const values: bigint[] = [];
  for (let i = 0; i < 3; i++) {
    let x = 0n;
    let shift = 0n;
    for (let n = 0; ; n++) {
      if (at >= prefix.length || n >= 10) invalid("a node's prefix is cut short");
      const b = prefix[at++];
      x |= BigInt(b & 0x7f) << shift;
      if ((b & 0x80) === 0) {
        // Go's binary.ReadVarint: a tenth byte above 1 no longer fits 64 bits.
        if (n === 9 && b > 1) invalid("a number in a node's prefix is too large");
        break;
      }
      shift += 7n;
    }
    const v = (x >> 1n) ^ -(x & 1n); // zigzag, as Go's binary.ReadVarint
    if (v < 0n) invalid("a node's prefix holds a negative number");
    values.push(v);
  }
  if (values[0] < BigInt(layer)) invalid("a node's height is below its place in the proof");
  const rest = prefix.length - at;
  if (layer === 0 ? rest !== 0 : rest !== 1 && rest !== 34) invalid("a node's prefix has the wrong length");
}

function checkExistence(spec: Spec, p: ExistenceProof): void {
  const leaf = p.leaf ?? invalid("an existence proof has no leaf");
  if (spec.iavl) checkIavlPrefix(leaf.prefix, 0);
  if (leaf.hash !== SHA256 || leaf.prehashKey !== NO_HASH || leaf.prehashValue !== SHA256 || leaf.length !== VAR_PROTO) invalid("the leaf isn't hashed as this store hashes leaves");
  if (leaf.prefix.length === 0 || leaf.prefix[0] !== 0) invalid("the leaf doesn't begin as a leaf");
  if (p.path.length > MAX_DEPTH) invalid("the proof is too deep");
  for (const [i, inner] of p.path.entries()) {
    if (inner.hash !== SHA256) invalid("an inner node isn't hashed with SHA-256");
    if (spec.iavl) checkIavlPrefix(inner.prefix, i + 1);
    if (inner.prefix.length > 0 && inner.prefix[0] === 0) invalid("an inner node begins as a leaf");
    if (inner.prefix.length < spec.minPrefix) invalid("an inner node's prefix is too short");
    if (inner.prefix.length > spec.maxPrefix + spec.childSize) invalid("an inner node's prefix is too long");
    if (inner.suffix.length % spec.childSize !== 0) invalid("an inner node's suffix is malformed");
  }
}

function rootOf(p: ExistenceProof): Uint8Array {
  if (p.key.length === 0) invalid("a leaf needs a key");
  if (p.value.length === 0) invalid("a leaf needs a value");
  const valueHash = sha256(p.value);
  let node = sha256(concatBytes(p.leaf!.prefix, lengthPrefix(p.key.length), p.key, lengthPrefix(valueHash.length), valueHash));
  for (const inner of p.path) node = sha256(concatBytes(inner.prefix, node, inner.suffix));
  return node;
}

/** The root of the tree in which key holds value, or a throw if the proof doesn't show it. */
function verifyExistence(spec: Spec, p: ExistenceProof, key: Uint8Array, value: Uint8Array): Uint8Array {
  checkExistence(spec, p);
  if (!equalBytes(p.key, key)) invalid("the proof is for another key");
  if (!equalBytes(p.value, value)) invalid("the proof is for another value");
  return rootOf(p);
}

// Which child an inner node's proven child is: by how much sits before it
// (the node's own prefix, plus the left child when the proven one is right).
function branchOf(spec: Spec, op: InnerOp): number {
  for (let branch = 0; branch < 2; branch++) {
    if (hasPadding(spec, op, branch)) return branch;
  }
  return -1;
}

function hasPadding(spec: Spec, op: InnerOp, branch: number): boolean {
  const before = branch * spec.childSize;
  return op.prefix.length >= before + spec.minPrefix && op.prefix.length <= before + spec.maxPrefix && op.suffix.length === (1 - branch) * spec.childSize;
}

const allOnBranch = (spec: Spec, path: InnerOp[], branch: number): boolean => path.every((op) => hasPadding(spec, op, branch));

/** Whether left and right are next to each other in the tree: nothing can sit between them. */
function areNeighbours(spec: Spec, left: InnerOp[], right: InnerOp[]): boolean {
  let l = left.length - 1;
  let r = right.length - 1;
  // Drop the part of the two paths that is shared, from the root down.
  while (l >= 0 && r >= 0 && equalBytes(left[l].prefix, right[r].prefix) && equalBytes(left[l].suffix, right[r].suffix)) {
    l--;
    r--;
  }
  if (l < 0 || r < 0) return false;
  // Where they part, left goes left and right goes right...
  const lb = branchOf(spec, left[l]);
  const rb = branchOf(spec, right[r]);
  if (lb < 0 || rb < 0 || rb !== lb + 1) return false;
  // ...and below that, left keeps right and right keeps left.
  return allOnBranch(spec, left.slice(0, l), 1) && allOnBranch(spec, right.slice(0, r), 0);
}

/** The root of the tree that has no key, or a throw if the proof doesn't show that. */
function verifyNonExistence(spec: Spec, p: NonExistenceProof, key: Uint8Array): Uint8Array {
  const { left, right } = p;
  if (!left && !right) invalid("an absence proof needs a neighbour");
  for (const n of [left, right]) {
    // ICS-23 can't hash a leaf with an empty value, so a neighbour that
    // has one can't be checked: the absence can't be proven (to the Go
    // verifier either).
    if (n && n.value.length === 0) {
      throw new LightClientError("unprovable_absence", "the neighbouring key in the store has an empty value, which ICS-23 can't prove: this absence can't be verified");
    }
  }
  const root = verifyExistence(spec, (left ?? right)!, (left ?? right)!.key, (left ?? right)!.value);
  if (left && right && !equalBytes(verifyExistence(spec, right, right.key, right.value), root)) invalid("the two neighbours are from different trees");
  if (right && compareBytes(key, right.key) >= 0) invalid("the key is not before its right neighbour");
  if (left && compareBytes(key, left.key) <= 0) invalid("the key is not after its left neighbour");
  if (!left) {
    if (!allOnBranch(spec, right!.path, 0)) invalid("with no left neighbour, the right one must be the first key");
  } else if (!right) {
    if (!allOnBranch(spec, left.path, 1)) invalid("with no right neighbour, the left one must be the last key");
  } else if (!areNeighbours(spec, left.path, right.path)) {
    invalid("the two neighbours are not next to each other");
  }
  return root;
}

/** One step of a store proof, as abci_query returns it (proofOps.ops). */
export interface ProofOp {
  type: string;
  key: Uint8Array;
  data: Uint8Array;
}

/** What a node answered for one key of one store, with its proof. */
export interface StoreProof {
  /** The height of the state read: proven by the app hash in the header at height+1. */
  height: number;
  key: Uint8Array;
  /** Empty when the key holds nothing. */
  value: Uint8Array;
  ops: ProofOp[];
}

/** Reads the `response` of an abci_query made with prove=true. */
export function parseStoreProof(response: unknown): StoreProof {
  if (typeof response !== "object" || response === null) invalid("the response is not an object");
  const r = response as Record<string, unknown>;
  if ((r.code ?? 0) !== 0) invalid(`the node answered with an error: ${String(r.log ?? r.code)}`);
  const b64 = (v: unknown, what: string): Uint8Array => {
    if (v === null || v === undefined || v === "") return new Uint8Array();
    if (typeof v !== "string") invalid(`${what} is not base64`);
    try {
      return base64.decode(v as string);
    } catch {
      return invalid(`${what} is not base64`);
    }
  };
  const proofOps = r.proofOps as { ops?: unknown } | null | undefined;
  if (!proofOps || !Array.isArray(proofOps.ops)) invalid("the node gave no proof");
  const ops = (proofOps!.ops as unknown[]).map((raw, i): ProofOp => {
    if (typeof raw !== "object" || raw === null) invalid(`proof step ${i} is not an object`);
    const o = raw as Record<string, unknown>;
    if (typeof o.type !== "string") invalid(`proof step ${i} has no type`);
    return { type: o.type as string, key: b64(o.key, `proof step ${i} key`), data: b64(o.data, `proof step ${i}`) };
  });
  const height = typeof r.height === "string" && /^[0-9]{1,16}$/.test(r.height) ? Number(r.height) : invalid("the response has no height");
  return { height, key: b64(r.key, "key"), value: b64(r.value, "value"), ops };
}

/**
 * Checks what a node answered for key in the store named store against
 * appHash (the app hash in the header one above the proof's height):
 * that the key holds proof.value there, or, when the value is empty, that
 * the key holds nothing. Throws a LightClientError ("invalid_proof", or
 * "unprovable_absence") otherwise. Two steps, as the SDK's store checks
 * them: the key in the module's IAVL tree, then that tree's root, under
 * the store's name, in the app hash.
 */
export function verifyStoreProof(appHash: Uint8Array, store: string, key: Uint8Array, proof: StoreProof): void {
  if (appHash.length !== 32) invalid("the app hash is not 32 bytes");
  if (key.length === 0) invalid("an empty key");
  if (!equalBytes(proof.key, key)) invalid("the node answered for another key");
  if (proof.ops.length !== 2 || proof.ops[0].type !== "ics23:iavl" || proof.ops[1].type !== "ics23:simple") invalid("the proof is not a store proof (an IAVL step, then the app hash step)");
  const storeName = new TextEncoder().encode(store);
  if (!equalBytes(proof.ops[0].key, key)) invalid("the proof's first step is for another key");
  if (!equalBytes(proof.ops[1].key, storeName)) invalid(`the proof is not for the ${store} store`);

  const inStore = decodeProof(proof.ops[0].data);
  let storeRoot: Uint8Array;
  if (proof.value.length > 0) {
    storeRoot = verifyExistence(IAVL_SPEC, inStore.exist ?? invalid("the node gave a value with a proof of absence"), key, proof.value);
  } else {
    storeRoot = verifyNonExistence(IAVL_SPEC, inStore.nonexist ?? invalid("the node gave no value, and no proof of absence"), key);
  }
  const inApp = decodeProof(proof.ops[1].data);
  const root = verifyExistence(SIMPLE_SPEC, inApp.exist ?? invalid("the app hash step is not an existence proof"), storeName, storeRoot);
  if (!equalBytes(root, appHash)) invalid("the proof leads to another app hash");
}
