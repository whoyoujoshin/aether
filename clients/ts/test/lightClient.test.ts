import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  AetherClient, LightClient, LightClientError, accountStoreKey, balanceStoreKey, decodeStoredAccount, decodeStoredBalance, decodeStoredRotation,
  headerHash, parseLightBlock, parseStoreProof, rotationStoreKey, totalPower, validatorsHash, verifyLightBlock, verifyStoreProof, voteSignBytes,
  type LightBlock, type LightProvider, type StoreProof,
} from "../src/index.js";
import { fromHex, parseTime, toHex, verifySignature } from "../src/tendermint.js";

// clients/testdata/lightclient.json: every answer in it is what the chain's
// own Go code gives (CometBFT's light verifier and client, the SDK store's
// proof runtime), on a synthetic chain and on a recorded devnet.
const file = JSON.parse(readFileSync(new URL("../../../testdata/lightclient.json", import.meta.url), "utf8"));

interface RawBlock { height: number; commit: unknown; validators: unknown }
interface Case { name: string; trusted: number; height: number; block?: RawBlock; now: number; trustingPeriodSeconds: number; maxClockDriftSeconds: number; expect: string }
interface Scenario { name: string; trust: number; target: number; now: number; trustingPeriodSeconds: number; overrides?: Record<string, string>; expect: string }
interface Chain { chainId: string; blocks: RawBlock[]; hashes: { height: number; headerHash: string; validatorsHash: string; totalPower: string; signBytes?: string[] }[]; cases: Case[]; scenarios: Scenario[] }
interface Proof {
  name: string; recorded?: boolean; kind: "balance" | "account" | "rotation" | "raw"; address: string; denom?: string; height: number; store: string; key: string; appHash: string;
  response: unknown; expect: string;
  result?: { exists: boolean; amount?: string; typeUrl?: string; pubKey?: string; accountNumber?: string; sequence?: string; nonce?: string; recoveryNonce?: string; pendingPubKey?: string; pendingHeight?: string };
}

const chains: Record<string, Chain> = { synthetic: file.synthetic, solo: file.solo, devnet: file.devnet };
const light = (b: RawBlock): LightBlock => parseLightBlock(b.commit, b.validators);
const blocksOf = (c: Chain): Map<number, LightBlock> => new Map(c.blocks.map((b) => [b.height, light(b)]));

/** The code a call is refused with, or "ok". */
async function outcome(fn: () => unknown): Promise<string> {
  try {
    await fn();
    return "ok";
  } catch (e) {
    if (e instanceof LightClientError) return e.code;
    throw e;
  }
}

/** A node that serves the vectors' blocks and proofs, and whatever a test swaps in. */
class VectorNode implements LightProvider {
  readonly asked: number[] = [];
  latest: number;
  readonly blocks: Map<number, LightBlock>;
  constructor(blocks: Map<number, LightBlock>, readonly proofs: Map<string, StoreProof> = new Map()) {
    this.blocks = new Map(blocks); // a test may swap blocks in its own node
    this.latest = Math.max(...blocks.keys());
  }
  async latestHeight(): Promise<number> {
    return this.latest;
  }
  async lightBlock(height: number): Promise<LightBlock> {
    this.asked.push(height);
    const b = this.blocks.get(height);
    if (!b) throw new Error(`the vectors have no block at ${height}`);
    return b;
  }
  async storeProof(store: string, key: Uint8Array, height: number): Promise<StoreProof> {
    const p = this.proofs.get(`${store}/${toHex(key)}/${height}`);
    if (!p) throw new Error(`the vectors have no proof for ${store}/${toHex(key)} at ${height}`);
    return p;
  }
}

