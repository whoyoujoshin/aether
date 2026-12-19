import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { BOND_MAX_ARBITERS, BOND_MAX_SECONDS, BOND_MIN_SECONDS, BOND_TERMS_PREFIX, JOB_BOARD_ADDRESS, bondRecordOf, bondsOf, isBond, parseBondTerms, type EscrowCreated, type JobBoard, Key } from "../src/index.js";
import { JobTools } from "../src/jobTools.js";

// clients/testdata/bonds.json: Go's package jobs (clients/vectors/bonds_vectors_test.go).
const v = JSON.parse(readFileSync(new URL("../../../testdata/bonds.json", import.meta.url), "utf8"));
type VE = EscrowCreated & { open: boolean; held: string; isBond: boolean };
const escrows: VE[] = v.escrows.map((e: Record<string, unknown>) => ({ ...e, id: BigInt(e.id as number), arbiter: (e.arbiter as string) ?? "" }));

test("bonds: constants are Go's", () => {
  assert.equal(JOB_BOARD_ADDRESS, v.board);
  assert.equal(BOND_TERMS_PREFIX, v.termsPrefix);
  assert.equal(BOND_MIN_SECONDS, v.minSeconds);
  assert.equal(BOND_MAX_SECONDS, v.maxSeconds);
  assert.equal(BOND_MAX_ARBITERS, v.maxArbiters);
});

test("bonds: terms parse as x/escrow parses them", () => {
  for (const c of v.termsCases) {
    const got = parseBondTerms(c.terms);
    assert.equal(!!got, c.ok, c.terms);
    if (got) assert.deepEqual(got, { seller: c.seller, arbiters: c.arbiters ?? [] }, c.terms);
  }
});

test("bonds: which escrows are bonds, and each seller's record, as Go reads them", async () => {
  for (const e of escrows) assert.equal(isBond(e), e.isBond, `escrow ${e.id}`);
  const uaeth = (coins: string) => coins.split(",").reduce((t, c) => { const m = /^([0-9]+)uaeth$/.exec(c); return m ? t + BigInt(m[1]) : t; }, 0n);
  const held = new Map(escrows.map((e) => [e.id, e.open ? uaeth(e.held) : undefined]));
  for (const [seller, want] of Object.entries(v.records)) {
    const got = bondRecordOf(await bondsOf(escrows, seller, v.now, (id) => held.get(id)));
    assert.deepEqual(got ?? null, want, seller);
  }
});

test("bonds: aether_post_bond locks AETH to the board, refunding at the deadline, and get_job shows it", async () => {
  const key = Key.random();
  const me = key.address;
  const sent: unknown[] = [];
  const board = {
    host: null, agents: null,
    sellerBonds: async (sellers: string[]) => (sellers.includes(me) && sent.length ? { [me]: { bonded: "0.5 AETH" } } : {}),
  } as unknown as JobBoard;
  const client = {
    assets: { parse: (s: string) => (s.endsWith("AETH") ? { asset: { denom: "uaeth", symbol: "AETH", decimals: 6 }, amount: BigInt(Math.round(Number(s.split(" ")[0]) * 1e6)) } : (() => { throw new Error("no unit"); })()) },
    signAndBroadcast: async (_k: unknown, msgs: unknown[]) => { sent.push(msgs[0]); return { hash: "BOND1", status: "pending", code: 0, log: "", signed: {} }; },
    waitForTransaction: async () => ({ status: "confirmed" }),
    rpc: { tx: async () => ({ events: [{ type: "escrow_created", attributes: [{ key: "id", value: "42" }] }] }) },
  };
  const spending = { asset: { denom: "uaeth" }, reserve: () => ({ entry: { at: 0, amount: 1n } }), settle: () => {} };
  const tools = new JobTools(client as never, key, board, spending as never, () => 1_800_000_000_000);

  const bad = async (a: Record<string, unknown>) => ((await tools.postBond(a)) as Record<string, any>).error?.code;
  assert.equal(await bad({ amount: "0.5 AETH", lock_for: "24h", idempotency_key: "b" }), "INVALID_ARGUMENT");
  assert.equal(await bad({ amount: "0.5 AETH", lock_for: "9000h", idempotency_key: "b" }), "INVALID_ARGUMENT");
  assert.equal(await bad({ amount: "0.5", idempotency_key: "b" }), "INVALID_AMOUNT");
  assert.equal(await bad({ amount: "0.5 AETH" }), "INVALID_ARGUMENT");
  assert.equal(sent.length, 0);

  const out = await tools.postBond({ amount: "0.5 AETH", idempotency_key: "first" }) as Record<string, any>;
  assert.equal(sent.length, 1, JSON.stringify(out));
  // The message: payer me, payee the board, no arbiter, refund, 30 days, bond terms.
  const msg = sent[0] as { typeUrl: string; value: Uint8Array };
  assert.equal(msg.typeUrl, "/aether.escrow.v1.MsgCreateEscrow");
  const text = Buffer.from(msg.value).toString("latin1");
  assert.ok(text.includes(me) && text.includes(JOB_BOARD_ADDRESS) && text.includes("bond:" + me), "payer, payee and terms");
  assert.equal(out.lockFor, "720h");
  assert.equal(out.status, "confirmed");
  assert.equal(out.escrowId, 42);
  assert.deepEqual(out.bond, { bonded: "0.5 AETH" });
  // The same key never locks twice.
  await tools.postBond({ amount: "0.5 AETH", idempotency_key: "first" });
  assert.equal(sent.length, 1);
});
