import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { BOND_TAKE_UNCHECKED, type JobBoard, Key } from "../src/index.js";
import { JobTools } from "../src/jobTools.js";
import { Writer } from "../src/proto.js";

const v = JSON.parse(readFileSync(new URL("../../../testdata/bonds.json", import.meta.url), "utf8"));

// A seller's offer may name the arbiters it accepts (or none). A buyer can
// still hire it naming another arbiter that the seller's bond, posted for
// other jobs, trusts; the seller never took that hire on. That arbiter's
// refund is refused like any hire the board doesn't show the seller agreed
// to (Go's jobs.CheckArbiterHire). The board is the vectors', with this
// arbiter in aether1arbiter2's place: job 1's offer accepts any arbiter,
// job 7's names only aether1arbiter, job 8's names aether1arbiter and this
// one, job 9's accepts none.
test("bonds: an arbiter's refund of a hire whose offer doesn't accept it is refused until confirmed", async () => {
  const t = v.bondTake;
  const key = Key.random();
  const me = key.address;
  const seller = "aether1seller";
  const jobs = structuredClone(t.board) as { id: string; offers: { seller: string; arbiterTerms?: string }[] }[];
  for (const j of jobs) for (const o of j.offers) {
    if (o.arbiterTerms) o.arbiterTerms = o.arbiterTerms.split(",").map((a) => (a === "aether1arbiter2" ? me : a)).join(",");
  }
  const termsOf = (n: number) => jobs.find((j) => j.id === `aaaaaaaaaaaaaaa${n}`)!.offers.find((o) => o.seller === seller)!;
  assert.deepEqual([1, 7, 8, 9].map((n) => termsOf(n).arbiterTerms ?? ""), ["", "aether1arbiter", `aether1arbiter,${me}`, "none"]);

  const escrowBytes = (id: number, terms: string) => new Writer()
    .uint64(1, id).string(2, "aether1buyer").string(3, seller).string(4, me)
    .message(5, new Writer().string(1, "uaeth").string(2, "1000000").finish())
    .uint64(6, 1_900_000_000).uint64(7, 2).string(8, terms).uint64(9, 5).finish();
  const escrows = new Map<number, Uint8Array>([41, 47, 48, 49].map((id) => [id, escrowBytes(id, `job:aaaaaaaaaaaaaaa${id - 40}`)]));
  const sent: unknown[] = [];
  const client = {
    chainId: t.mainnetChainId,
    latestHeight: async () => t.mainnetHeight,
    rpc: { abciQuery: async (_p: string, data: Uint8Array) => new Writer().message(1, escrows.get(Number(data[1]))!).finish() },
    signAndBroadcast: async (_k: unknown, m: unknown[]) => { sent.push(m); return { hash: "R" + sent.length, status: "pending", code: 0, log: "", signed: {} }; },
    waitForTransaction: async () => ({ status: "confirmed" }),
  };
  const board = {
    host: null, agents: null,
    jobs: async () => jobs,
    sellerBonds: async () => ({ [seller]: { bonds: [{ escrowId: 1, uaeth: "5000000", arbiters: [me] }] } }),
  } as unknown as JobBoard;
  const tools = new JobTools(client as never, key, board, undefined as never, () => 1_800_000_000_000);
  const refund = async (a: Record<string, unknown>) => (await tools.settleEscrow(a, false)) as Record<string, any>;

  let no = await refund({ escrow_id: "47" });
  assert.equal(no.error?.code, BOND_TAKE_UNCHECKED, JSON.stringify(no));
  assert.ok(no.error.message.includes(`accepts only the arbiter(s) aether1arbiter, not this arbiter (${me})`), no.error.message);
  no = await refund({ escrow_id: "49" });
  assert.equal(no.error?.code, BOND_TAKE_UNCHECKED, JSON.stringify(no));
  assert.ok(no.error.message.includes(`accepts no arbiter, not this arbiter (${me})`), no.error.message);
  assert.equal(sent.length, 0, "a refused refund signs nothing");
  // Another spelling of this arbiter's address in the offer doesn't accept it.
  termsOf(8).arbiterTerms = me.toUpperCase();
  no = await refund({ escrow_id: "48" });
  assert.equal(no.error?.code, BOND_TAKE_UNCHECKED, JSON.stringify(no));
  assert.equal(sent.length, 0);
  // Job 8's offer names this arbiter, job 1's accepts any: refunded.
  termsOf(8).arbiterTerms = `aether1arbiter,${me}`;
  for (const id of ["48", "41"]) {
    const ok = await refund({ escrow_id: id });
    assert.equal(ok.status, "confirmed", `escrow ${id}: ${JSON.stringify(ok)}`);
  }
  assert.equal(sent.length, 2);
  // Confirmed: sent.
  const yes = await refund({ escrow_id: "47", confirm_bond_take: true });
  assert.equal(yes.status, "confirmed", JSON.stringify(yes));
  assert.equal(sent.length, 3);
});