for (const [name, chain] of Object.entries(chains)) {
  const blocks = blocksOf(chain);

  test(`${name}: header hashes, validator-set hashes and signing bytes match CometBFT`, () => {
    assert.equal(chain.hashes.length, chain.blocks.length);
    let signed = 0;
    for (const h of chain.hashes) {
      const b = blocks.get(h.height)!;
      assert.equal(toHex(headerHash(b.header)), h.headerHash, `header ${h.height}`);
      assert.equal(toHex(validatorsHash(b.validators)), h.validatorsHash, `validators ${h.height}`);
      assert.equal(String(totalPower(b.validators)), h.totalPower);
      for (const [i, want] of (h.signBytes ?? []).entries()) {
        if (want === "") continue;
        assert.equal(toHex(voteSignBytes(chain.chainId, b.commit, i)), want.toUpperCase(), `sign bytes ${h.height}/${i}`);
        signed++;
      }
    }
    assert.ok(signed > 0);
  });

  test(`${name}: every block follows from the one before`, () => {
    const heights = [...blocks.keys()].sort((a, b) => a - b);
    const now = Number(blocks.get(heights[heights.length - 1])!.header.time / 1_000_000_000n) + 60;
    for (let i = 1; i < heights.length; i++) {
      verifyLightBlock(chain.chainId, blocks.get(heights[i - 1])!, blocks.get(heights[i])!, { trustingPeriodSeconds: 86400, now, maxClockDriftSeconds: 10 });
    }
    if (name === "devnet") {
      // The recording crosses epoch boundaries where voting power moved.
      assert.ok(new Set(heights.map((h) => toHex(validatorsHash(blocks.get(h)!.validators)))).size >= 3);
    }
  });

  for (const c of chain.cases) {
    test(`${name} case: ${c.name} -> ${c.expect}`, async () => {
      // A forged block may already be refused when it is read.
      const got = await outcome(() => verifyLightBlock(chain.chainId, blocks.get(c.trusted)!, c.block ? light(c.block) : blocks.get(c.height)!, c));
      assert.equal(got, c.expect);
    });
  }

  for (const s of chain.scenarios) {
    test(`${name} client: ${s.name} -> ${s.expect}`, async () => {
      const node = new VectorNode(blocks);
      const hash = chain.hashes.find((h) => h.height === s.trust)!.headerHash;
      const got = await outcome(async () => {
        for (const [h, caseName] of Object.entries(s.overrides ?? {})) {
          const forged = chain.cases.find((c) => c.name === caseName);
          assert.ok(forged?.block, `no forged case "${caseName}"`);
          node.blocks.set(Number(h), light(forged.block));
        }
        const client = await LightClient.create({ chainId: chain.chainId, provider: node, trust: { height: s.trust, hash }, trustingPeriodSeconds: s.trustingPeriodSeconds, now: () => s.now });
        const header = await client.verifyHeader(s.target);
        assert.equal(header.height, s.target);
        assert.equal(header.hash, chain.hashes.find((h) => h.height === s.target)!.headerHash);
        assert.equal(header.chainId, chain.chainId);
        assert.equal(client.latestTrusted().height, Math.max(s.trust, s.target));
        // A second time, nothing is fetched: the header is already trusted.
        const before = node.asked.length;
        await client.verifyHeader(s.target);
        assert.equal(node.asked.length, before);
      });
      assert.equal(got, s.expect);
    });
  }
}

test("synthetic: the client skips where it can and bisects where it must", async () => {
  const chain = chains.synthetic;
  const node = new VectorNode(blocksOf(chain));
  const hashAt = (h: number): string => chain.hashes.find((x) => x.height === h)!.headerHash;
  const now = chain.scenarios[0].now;
  const client = await LightClient.create({ chainId: chain.chainId, provider: node, trust: { height: 2, hash: hashAt(2) }, now: () => now });
  await client.verifyHeader(10); // one validator set: one step
  assert.deepEqual(node.asked, [2, 10]);
  await client.verifyHeader(40); // every validator at 10 is gone by 40: blocks in between are needed
  assert.ok(node.asked.length > 4 && node.asked.length < 20, `asked for ${node.asked.length} blocks`);
  assert.equal(client.latestTrusted().height, 40);
  // A height between two trusted ones is verified from the one below it.
  const asked = node.asked.length;
  assert.equal((await client.verifyHeader(12)).hash, hashAt(12));
  assert.ok(node.asked.length > asked);
});

// ---- state proofs

const proofs = file.proofs as Proof[];
const keyFor = (p: Proof): Uint8Array =>
  p.kind === "balance" ? balanceStoreKey(p.address, p.denom!) : p.kind === "account" ? accountStoreKey(p.address) : rotationStoreKey(p.address);

