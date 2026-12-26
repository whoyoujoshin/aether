// A light client for Aether (docs/LIGHT-CLIENT.md): from one trusted
// header, it checks what a node says against the chain's own signatures.
//
//   const light = await LightClient.create({
//     rpc: "https://rpc.aethchain.org",
//     trust: { height: 300000, hash: "…" },   // from a source you trust
//   });
//   const uaeth = await light.verifyBalance("aether1…");
//
// Headers: more than two thirds of the validators' power signed each one
// (ed25519; only precommits for the block count, never nil ones), and
// validator-set changes are followed by skipping and bisection, as
// CometBFT's light client does. State: balances, an account's stored
// ML-DSA-44 key and its rotation record are proven against the app hash
// with ICS-23 proofs. The node is only ever a source of data to check.

import { sha256 } from "@noble/hashes/sha2.js";
import { base64 } from "@scure/base";
import { Writer, first, readFields, text } from "./proto.js";
import { Rpc, RpcError } from "./rpc.js";
import { addressBytes } from "./keys.js";
import { decodeAccountPubKey, decodeRotation, type Rotation } from "./rotation.js";
import { DENOM } from "./amount.js";
import { DEFAULT_NETWORK } from "./networks.js";
import { parseStoreProof, verifyStoreProof, type StoreProof } from "./ics23.js";
import {
  LightClientError, concatBytes, equalBytes, fromHex, headerExpired, headerHash, parseLightBlock, parseValidators, toHex,
  validateLightBlock, validatorsHash, verifyCommitLight, verifyLightBlock, type LightBlock,
} from "./tendermint.js";
import { decodeMsgResponses, decodeTxBody, parseBlockResults, parseTxProof, resultsHash, verifyTxProof } from "./txProof.js";
import {
  verifyBond, verifyEscrow, verifyEscrowCreated, verifyEscrowSettlement, verifyJobOutcome, verifyNotarization, verifyPayment,
  type CreatedEscrow, type JobOutcomeEvidence, type NotarizationOptions, type NotaryReceipt, type PaymentWanted, type ReceiptSource, type StateSnapshot,
  type VerifiedBond, type VerifiedEscrowState, type VerifiedJobOutcome, type VerifiedNotarization, type VerifiedPayment, type VerifiedSettlement, type VerifiedTx,
} from "./receipts.js";

/** Where a light client gets blocks and proofs: a node, never trusted. */
export interface LightProvider {
  /** The height of the node's newest block. */
  latestHeight(): Promise<number>;
  /** The header, commit and validator set at height. */
  lightBlock(height: number): Promise<LightBlock>;
  /** The value under key in a module's store at height, with its proof. */
  storeProof(store: string, key: Uint8Array, height: number): Promise<StoreProof>;
  /**
   * The node's answer to /tx with prove=true for the transaction with this
   * hash (upper-case hex), as the RPC returns it; undefined when the node
   * says it has none. Needed for verifyTx and what builds on it.
   */
  txProof?(hash: string): Promise<unknown | undefined>;
  /** The node's answer to /block_results at height, as the RPC returns it. */
  blockResults?(height: number): Promise<unknown>;
}

/** A node's CometBFT RPC as a provider: /commit, /validators and abci_query with prove=true. */
export class RpcLightProvider implements LightProvider {
  readonly rpc: Rpc;

  constructor(rpc: Rpc | string, fetchImpl?: typeof fetch) {
    this.rpc = typeof rpc === "string" ? new Rpc(rpc, fetchImpl) : rpc;
  }

  latestHeight(): Promise<number> {
    return this.rpc.latestHeight();
  }

  async lightBlock(height: number): Promise<LightBlock> {
    const commit = await this.rpc.call<unknown>("commit", { height: String(height) });
    const pages: unknown[] = [];
    for (let page = 1, got = 0; ; page++) {
      const r = await this.rpc.call<unknown>("validators", { height: String(height), page: String(page), per_page: "100" });
      const parsed = parseValidators(r);
      pages.push(r);
      got += parsed.validators.length;
      if (got >= parsed.total || parsed.validators.length === 0) break;
    }
    return parseLightBlock(commit, ...pages);
  }

  async storeProof(store: string, key: Uint8Array, height: number): Promise<StoreProof> {
    const r = await this.rpc.call<{ response: unknown }>("abci_query", { path: `/store/${store}/key`, data: toHex(key), height: String(height), prove: true });
    return parseStoreProof(r.response);
  }

