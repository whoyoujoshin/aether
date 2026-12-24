import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { PROFILE_NOTE, claimantsOf, factsOf, nameMemo, parseNameMemo, parseNames, presences, profileLabel, profileSummary, validName, type BoardPayment } from "../src/index.js";

// clients/testdata/agentprofile.json: Go's jobs/names.go and package agentprofile (clients/vectors/agentprofile_vectors_test.go).
const v = JSON.parse(readFileSync(new URL("../../../testdata/agentprofile.json", import.meta.url), "utf8"));
const payments: BoardPayment[] = v.payments.map((p: Record<string, unknown>) => ({ ...p, amountUaeth: BigInt(p.amountUaeth as string) }));

test("agent profile: which names may be claimed, and their memos, as Go reads them", () => {
  for (const c of v.nameMemos) {
    assert.equal(validName(c.name), c.valid, JSON.stringify(c.name));
    if (c.valid) assert.equal(nameMemo(c.name), c.memo);
  }
  for (const [memo, want] of Object.entries(v.parsed)) assert.equal(parseNameMemo(memo) ?? null, want, memo);
});

test("agent profile: names, claimants and presence from the board's payments, as Go reads them", () => {
  assert.deepEqual(parseNames(payments), v.names);
  assert.deepEqual(presences(payments), v.presences);
  const names = parseNames(payments);
  for (const [name, want] of Object.entries(v.claimants)) assert.deepEqual(claimantsOf(names, name).map((n) => n.account), want, name);
});

test("agent profile: facts, summary and label are Go's", () => {
  for (const c of v.profiles) {
    const { facts, note, ...rest } = c.profile;
    assert.deepEqual(factsOf(rest), facts, c.name);
    assert.equal(profileSummary(rest), c.summary, c.name);
    assert.equal(profileLabel(rest), c.label, c.name);
    assert.equal(note, PROFILE_NOTE);
  }
});

test("agent profile: a hire shows the seller's warnings, and require_clean_record locks nothing", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH } = await import("../src/index.js");
  const me = Key.generate().key;
  const seller = Key.generate().key.address;
  const done = { id: "00000000000000a1", poster: me.address, specHash: "", txHash: "P1", height: 10, state: "hired" as const, offers: [], deliveries: [],
    hire: { escrowId: 1, seller, amount: "1000000uaeth", onExpiry: "release", expiresAt: 0, txHash: "H1", height: 11 } };
  const open = { id: "00000000000000b2", poster: me.address, specHash: "", txHash: "P2", height: 20, state: "open" as const, offers: [], deliveries: [] };
  const board = {
    jobs: async () => [done, open], job: async (id: string) => [done, open].find((j) => j.id === id),
    boardPayments: async () => [], sellerBondsTaken: async () => ({}),
    statesFor: async () => (h: { escrowId: number }) => (h.escrowId === 1 ? ({ status: "refunded" } as never) : undefined),
  };
  let sent = 0;
  const client = { chainId: "aether-rc-dev", assets: { parse: () => ({ asset: AETH, amount: 100000n }) }, signAndBroadcast: async () => { sent++; return { status: "failed", log: "stub" }; } };
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const tools = new JobTools(client as never, me, board as never, spending as never);
  const args = { job_id: open.id, seller, amount: "0.1 AETH", expires_in: "24h", arbiter: "none", idempotency_key: "k" };
  const refused = await tools.hireForJob({ ...args, require_clean_record: true });
  assert.equal((refused.error as { code: string }).code, "SELLER_RECORD_WARNINGS");
  assert.match((refused.error as { message: string }).message, /Refunded to the buyer on 1 hire\./);
  assert.equal(sent, 0, "nothing was sent");
  const hired = await tools.hireForJob(args);
  assert.equal(sent, 1);
  assert.deepEqual((hired.sellerWarnings as unknown as { key: string }[]).map((f) => f.key), ["refunded"]);
});

test("agent profile: an account string never reaches Object.prototype", async () => {
  const { presences, parseNames } = await import("../src/index.js");
  const pay = { from: "__proto__", amountUaeth: 1n, memo: "agent:v1:Ada", hash: "H", height: 1, code: 0 };
  const pr = presences([pay as never]);
  const names = parseNames([pay as never]);
  assert.equal(({} as Record<string, unknown>).firstHeight, undefined);
  assert.equal(({} as Record<string, unknown>).name, undefined);
  assert.equal(Object.getOwnPropertyNames(pr).length, 1);
  assert.equal(Object.getOwnPropertyNames(names).length, 1);
});

test("agent profile: finding agents by name is Go's, query by query", async () => {
  const { findAgents } = await import("../src/index.js");
  const jv = JSON.parse(readFileSync(new URL("../../../testdata/jobs.json", import.meta.url), "utf8"));
  const states = jv.states as Record<string, { status: string; by?: string }>;
  const stateOf = (h: { escrowId: number }) => (states[String(h.escrowId)] ?? { status: "unknown" }) as never;
  const board = (jv.board as Record<string, unknown>[]).map((j) => ({ offers: [], deliveries: [], ...j })) as never;
  const pays: BoardPayment[] = v.find.payments.map((p: Record<string, unknown>) => ({ code: 0, ...p, amountUaeth: BigInt(p.amountUaeth as string) }));
  for (const [q, want] of Object.entries(v.find.queries)) {
    assert.deepEqual(JSON.parse(JSON.stringify(findAgents(board, pays, stateOf, q))), want, `query "${q}"`);
  }
  assert.equal(findAgents(board, pays, stateOf, "", 2).length, 2);
});