function checkResult(p: Proof, value: Uint8Array): void {
  const want = p.result!;
  assert.equal(value.length > 0, want.exists, p.name);
  if (p.kind === "balance") assert.equal(String(decodeStoredBalance(value)), want.amount);
  if (p.kind === "account") {
    const acc = decodeStoredAccount(value);
    assert.equal(acc !== undefined, want.exists);
    if (!acc) return;
    assert.equal(acc.typeUrl, want.typeUrl);
    assert.equal(acc.pubKey ? toHex(acc.pubKey).toLowerCase() : "", want.pubKey ?? "");
    assert.equal(String(acc.accountNumber), want.accountNumber);
    assert.equal(String(acc.sequence), want.sequence);
  }
  if (p.kind === "rotation") {
    const r = decodeStoredRotation(value);
    assert.equal(String(r.nonce), want.nonce);
    assert.equal(String(r.recoveryNonce), want.recoveryNonce);
    assert.equal(r.pendingRotation ? toHex(r.pendingRotation.newPubkey).toLowerCase() : "", want.pendingPubKey ?? "");
    assert.equal(r.pendingRotation ? String(r.pendingRotation.applyHeight) : "", want.pendingHeight ?? "");
  }
}

for (const p of proofs) {
  test(`proof: ${p.name} -> ${p.expect}`, async () => {
    const got = await outcome(() => {
      const proof = parseStoreProof(p.response);
      assert.equal(proof.height, p.height);
      verifyStoreProof(fromHex(p.appHash), p.store, fromHex(p.key), proof);
      if (p.result) checkResult(p, proof.value);
    });
    assert.equal(got, p.expect);
    if (p.recorded) assert.equal(toHex(keyFor(p)).toLowerCase(), p.key, "the store key, as the chain builds it");
  });
}

test("the vectors hold every kind of proof", () => {
  const ok = proofs.filter((p) => p.expect === "ok" && p.result);
  for (const kind of ["balance", "account", "rotation"]) {
    assert.ok(ok.some((p) => p.kind === kind && p.result!.exists), `${kind} present`);
    assert.ok(ok.some((p) => p.kind === kind && !p.result!.exists), `${kind} absent`);
  }
  assert.ok(ok.some((p) => p.kind === "account" && p.result!.exists && !p.result!.pubKey), "an account with no key stored");
  assert.ok(ok.some((p) => p.kind === "rotation" && p.result!.pendingPubKey), "a pending rotation");
  assert.ok(proofs.filter((p) => p.expect === "invalid_proof").length >= 60);
  // The hand-built tree: forgeries made from real hashes, and what the chain's verifier lets through.
  assert.ok(proofs.filter((p) => p.kind === "raw" && p.expect === "ok").length >= 10);
  assert.ok(proofs.filter((p) => p.kind === "raw" && p.expect === "invalid_proof").length >= 30);
});

// ---- ed25519, as CometBFT verifies it (ZIP-215)

test("ed25519: every signature is judged as CometBFT judges it", () => {
  const sigs = file.ed25519 as { name: string; pubKey: string; message: string; signature: string; valid: boolean }[];
  assert.ok(sigs.length >= 200);
  assert.ok(sigs.filter((s) => s.valid).length >= 200 && sigs.filter((s) => !s.valid).length >= 10);
  for (const s of sigs) assert.equal(verifySignature(fromHex(s.pubKey), fromHex(s.message), fromHex(s.signature)), s.valid, s.name);
});

// ---- the client over the recorded devnet

const devnet = chains.devnet;
const devnetBlocks = blocksOf(devnet);
const first = devnet.blocks[0].height;
const last = devnet.blocks[devnet.blocks.length - 1].height;
const devnetNow = Number(devnetBlocks.get(last)!.header.time / 1_000_000_000n) + 60;
const devnetHash = (h: number): string => devnet.hashes.find((x) => x.height === h)!.headerHash;