  async txProof(hash: string): Promise<unknown | undefined> {
    try {
      return await this.rpc.call<unknown>("tx", { hash: base64.encode(fromHex(hash)), prove: true });
    } catch (e) {
      if (e instanceof RpcError && /not found/i.test(e.message)) return undefined;
      throw e;
    }
  }

  blockResults(height: number): Promise<unknown> {
    return this.rpc.call<unknown>("block_results", { height: String(height) });
  }
}

/** A header the client has verified. */
export interface TrustedHeader {
  height: number;
  /** The header's hash, upper-case hex. */
  hash: string;
  /** The block's time, Unix seconds. */
  time: number;
  /** The state root after the block before this one, upper-case hex. */
  appHash: string;
  chainId: string;
}

/** An account as x/auth stores it, proven. */
export interface VerifiedAccount {
  /** The account's type: "/cosmos.auth.v1beta1.BaseAccount", or a module account. */
  typeUrl: string;
  /** The ML-DSA-44 key stored on it: what signs for it. Undefined until it has signed once (then the address's own key signs). */
  pubKey?: Uint8Array;
  accountNumber: bigint;
  sequence: bigint;
}

/** An account's rotation record (x/accountauth), proven: what the chain itself keeps, without the node's additions. */
export type VerifiedRotation = Omit<Rotation, "currentPubkey" | "active" | "delayBlocks">;

export interface LightClientOptions {
  /** The chain; aether-1 unless given. */
  chainId?: string;
  /** A node's RPC URL (aether-1's public RPC unless chainId or provider says otherwise), or... */
  rpc?: string;
  /** ...any other source of blocks and proofs. */
  provider?: LightProvider;
  fetch?: typeof fetch;
  /**
   * The header to start from, from a source you trust (a block explorer you
   * trust, your own node, a release note): everything else follows from it.
   */
  trust: { height: number; hash: string | Uint8Array };
  /**
   * How long a verified header is trusted, in seconds: within it, validators
   * who signed it can still be held to account for signing another. A day by
   * default; keep it under the chain's evidence window (48 h on aether-1).
   */
  trustingPeriodSeconds?: number;
  /** How far ahead of this machine's clock a header may be, in seconds (10 by default). */
  maxClockDriftSeconds?: number;
  /**
   * If set, state reads refuse a newest header older than this many seconds:
   * a node can't answer from an old block. Off by default (the chain's blocks
   * stop when its validators do).
   */
  maxHeaderAgeSeconds?: number;
  /** The clock, Unix seconds (this machine's unless given). */
  now?: () => number;
}

export const DEFAULT_TRUSTING_PERIOD_SECONDS = 24 * 3600;
export const DEFAULT_MAX_CLOCK_DRIFT_SECONDS = 10;
/** How many headers a backwards walk may take, one request each. */
export const MAX_BACKWARD_STEPS = 2000;
const MAX_STORED = 500;

const BASE_ACCOUNT = "/cosmos.auth.v1beta1.BaseAccount";
const MODULE_ACCOUNT = "/cosmos.auth.v1beta1.ModuleAccount";

/** x/bank's key for an address's balance of a denom, in the "bank" store. */
export function balanceStoreKey(address: string, denom: string): Uint8Array {
  const addr = addressBytes(address);
  if (denom.length === 0) throw new Error("a balance needs a denom");
  return concatBytes(Uint8Array.of(2, addr.length), addr, new TextEncoder().encode(denom));
}

/** x/auth's key for an account, in the "acc" store. */
export function accountStoreKey(address: string): Uint8Array {
  return concatBytes(Uint8Array.of(1), addressBytes(address));
}

/** x/accountauth's key for an account's rotation record, in the "accountauth" store. */
export function rotationStoreKey(address: string): Uint8Array {
  return concatBytes(new TextEncoder().encode("rotation/"), addressBytes(address));
}

/** A balance as x/bank stores it: the amount in decimal digits; nothing stored is zero. */
export function decodeStoredBalance(value: Uint8Array): bigint {
  if (value.length === 0) return 0n;
  const s = text(value);
  if (!/^[0-9]{1,78}$/.test(s)) throw new LightClientError("malformed", "the stored balance is not a number");
  return BigInt(s);
}

