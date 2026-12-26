import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  LightClient, LightClientError, ReceiptError, encodeResult, parseBlockResults, parseLightBlock, parseStoreProof, resultsHash,
  type LightBlock, type LightProvider, type StoreProof,
} from "../src/index.js";
import { fromHex, merkleRoot, toHex } from "../src/tendermint.js";

// clients/testdata/receipts.json: a synthetic chain whose every answer is
// what CometBFT's, the SDK's, the notary's and the job board's own Go code
// gives (clients/vectors/receipts_vectors_test.go), with a node that tells
// the truth and, per case, one that lies in one way.
const file = JSON.parse(readFileSync(new URL("../../../testdata/receipts.json", import.meta.url), "utf8"));

interface RawBlock { height: number; commit: unknown; validators: unknown }
interface Serve { txs?: Record<string, unknown>; blockResults?: Record<string, unknown>; blocks?: Record<string, RawBlock>; proofs?: Record<string, unknown> }
interface Case { name: string; expect: string; result?: unknown; serve?: Serve; [k: string]: unknown }

const light = (b: RawBlock): LightBlock => parseLightBlock(b.commit, b.validators);

/** A node serving the vectors' honest answers, with a case's lies laid over them. */
class VectorNode implements LightProvider {
  constructor(private readonly serve: Serve = {}) {}
  async latestHeight(): Promise<number> {
    return file.latest;
  }
  async lightBlock(height: number): Promise<LightBlock> {
    const b = this.serve.blocks?.[String(height)] ?? (file.blocks as RawBlock[]).find((x) => x.height === height);
    if (!b) throw new Error(`the vectors have no block at ${height}`);
    return light(b);
  }
  async storeProof(store: string, key: Uint8Array, height: number): Promise<StoreProof> {
    const name = `${store}/${toHex(key)}/${height}`;
    const p = this.serve.proofs?.[name] ?? file.node.proofs[name];
    if (!p) throw new Error(`the vectors have no proof for ${name}`);
    return parseStoreProof(p);
  }
  async txProof(hash: string): Promise<unknown | undefined> {
    if (this.serve.txs && hash in this.serve.txs) return this.serve.txs[hash] ?? undefined;
    return file.node.txs[hash] ?? undefined;
  }
  async blockResults(height: number): Promise<unknown> {
    const r = this.serve.blockResults?.[String(height)] ?? file.node.blockResults[String(height)];
    if (!r) throw new Error(`the vectors have no results for ${height}`);
    return r;
  }
}

const client = (c: Case): Promise<LightClient> =>
  LightClient.create({
    chainId: file.chainId, provider: new VectorNode(c.serve), trust: { height: file.trust, hash: file.trustHash },
    trustingPeriodSeconds: file.trustingPeriodSeconds, now: () => file.now,
  });

/** A result as the vectors write it: big integers as strings, bytes as lower-case hex, absent fields left out. */
function plain(v: unknown): unknown {
  if (typeof v === "bigint") return v.toString();
  if (v instanceof Uint8Array) return toHex(v).toLowerCase();
  if (Array.isArray(v)) return v.map(plain);
  if (v && typeof v === "object") {
    const out: Record<string, unknown> = {};
    for (const [k, x] of Object.entries(v)) if (x !== undefined) out[k] = plain(x);
    return out;
  }
  return v;
}
const pick = (o: Record<string, unknown>, keys: string[]): Record<string, unknown> => Object.fromEntries(keys.filter((k) => o[k] !== undefined).map((k) => [k, o[k]]));

async function run(c: Case, fn: (l: LightClient) => Promise<unknown>): Promise<void> {
  let got: unknown;
  let code = "ok";
  try {
    got = plain(await fn(await client(c)));
  } catch (e) {
    if (e instanceof LightClientError || e instanceof ReceiptError) code = e.code;
    else throw e;
  }
  assert.equal(code, c.expect, c.name);
  if (c.expect === "ok") assert.deepEqual(got, c.result, c.name);
}

function suite(name: string, cases: Case[], fn: (l: LightClient, c: Case) => Promise<unknown>): void {
  assert.ok(cases.length > 0, name);
  for (const c of cases) test(`${name}: ${c.name}`, () => run(c, (l) => fn(l, c)));
}

test("receipts: Merkle roots match CometBFT's", () => {
  assert.ok(file.merkle.length > 0);
  for (const m of file.merkle) assert.equal(toHex(merkleRoot((m.leaves as string[]).map(fromHex))).toLowerCase(), m.root.toLowerCase());
});

test("receipts: a result's hashed bytes match CometBFT's", () => {
  assert.ok(file.results.length > 0);
  for (const r of file.results) {
    const parsed = parseBlockResults({ height: "1", txs_results: [r.result] }).results;
    assert.equal(toHex(encodeResult(parsed[0])).toLowerCase(), r.encoded.toLowerCase());
    assert.equal(resultsHash(parsed).length, 32);
  }
});

suite("inclusion", file.inclusion, async (l, c) => {
  const tx = await l.verifyTx(c.hash as string);
  return { ...pick(tx as unknown as Record<string, unknown>, ["hash", "height", "index", "time", "code", "data", "gasWanted", "gasUsed", "memo"]), messages: tx.messages.map((m) => m.typeUrl) };
});

suite("payment", file.payments, (l, c) => {
  const w = c.want as { to: string; amount: string; denom?: string; memo?: string; from?: string };
  return l.verifyPayment(c.hash as string, { ...w, amount: BigInt(w.amount) });
});

suite("notarization", file.notarizations, async (l, c) => {
  const r = await l.verifyNotarization(c.receipt as string, { hash: c.hash as string | undefined, trusted: c.trusted as string[] | undefined });
  const { problems, ...rest } = r;
  assert.equal(problems.length === 0, r.valid, c.name);
  return rest;
});

suite("escrow", file.escrows, (l, c) => l.verifyEscrow(BigInt(c.id as string)));

const created = ["id", "payer", "payee", "arbiter", "amount", "expiresAt", "onExpiry", "terms", "createdHeight"];
suite("created", file.created, async (l, c) => (await l.verifyEscrowCreated(c.hash as string)).map((e) => pick(e as unknown as Record<string, unknown>, created)));

suite("settlement", file.settlements, async (l, c) =>
  pick((await l.verifyEscrowSettlement(c.hash as string, BigInt(c.id as string))) as unknown as Record<string, unknown>, ["id", "outcome", "by", "txHash", "height", "time"]));

suite("job", file.jobs, (l, c) =>
  l.verifyJobOutcome({ hireTx: c.hireTx as string, jobId: c.jobId as string | undefined, postTx: c.postTx as string | undefined, settleTx: c.settleTx as string | undefined }));

suite("bond", file.bonds, (l, c) => l.verifyBond(BigInt(c.id as string), c.seller as string | undefined));

test("receipts: a provider without transaction proofs is refused plainly", async () => {
  const node = new VectorNode();
  const bare: LightProvider = { latestHeight: () => node.latestHeight(), lightBlock: (h) => node.lightBlock(h), storeProof: (s, k, h) => node.storeProof(s, k, h) };
  const l = await LightClient.create({ chainId: file.chainId, provider: bare, trust: { height: file.trust, hash: file.trustHash }, now: () => file.now });
  await assert.rejects(l.verifyTx(file.inclusion[0].hash), /can't fetch transaction proofs/);
});