function devnetNode(swap?: (p: Proof) => unknown): VectorNode {
  const served = new Map<string, StoreProof>();
  for (const p of proofs.filter((x) => x.recorded)) served.set(`${p.store}/${p.key.toUpperCase()}/${p.height}`, parseStoreProof(swap ? swap(p) : p.response));
  return new VectorNode(devnetBlocks, served);
}

const devnetClient = (node: VectorNode, extra: Record<string, unknown> = {}): Promise<LightClient> =>
  LightClient.create({ chainId: devnet.chainId, provider: node, trust: { height: first, hash: devnetHash(first) }, now: () => devnetNow, ...extra });

test("devnet client: balances, account keys and rotation records, proven from one trusted header", async () => {
  const client = await devnetClient(devnetNode());
  let checked = 0;
  for (const p of proofs.filter((x) => x.recorded)) {
    if (p.expect === "unprovable_absence") {
      await assert.rejects(client.verifyBalance(p.address, p.denom), (e: unknown) => e instanceof LightClientError && e.code === "unprovable_absence");
      continue;
    }
    const want = p.result!;
    if (p.kind === "balance") assert.equal(String(await client.verifyBalance(p.address, p.denom)), want.amount, p.name);
    if (p.kind === "account") {
      const key = await client.verifyAccountKey(p.address);
      assert.equal(key ? toHex(key).toLowerCase() : "", want.pubKey ?? "", p.name);
      const acc = await client.verifyAccount(p.address);
      assert.equal(acc !== undefined, want.exists);
      if (acc) assert.equal(String(acc.sequence), want.sequence);
    }
    if (p.kind === "rotation") {
      const r = await client.verifyRotation(p.address);
      assert.equal(String(r.nonce), want.nonce, p.name);
      assert.equal(r.pendingRotation ? toHex(r.pendingRotation.newPubkey).toLowerCase() : "", want.pendingPubKey ?? "");
    }
    checked++;
  }
  assert.ok(checked >= 20);
  assert.equal(client.latestTrusted().height, last);
  assert.equal(client.latestTrusted().hash, devnetHash(last));
});

test("devnet client: a node's forged answers are refused", async () => {
  const held = proofs.find((p) => p.recorded && p.kind === "balance" && p.denom === "uaeth" && p.result?.exists)!;
  const forgedValue = (p: Proof): unknown => (p === held ? { ...(p.response as object), value: Buffer.from("99999999999").toString("base64") } : p.response);
  await assert.rejects((await devnetClient(devnetNode(forgedValue))).verifyBalance(held.address), (e: unknown) => e instanceof LightClientError && e.code === "invalid_proof");

  // A proof from another height.
  const otherHeight = (p: Proof): unknown => ({ ...(p.response as object), height: String(p.height - 1) });
  const node = devnetNode(otherHeight);
  for (const [k, v] of [...node.proofs]) node.proofs.set(k.replace(/\/\d+$/, `/${held.height}`), v);
  await assert.rejects((await devnetClient(node)).verifyBalance(held.address), (e: unknown) => e instanceof LightClientError && e.code === "wrong_height");

  // A block at another height than asked for.
  const lying = devnetNode();
  lying.blocks.set(last, devnetBlocks.get(last - 1)!);
  await assert.rejects((await devnetClient(lying)).verifyHeader(last), (e: unknown) => e instanceof LightClientError && e.code === "wrong_height");
});

test("devnet client: where it starts", async () => {
  const wrong = "00".repeat(32);
  await assert.rejects(LightClient.create({ chainId: devnet.chainId, provider: devnetNode(), trust: { height: first, hash: wrong }, now: () => devnetNow }),
    (e: unknown) => e instanceof LightClientError && e.code === "trusted_hash_mismatch");
  await assert.rejects(devnetClient(devnetNode(), { now: () => devnetNow + 2 * 86400 }), (e: unknown) => e instanceof LightClientError && e.code === "trust_expired");
  await assert.rejects(LightClient.create({ chainId: "aether-1", provider: devnetNode(), trust: { height: first, hash: devnetHash(first) }, now: () => devnetNow }),
    (e: unknown) => e instanceof LightClientError && e.code === "chain_id_mismatch");
  // A newest header older than the caller allows.
  const held = proofs.find((p) => p.recorded && p.kind === "balance" && p.result?.exists)!;
  const stale = await devnetClient(devnetNode(), { maxHeaderAgeSeconds: 30 });
  await assert.rejects(stale.verifyBalance(held.address, held.denom), (e: unknown) => e instanceof LightClientError && e.code === "stale_header");
  const fresh = await devnetClient(devnetNode(), { maxHeaderAgeSeconds: 120 });
  assert.equal(String(await fresh.verifyBalance(held.address, held.denom)), held.result!.amount);
});