/** An account as x/auth stores it (an Any holding a BaseAccount or a module account); undefined when nothing is stored. */
export function decodeStoredAccount(value: Uint8Array): VerifiedAccount | undefined {
  if (value.length === 0) return undefined;
  const any = readFields(value);
  const typeUrl = text(first(any, 1)?.bytes);
  let base = first(any, 2)?.bytes ?? new Uint8Array();
  if (typeUrl === MODULE_ACCOUNT) base = first(readFields(base), 1)?.bytes ?? new Uint8Array();
  else if (typeUrl !== BASE_ACCOUNT) throw new LightClientError("malformed", `an account of type ${typeUrl || "unknown"}`);
  const f = readFields(base);
  // The same reading as a Query/AccountInfo answer: a key that isn't ML-DSA-44 is an error, never "no key".
  const pubKey = decodeAccountPubKey(new Writer().message(1, base).finish());
  return { typeUrl, pubKey, accountNumber: first(f, 3)?.varint ?? 0n, sequence: first(f, 4)?.varint ?? 0n };
}

/** A rotation record as x/accountauth stores it; nothing stored is a record of zeros. */
export function decodeStoredRotation(value: Uint8Array): VerifiedRotation {
  const { currentPubkey: _c, active: _a, delayBlocks: _d, ...rest } = decodeRotation(new Writer().message(1, value).finish());
  return rest;
}

export class LightClient implements ReceiptSource {
  readonly chainId: string;
  readonly provider: LightProvider;
  private readonly trustingPeriodSeconds: number;
  private readonly maxClockDriftSeconds: number;
  private readonly maxHeaderAgeSeconds?: number;
  private readonly clock: () => number;
  /** Every verified block, by height. */
  private readonly store = new Map<number, LightBlock>();
  private highest = 0;
  private lowest = 0;

  private constructor(opts: LightClientOptions) {
    this.chainId = opts.chainId ?? DEFAULT_NETWORK.chainId;
    const rpc = opts.rpc ?? (this.chainId === DEFAULT_NETWORK.chainId ? DEFAULT_NETWORK.rpc : undefined);
    if (!opts.provider && !rpc) throw new Error("a light client needs an rpc URL or a provider");
    this.provider = opts.provider ?? new RpcLightProvider(rpc!, opts.fetch);
    this.trustingPeriodSeconds = opts.trustingPeriodSeconds ?? DEFAULT_TRUSTING_PERIOD_SECONDS;
    this.maxClockDriftSeconds = opts.maxClockDriftSeconds ?? DEFAULT_MAX_CLOCK_DRIFT_SECONDS;
    this.maxHeaderAgeSeconds = opts.maxHeaderAgeSeconds;
    this.clock = opts.now ?? (() => Date.now() / 1000);
    if (!(this.trustingPeriodSeconds > 0)) throw new Error("the trusting period must be positive");
  }

  /**
   * Starts from opts.trust: fetches that block, and checks that it has the
   * trusted hash, is sound and signed by its own validators, and is still
   * inside the trusting period.
   */
  static async create(opts: LightClientOptions): Promise<LightClient> {
    const c = new LightClient(opts);
    const want = typeof opts.trust.hash === "string" ? fromHex(opts.trust.hash) : opts.trust.hash;
    if (want.length !== 32) throw new Error("the trusted hash must be 32 bytes");
    if (!Number.isSafeInteger(opts.trust.height) || opts.trust.height < 1) throw new Error("the trusted height must be a positive integer");
    const block = await c.fetch(opts.trust.height);
    validateLightBlock(c.chainId, block);
    if (!equalBytes(headerHash(block.header), want)) {
      throw new LightClientError("trusted_hash_mismatch", `the node's block at ${opts.trust.height} hashes to ${toHex(headerHash(block.header))}, not the trusted ${toHex(want)}`);
    }
    if (!equalBytes(block.header.validatorsHash, validatorsHash(block.validators))) {
      throw new LightClientError("validators_hash_mismatch", `the validators handed over for ${opts.trust.height} are not the ones its header names`);
    }
    verifyCommitLight(c.chainId, block.validators, block.commit);
    if (headerExpired(block.header, c.trustingPeriodSeconds, c.clock())) {
      throw new LightClientError("trust_expired", `the trusted header at ${opts.trust.height} is older than the trusting period: start from a newer one`);
    }
    c.keep(block);
    return c;
  }

