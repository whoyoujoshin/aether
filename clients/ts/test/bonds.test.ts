import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { MAX_BOND_TAKES_LISTED, bondTakeRecordOf, bondTakes, BOND_MAX_ARBITERS, BOND_MAX_SECONDS, BOND_MIN_SECONDS, BOND_TAKE_HEIGHT, BOND_TAKE_UNCHECKED, BOND_TERMS_PREFIX, JOB_BOARD_ADDRESS, bondTakeOn, checkHire, checkArbiterHire, bondRecordOf, bondsOf, isBond, parseBondTerms, sellerBondsOf, sellerBondsUnknown, type EscrowCreated, type JobBoard, Key } from "../src/index.js";
import { JobTools } from "../src/jobTools.js";
import { Writer } from "../src/proto.js";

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

test("bonds: each seller's bond takes, as Go reads them", () => {
  assert.equal(MAX_BOND_TAKES_LISTED, v.maxTakesListed);
  for (const [seller, want] of Object.entries(v.takeRecords)) {
    assert.deepEqual(bondTakeRecordOf(v.takes, seller) ?? null, want, seller);
  }
});

test("bonds: bondTakes reads escrow_bond_taken events from the node, skipping failed transactions", async () => {
  const ev = (id: string, hire: string) => ({ type: "escrow_bond_taken", attributes: [
    { key: "id", value: id }, { key: "hire_id", value: hire }, { key: "seller", value: "aether1s" }, { key: "buyer", value: "aether1b" },
    { key: "arbiter", value: "aether1a" }, { key: "amount", value: "2000000uaeth" }] });
  let asked = "";
  const client = { rpc: { txSearch: async (q: string) => {
    asked = q;
    return { total: 2, txs: [
      { hash: "T1", height: 9, code: 0, events: [{ type: "transfer", attributes: [] }, ev("3", "7"), ev("4", "7"), ev("x", "7")] },
      { hash: "T2", height: 10, code: 5, events: [ev("5", "8")] },
    ] };
  } } };
  const got = await bondTakes(client as never, 4);
  assert.equal(asked, "escrow_bond_taken.seller CONTAINS 'aether1' AND tx.height>=4");
  assert.deepEqual(got, [
    { bondId: 3, hireId: 7, seller: "aether1s", buyer: "aether1b", arbiter: "aether1a", amount: "2000000uaeth", txHash: "T1", height: 9 },
    { bondId: 4, hireId: 7, seller: "aether1s", buyer: "aether1b", arbiter: "aether1a", amount: "2000000uaeth", txHash: "T1", height: 9 },
  ]);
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

// clients/testdata/bonds.json's bondTake: Go's jobs.CheckHire and
// jobs.CheckArbiterHire, which agentmcp's refund_escrow runs before an
// arbiter's refund takes a bond.
test("bonds: checkHire and bondTakeOn match Go", () => {
  const t = v.bondTake;
  assert.equal(BOND_TAKE_UNCHECKED, t.errorCode);
  assert.equal(BOND_TAKE_HEIGHT, t.mainnetHeight);
  assert.equal(bondTakeOn(t.mainnetChainId, t.mainnetHeight - 1), false);
  assert.equal(bondTakeOn(t.mainnetChainId, t.mainnetHeight), true);
  assert.equal(bondTakeOn(t.rehearsalPrefix + "x", 1), true);
  assert.equal(bondTakeOn("aether-testnet-1", 10_000_000), false);
  assert.equal(bondTakeOn("", 10_000_000), false);
  for (const c of t.checks) {
    // With an arbiter it is Go's jobs.CheckArbiterHire: the offer must accept it too.
    const got = c.arbiter
      ? checkArbiterHire(t.board, c.jobId, c.escrowId, c.seller, BigInt(c.hireUaeth), c.arbiter)
      : checkHire(t.board, c.jobId, c.escrowId, c.seller, BigInt(c.hireUaeth));
    assert.deepEqual(got.map((p) => p.code), c.codes, c.name);
    for (const p of got) assert.ok(p.message.length > 0, c.name);
  }
});

test("bonds: an arbiter's refund of a hire the board doesn't show is refused until confirmed", async () => {
  const t = v.bondTake;
  const key = Key.random();
  const me = key.address;
  const seller = "aether1seller";
  const escrowBytes = (id: number, uaeth: bigint, terms: string) => new Writer()
    .uint64(1, id).string(2, "aether1buyer").string(3, seller).string(4, me)
    .message(5, new Writer().string(1, "uaeth").string(2, uaeth.toString()).finish())
    .uint64(6, 1_900_000_000).uint64(7, 2).string(8, terms).uint64(9, 5).finish();
  const escrows = new Map<number, Uint8Array>([
    [41, escrowBytes(41, 2_000_000n, "job:aaaaaaaaaaaaaaa1")], // the job's hire, at the offer
    [77, escrowBytes(77, 3_000_000n, "job:aaaaaaaaaaaaaaa1")], // not the hire on the board
  ]);
  let tip = t.mainnetHeight;
  const sent: { gasLimit?: bigint | number }[] = [];
  const client = {
    chainId: t.mainnetChainId,
    latestHeight: async () => tip,
    rpc: { abciQuery: async (_p: string, data: Uint8Array) => new Writer().message(1, escrows.get(Number(data[1]))!).finish() },
    signAndBroadcast: async (_k: unknown, _m: unknown[], opts: { gasLimit?: bigint | number }) => { sent.push(opts); return { hash: "R" + sent.length, status: "pending", code: 0, log: "", signed: {} }; },
    waitForTransaction: async () => ({ status: "confirmed" }),
  };
  const board = {
    host: null, agents: null,
    jobs: async () => t.board,
    sellerBonds: async () => ({ [seller]: { bonds: [
      { escrowId: 1, uaeth: "1000000", arbiters: [me] },
      { escrowId: 2, uaeth: "500000", arbiters: ["aether1someoneelse"] },
      { escrowId: 3, uaeth: "250000", arbiters: [me, "aether1someoneelse"] },
    ] } }),
  } as unknown as JobBoard;
  const tools = new JobTools(client as never, key, board, undefined as never, () => 1_800_000_000_000);
  const refund = async (a: Record<string, unknown>) => (await tools.settleEscrow(a, false)) as Record<string, any>;

  // Not the hire on the board: refused, nothing sent.
  const no = await refund({ escrow_id: "77" });
  assert.equal(no.error?.code, BOND_TAKE_UNCHECKED, JSON.stringify(no));
  assert.match(no.error.message, /up to 1\.25 AETH/);
  assert.equal(sent.length, 0);
  // Confirmed: sent, with gas for the two bonds naming this arbiter.
  const yes = await refund({ escrow_id: "77", confirm_bond_take: true });
  assert.equal(yes.status, "confirmed", JSON.stringify(yes));
  assert.equal(BigInt(sent[0].gasLimit!), 480_000n);
  assert.match(yes.bondNote, /up to 1\.25 AETH/);
  // The job's own hire at the seller's offer: no confirmation needed.
  const ok = await refund({ escrow_id: "41" });
  assert.equal(ok.status, "confirmed", JSON.stringify(ok));
  assert.equal(sent.length, 2);
  // Before the rule is on, a refund takes nothing and needs no check.
  tip = t.mainnetHeight - 2;
  escrows.set(78, escrowBytes(78, 3_000_000n, "job:ffffffffffffffff"));
  const early = await refund({ escrow_id: "78" });
  assert.equal(early.status, "confirmed", JSON.stringify(early));
  assert.equal(BigInt(sent[2].gasLimit!), 400_000n);
  assert.equal(early.bondNote, undefined);
});

test("bonds: what a listing says about its payee's bonds, as Go sums them", () => {
  for (const [seller, want] of Object.entries(v.sellerBonds)) {
    assert.deepEqual(sellerBondsOf(v.records[seller], v.takeRecords[seller]), want, seller);
  }
  assert.equal(v.sellerBonds["aether1nobody"].status, "no bond", "no bond is said, not omitted");
  assert.deepEqual(sellerBondsUnknown(), v.sellerBondsUnknown);
});