test("AetherClient reads balances and account keys through a light client", async () => {
  const lightClient = await devnetClient(devnetNode());
  const noNetwork = (() => {
    throw new Error("the node's own answer must not be asked for");
  }) as unknown as typeof fetch;
  const client = new AetherClient({ rpc: "http://node.invalid", chainId: devnet.chainId, fetch: noNetwork, lightClient });
  const held = proofs.find((p) => p.recorded && p.kind === "balance" && p.denom === "uaeth" && p.result?.exists)!;
  assert.equal(String(await client.balance(held.address)), held.result!.amount);
  const withKey = proofs.find((p) => p.recorded && p.kind === "account" && p.result?.pubKey)!;
  const key = await client.accountPubKey(withKey.address);
  assert.equal(toHex(key!).toLowerCase(), withKey.result!.pubKey);
  assert.equal(await client.signsFor(withKey.address, key!), true);
  assert.throws(() => new AetherClient({ rpc: "http://node.invalid", chainId: "aether-rc-other", lightClient }), /light client follows chain/);
});

test("times parse to the nanosecond", () => {
  assert.equal(parseTime("1970-01-01T00:00:00Z"), 0n);
  assert.equal(parseTime("2026-12-05T06:00:06.000000001Z"), 1796450406n * 1_000_000_000n + 1n);
  assert.equal(parseTime("2026-12-25T14:38:13.1222Z"), 1798209493n * 1_000_000_000n + 122_200_000n);
  assert.equal(parseTime("0001-01-01T00:00:00Z"), -62135596800n * 1_000_000_000n);
  for (const bad of ["2026-12-05T06:00:06", "2026-12-05T06:00:06+01:00", "2026-13-05T06:00:06Z", "x", 5]) assert.throws(() => parseTime(bad));
});

// ---- a differential run against the Go code (clients/vectors/lightclient_fuzz_test.go)

const fuzzPath = process.env.LIGHTCLIENT_FUZZ;
test("differential: random forged blocks and proofs are judged as CometBFT and the SDK store judge them", { skip: !fuzzPath }, async () => {
  const fuzz = JSON.parse(readFileSync(fuzzPath!, "utf8")) as {
    chainId: string; blocks: RawBlock[];
    cases: (Case & { class: string; how: string })[];
    proofs: { store: string; key: string; appHash: string; response: unknown; ok: boolean; how: string }[];
  };
  const blocks = new Map(fuzz.blocks.map((b) => [b.height, light(b)]));
  const classOf = (code: string): string => (["ok", "trust_expired", "insufficient_trust"].includes(code) ? code : "refused");
  const wrong: string[] = [];
  for (const [i, c] of fuzz.cases.entries()) {
    const got = await outcome(() => verifyLightBlock(fuzz.chainId, blocks.get(c.trusted)!, light(c.block!), c));
    if (classOf(got) !== c.class) wrong.push(`block ${i} (${c.name}; ${c.how}): ${got}, Go says ${c.class}`);
  }
  for (const [i, p] of fuzz.proofs.entries()) {
    const got = await outcome(() => verifyStoreProof(fromHex(p.appHash), p.store, fromHex(p.key), parseStoreProof(p.response)));
    if ((got === "ok") !== p.ok) wrong.push(`proof ${i} (${p.how}): ${got}, Go says ${p.ok ? "ok" : "refused"}`);
  }
  assert.ok(fuzz.cases.length > 0 && fuzz.proofs.length > 0);
  assert.deepEqual(wrong.slice(0, 40), [], `${wrong.length} of ${fuzz.cases.length + fuzz.proofs.length} judged differently`);
});