  /** The newest header verified so far. */
  latestTrusted(): TrustedHeader {
    return this.describe(this.store.get(this.highest)!);
  }

  /**
   * Verifies the header at height (the node's newest when omitted) and
   * returns it. Above the newest trusted header it skips ahead, verifying
   * blocks in between only where the validators changed too much to skip
   * (bisection); below the oldest it walks back by the hash each header
   * keeps of the one before. Throws a LightClientError when the node's
   * blocks don't hold up; nothing unverified is ever kept.
   */
  async verifyHeader(height?: number): Promise<TrustedHeader> {
    const target = height ?? (await this.provider.latestHeight());
    if (!Number.isSafeInteger(target) || target < 1) throw new Error("the height must be a positive integer");
    return this.describe(await this.verified(target));
  }

  /**
   * address's balance of denom (uaeth by default), in base units, proven
   * against the newest header: the state one block below the node's tip.
   */
  async verifyBalance(address: string, denom: string = DENOM): Promise<bigint> {
    return decodeStoredBalance(await this.provenValue("bank", balanceStoreKey(address, denom)));
  }

  /**
   * The ML-DSA-44 key stored on the account, proven: what signs for it
   * after a rotation. Undefined when the account doesn't exist or has never
   * signed (then the key its address hashes from signs).
   */
  async verifyAccountKey(address: string): Promise<Uint8Array | undefined> {
    return (await this.verifyAccount(address))?.pubKey;
  }

  /** The account as stored (key, number, sequence), proven; undefined when it doesn't exist. */
  async verifyAccount(address: string): Promise<VerifiedAccount | undefined> {
    return decodeStoredAccount(await this.provenValue("acc", accountStoreKey(address)));
  }

  /** The account's rotation record, proven: nonces, recovery set, and any key change waiting to apply. */
  async verifyRotation(address: string): Promise<VerifiedRotation> {
    return decodeStoredRotation(await this.provenValue("accountauth", rotationStoreKey(address)));
  }

  /**
   * The value under key in a module's store, proven against the newest
   * header (empty when the key holds nothing): for state this client has no
   * reader for. The proof is of the state at the height below that header.
   */
  async provenValue(store: string, key: Uint8Array): Promise<Uint8Array> {
    return (await this.stateSnapshot()).get(store, key);
  }

  /**
   * The state one block below the node's newest block, once that block is
   * verified: every value read from one snapshot is proven against the
   * same app hash, so they are of the same block.
   */
  async stateSnapshot(): Promise<StateSnapshot> {
    const tip = await this.verified(await this.provider.latestHeight());
    if (tip.header.height < 2) throw new LightClientError("no_state_yet", "the chain has no block above the first yet");
    if (this.maxHeaderAgeSeconds !== undefined && Number(tip.header.time / 1_000_000_000n) + this.maxHeaderAgeSeconds < this.clock()) {
      throw new LightClientError("stale_header", `the node's newest block (${tip.header.height}) is older than ${this.maxHeaderAgeSeconds} s`);
    }
    // The app hash in a header is the state after the block before it.
    const at = tip.header.height - 1;
    return {
      height: at,
      get: async (store: string, key: Uint8Array): Promise<Uint8Array> => {
        const proof = await this.provider.storeProof(store, key, at);
        if (proof.height !== at) throw new LightClientError("wrong_height", `asked for a proof at ${at}, got one at ${proof.height}`);
        verifyStoreProof(tip.header.appHash, store, key, proof);
        return proof.value;
      },
    };
  }

  // ---- transactions and what they prove (docs/VERIFIED-RECEIPTS.md)

