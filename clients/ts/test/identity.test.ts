import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  IDENTITY_DOMAIN, IDENTITY_TOKEN_PREFIX, IDENTITY_MIN_NONCE, Key, checkIdentityField, parseProof, proveIdentity, statementText, verifyIdentity,
} from "../src/index.js";

// clients/testdata/identity.json: package identity's answers (clients/vectors/identity_vectors_test.go).
const v = JSON.parse(readFileSync(new URL("../../../testdata/identity.json", import.meta.url), "utf8"));
const hex = (s: string) => Uint8Array.from(Buffer.from(s, "hex"));
const keys: Record<string, Key> = Object.fromEntries(v.keys.map((k: { name: string; seed: string }) => [k.name, Key.fromSeed(hex(k.seed))]));

test("identity: constants, statement text and field rules are Go's", () => {
  assert.equal(IDENTITY_DOMAIN, v.domain);
  assert.equal(IDENTITY_TOKEN_PREFIX, v.prefix);
  assert.equal(IDENTITY_MIN_NONCE, v.minNonce);
  for (const k of v.keys) assert.equal(keys[k.name].address, k.address);
  for (const s of v.statements) assert.equal(statementText(s.statement), s.bytes);
  for (const f of v.badFields) assert.ok(checkIdentityField("nonce", f), JSON.stringify(f));
  assert.equal(checkIdentityField("nonce", "n-0123456789"), undefined);
});

test("identity: proofs sign byte for byte as Go's", () => {
  for (const s of v.signed) assert.equal(proveIdentity(keys[s.key], s.audience, s.nonce, s.issued), s.token);
  for (const b of v.badTokens) assert.throws(() => parseProof(b), JSON.stringify(b).slice(0, 40));
  assert.throws(() => proveIdentity(keys.agent, "", "", 1), /nonce is required/);
});

test("identity: verification agrees with Go case by case", async () => {
  for (const c of v.verify) {
    const r = await verifyIdentity(c.token, { audience: c.audience, nonce: c.nonce, maxAgeSeconds: c.maxAgeSeconds, nowSeconds: c.now },
      async () => (c.storedKey ? hex(c.storedKey) : undefined));
    assert.equal(r.valid, c.valid, c.name);
    assert.equal(r.problems?.length ?? 0, c.problems, `${c.name}: ${r.problems}`);
    if (c.contains) assert.match(r.problems!.join(" | "), new RegExp(c.contains.replace(/[.]/g, "\\.")), c.name);
  }
});

test("identity: the toolkit proves with its key and verifies against the chain's", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const now = v.signed[0].issued * 1000;
  const client = { chainId: "aether-rc-dev", accountPubKey: async () => undefined };
  const board = { jobs: async () => [], boardPayments: async () => [], statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}) };
  const tools = new JobTools(client as never, keys.agent, board as never, {} as never, () => now);
  assert.equal(((await tools.proveIdentityTool({ nonce: "short" })).error as { code: string }).code, "INVALID_ARGUMENT");
  const p = await tools.proveIdentityTool({ nonce: v.signed[0].nonce, audience: v.signed[0].audience });
  assert.equal(p.proof, v.signed[0].token);
  const ok = await tools.verifyIdentityTool({ proof: p.proof, nonce: v.signed[0].nonce });
  assert.equal(ok.valid, true);
  assert.equal(ok.account, keys.agent.address);
  const bad = await tools.verifyIdentityTool({ proof: p.proof, nonce: "n-other" });
  assert.equal(bad.valid, false);
  assert.equal(bad.summary, undefined);
});