  /**
   * Proves the transaction with this hash is in a block and what its
   * result was. The node's Merkle proof is checked against the data hash
   * of the verified header at the transaction's height; the block's
   * results (of which the proof's index picks one) against the
   * last-results hash of the verified header one above. Headers commit to
   * a result's code, data and gas only: events and logs are not proven,
   * and not returned.
   *
   * Throws a LightClientError: "tx_not_found" (the node says it has none;
   * a node can withhold), "result_not_final" (the transaction is in the
   * node's newest block: its result is in no header yet, ask again a block
   * later), "tx_hash_mismatch", "data_hash_mismatch", "invalid_tx_proof",
   * "wrong_height", "results_count_mismatch", "results_hash_mismatch", or
   * whatever the headers were refused for.
   */
  async verifyTx(hash: string): Promise<VerifiedTx> {
    const want = fromHex(hash);
    if (want.length !== 32) throw new Error("a transaction hash is 32 bytes of hex");
    const p = this.provider;
    if (!p.txProof || !p.blockResults) throw new Error("this light client's provider can't fetch transaction proofs (txProof, blockResults)");
    const raw = await p.txProof(toHex(want));
    if (raw === undefined || raw === null) throw new LightClientError("tx_not_found", `the node has no transaction ${toHex(want)}`);
    const proof = parseTxProof(raw);
    if (!equalBytes(sha256(proof.tx), want)) throw new LightClientError("tx_hash_mismatch", "the node answered with another transaction");
    if (proof.height + 1 > (await p.latestHeight())) {
      throw new LightClientError("result_not_final", `the transaction is in the node's newest block (${proof.height}): its result is proven by the next block's header`);
    }
    const block = await this.verified(proof.height);
    const next = await this.verified(proof.height + 1);
    verifyTxProof(block.header.dataHash, proof);
    const results = parseBlockResults(await p.blockResults(proof.height));
    if (results.height !== proof.height) throw new LightClientError("wrong_height", `asked for the results of block ${proof.height}, got those of ${results.height}`);
    // The proof alone doesn't fix how many transactions the block has (the
    // last of five proves like the second of two); the results do, and
    // the next header fixes the results.
    if (BigInt(results.results.length) !== proof.total) {
      throw new LightClientError("results_count_mismatch", `the proof is of a block of ${proof.total} transactions, the results are of ${results.results.length}`);
    }
    if (!equalBytes(resultsHash(results.results), next.header.lastResultsHash)) {
      throw new LightClientError("results_hash_mismatch", `the results the node gave for block ${proof.height} are not the ones the next header names`);
    }
    const result = results.results[Number(proof.index)];
    const body = decodeTxBody(proof.tx);
    return {
      hash: toHex(want), height: proof.height, index: Number(proof.index), time: Number(block.header.time / 1_000_000_000n),
      code: result.code, data: result.data, gasWanted: result.gasWanted, gasUsed: result.gasUsed,
      tx: proof.tx, memo: body.memo, timeoutHeight: body.timeoutHeight, messages: body.messages,
      responses: result.code === 0 && result.data.length > 0 ? decodeMsgResponses(result.data) : [],
    };
  }

  /**
   * Proves the transaction txHash paid want.to at least want.amount (with
   * want.memo, from want.from, when given): what a seller needs before it
   * serves. Throws a ReceiptError ("tx_failed", "no_payment",
   * "memo_mismatch", "underpaid") when the transaction is real and isn't
   * that payment, a LightClientError when the node's evidence doesn't hold.
   */
  verifyPayment(txHash: string, want: PaymentWanted): Promise<VerifiedPayment> {
    return verifyPayment(this, txHash, want);
  }

  /** Checks a notary receipt (docs/NOTARY.md): its path, and its anchoring transaction proven in a block. */
  verifyNotarization(receipt: NotaryReceipt | string, opts?: NotarizationOptions): Promise<VerifiedNotarization> {
    return verifyNotarization(this, receipt, opts);
  }

  /** An escrow as the chain's state holds it now, proven: open with its terms, or gone. */
  verifyEscrow(id: bigint | number): Promise<VerifiedEscrowState> {
    return verifyEscrow(this, id);
  }

  /** The escrows the transaction txHash made, each with the id the chain gave it. */
  verifyEscrowCreated(txHash: string): Promise<CreatedEscrow[]> {
    return verifyEscrowCreated(this, txHash);
  }

  /** How the transaction txHash settled escrow id: released or refunded, and by whom. */
  verifyEscrowSettlement(txHash: string, id: bigint | number): Promise<VerifiedSettlement> {
    return verifyEscrowSettlement(this, txHash, id);
  }

  /** A job board hire and how it ended, from the hire's transaction and either its settling transaction or the chain's state. */
  verifyJobOutcome(evidence: JobOutcomeEvidence): Promise<VerifiedJobOutcome> {
    return verifyJobOutcome(this, evidence);
  }

  /** A seller's bond as the chain holds it now, proven. */
  verifyBond(id: bigint | number, seller?: string): Promise<VerifiedBond> {
    return verifyBond(this, id, seller);
  }

  // ---- headers

  private describe(b: LightBlock): TrustedHeader {
    return { height: b.header.height, hash: toHex(headerHash(b.header)), time: Number(b.header.time / 1_000_000_000n), appHash: toHex(b.header.appHash), chainId: b.header.chainId };
  }

  private keep(b: LightBlock): void {
    const h = b.header.height;
    this.store.set(h, b);
    if (h > this.highest) this.highest = h;
    if (this.lowest === 0 || h < this.lowest) this.lowest = h;
    // Keep the newest and drop the oldest beyond the limit.
    if (this.store.size > MAX_STORED) {
      const heights = [...this.store.keys()].sort((x, y) => x - y);
      for (const old of heights.slice(0, heights.length - MAX_STORED)) this.store.delete(old);
      this.lowest = heights[heights.length - MAX_STORED];
    }
  }

  private async fetch(height: number): Promise<LightBlock> {
    const b = await this.provider.lightBlock(height);
    if (b.header.height !== height) throw new LightClientError("wrong_height", `asked for the block at ${height}, got ${b.header.height}`);
    return b;
  }

  private options() {
    return { trustingPeriodSeconds: this.trustingPeriodSeconds, now: this.clock(), maxClockDriftSeconds: this.maxClockDriftSeconds };
  }

  private async verified(target: number): Promise<LightBlock> {
    const have = this.store.get(target);
    if (have) return have;
    if (target < this.lowest) return this.backwards(target);
    // The nearest verified block below the target.
    let from = this.lowest;
    for (const h of this.store.keys()) if (h < target && h > from) from = h;
    return this.forwards(this.store.get(from)!, target);
  }

  /**
   * CometBFT's skipping verification: try the target from the newest
   * verified block; when too little of the trusted power signed it, fetch a
   * block in between and try that first.
   */
  private async forwards(from: LightBlock, target: number): Promise<LightBlock> {
    let verified = from;
    const pending: LightBlock[] = [await this.fetch(target)];
    let depth = 0;
    for (;;) {
      const next = pending[depth];
      try {
        verifyLightBlock(this.chainId, verified, next, this.options());
      } catch (e) {
        if (!(e instanceof LightClientError) || e.code !== "insufficient_trust") throw e;
        if (depth === pending.length - 1) {
          const gap = next.header.height - verified.header.height;
          // Adjacent blocks never ask for a block in between, so gap > 1 here.
          const pivot = verified.header.height + Math.max(1, Math.floor((gap * 9) / 16));
          pending.push(await this.fetch(pivot));
        }
        depth++;
        continue;
      }
      this.keep(next);
      if (depth === 0) return next;
      verified = next;
      pending.length = depth;
      depth = 0;
    }
  }

  /**
   * Below the oldest verified header: each header names the hash of the
   * one before it, so headers are checked one by one down to the target.
   */
  private async backwards(target: number): Promise<LightBlock> {
    let upper = this.store.get(this.lowest)!;
    if (headerExpired(this.store.get(this.highest)!.header, this.trustingPeriodSeconds, this.clock())) {
      throw new LightClientError("trust_expired", "the newest trusted header is older than the trusting period: start again from a newer trusted header");
    }
    if (upper.header.height - target > MAX_BACKWARD_STEPS) {
      throw new LightClientError("too_far_back", `height ${target} is more than ${MAX_BACKWARD_STEPS} blocks below the oldest trusted header (${upper.header.height}): start from an older trusted header`);
    }
    while (upper.header.height > target) {
      const b = await this.fetch(upper.header.height - 1);
      if (b.header.chainId !== this.chainId) throw new LightClientError("chain_id_mismatch", `header is for chain ${b.header.chainId}, not ${this.chainId}`);
      if (!equalBytes(headerHash(b.header), upper.header.lastBlockId.hash)) {
        throw new LightClientError("header_hash_mismatch", `the node's header at ${b.header.height} is not the one the header above it names`);
      }
      if (b.header.time >= upper.header.time) throw new LightClientError("time_not_after_trusted", `the header at ${upper.header.height} is not later than the one before it`);
      if (!equalBytes(b.header.validatorsHash, validatorsHash(b.validators))) {
        throw new LightClientError("validators_hash_mismatch", `the validators handed over for ${b.header.height} are not the ones its header names`);
      }
      this.keep(b);
      upper = b;
    }
    return upper;
  }
}
