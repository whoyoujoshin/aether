// Verified receipts against a running node (scripts/rc/verified-receipts.sh
// runs it against a devnet; not part of npm test, which stays offline):
//
//   RECEIPTS_EVIDENCE=/path/evidence.json node dist/test/live/receiptsLive.js
//
// The evidence file names the node, a trusted height and what happened on
// the chain (a payment, a failed payment, a notary receipt, hires and a
// bond). The trusted hash is read from the node here; in real use it comes
// from a source you trust. Everything else is proven or refused.
import { readFileSync } from "node:fs";
import { LightClient, LightClientError, ReceiptError, RpcLightProvider, headerHash, type LightProvider } from "../../src/index.js";

const ev = JSON.parse(readFileSync(process.env.RECEIPTS_EVIDENCE ?? "", "utf8"));
const provider = new RpcLightProvider(ev.rpc);
const anchor = await provider.lightBlock(ev.trustHeight);
const trust = { height: ev.trustHeight, hash: headerHash(anchor.header) };
const light = await LightClient.create({ chainId: ev.chainId, provider, trust });

let checks = 0;
function same(got: unknown, want: unknown, what: string): void {
  if (String(got) !== String(want)) throw new Error(`${what}: got ${got}, want ${want}`);
  checks++;
}
async function refused(fn: () => Promise<unknown>, code: string, what: string): Promise<void> {
  try {
    await fn();
  } catch (e) {
    if ((e instanceof LightClientError || e instanceof ReceiptError) && e.code === code) {
      checks++;
      return;
    }
    throw e;
  }
  throw new Error(`${what}: not refused (${code} expected)`);
}

// A payment, as a seller checks it before serving.
const pay = ev.payment;
const paid = await light.verifyPayment(pay.tx, { to: pay.to, amount: BigInt(pay.amount), memo: pay.memo, from: pay.from });
same(paid.amount, pay.amount, "the payment's amount");
same(paid.from, pay.from, "the payment's sender");
console.log(`payment ${pay.tx.slice(0, 12)}…: ${paid.amount} uaeth to ${paid.to.slice(0, 14)}… at ${paid.height}, memo ${paid.memo}`);
await refused(() => light.verifyPayment(pay.tx, { to: pay.to, amount: BigInt(pay.amount) + 1n }), "underpaid", "one uaeth more than was paid");
await refused(() => light.verifyPayment(pay.tx, { to: pay.to, amount: 1n, memo: "another invoice" }), "memo_mismatch", "another memo");
await refused(() => light.verifyPayment(pay.tx, { to: pay.from, amount: 1n }), "no_payment", "another payee");
await refused(() => light.verifyPayment(ev.failed.tx, { to: ev.failed.to, amount: 1n }), "tx_failed", "a payment that failed in its block");
const failed = await light.verifyTx(ev.failed.tx);
console.log(`failed payment ${ev.failed.tx.slice(0, 12)}…: in block ${failed.height} with code ${failed.code}, refused`);
await refused(() => light.verifyTx("00".repeat(32)), "tx_not_found", "a transaction that doesn't exist");

// The same node, lying: the failed payment's result passed off as a success, with the events to match.
const lying: LightProvider = {
  latestHeight: () => provider.latestHeight(),
  lightBlock: (h) => provider.lightBlock(h),
  storeProof: (s, k, h) => provider.storeProof(s, k, h),
  txProof: (h) => provider.txProof(h),
  blockResults: async (h) => {
    const r = (await provider.blockResults(h)) as { txs_results: { code?: number; log?: string }[] };
    if (h === failed.height) r.txs_results[failed.index] = { ...r.txs_results[failed.index], code: 0, log: "" };
    return r;
  },
};
const fooled = await LightClient.create({ chainId: ev.chainId, provider: lying, trust });
await refused(() => fooled.verifyPayment(ev.failed.tx, { to: ev.failed.to, amount: 1n }), "results_hash_mismatch", "a node passing a failed payment off as paid");
console.log("a node passing the failed payment off as a success: refused (results_hash_mismatch)");

// A notary receipt.
const n = await light.verifyNotarization(ev.receipt, { hash: ev.dataHash, trusted: [ev.notary] });
if (!n.valid) throw new Error(`the notary receipt: ${n.problems.join("; ")}`);
checks++;
console.log(`notarization: valid, anchored at ${n.height} (${new Date(n.time * 1000).toISOString()}) by ${n.notary.slice(0, 14)}…`);
const forged = await light.verifyNotarization({ ...ev.receipt, hash: "00".repeat(32) }, { trusted: [ev.notary] });
same(forged.valid || forged.proof, false, "a receipt for another hash");
const stranger = await light.verifyNotarization(ev.receipt, { trusted: [] });
same(stranger.valid, false, "a notary nobody trusts");
same(stranger.anchored, true, "an untrusted notary's anchor");

// Hires on the job board and how they ended.
for (const j of ev.jobs) {
  const o = await light.verifyJobOutcome({ hireTx: j.hireTx, postTx: j.postTx, settleTx: j.settleTx });
  same(o.outcome, j.outcome, `job ${j.jobId}`);
  same(o.jobId, j.jobId, "the job's id");
  same(o.escrowId, j.escrowId, "the hire's escrow");
  same(o.buyer, ev.buyer, "the buyer");
  same(o.seller, ev.seller, "the seller");
  if (j.postTx) same(o.poster, ev.buyer, "the poster");
  console.log(`job ${o.jobId}: escrow ${o.escrowId}, ${o.amount.map((c) => `${c.amount} ${c.denom}`).join(" + ")}, ${o.outcome}${o.settledHeight ? ` at ${o.settledHeight}` : ""}`);
  if (j.settleTx) {
    const s = await light.verifyEscrowSettlement(j.settleTx, BigInt(j.escrowId));
    same(`${s.outcome}-by-${s.by}`, `${j.outcome.split("-")[0]}-by-${j.settledBy}`, "the settlement");
  }
}
const settled = ev.jobs.find((j: { settleTx?: string }) => j.settleTx);
await refused(() => light.verifyJobOutcome({ hireTx: ev.jobs[0].hireTx, settleTx: pay.tx }), "no_settlement", "a payment passed off as a settlement");
await refused(() => light.verifyJobOutcome({ hireTx: pay.tx }), "no_escrow_created", "a payment passed off as a hire");

// Escrows as the chain's state holds them.
const open = await light.verifyEscrow(BigInt(ev.openEscrow));
same(open.open, true, "the open hire");
same(open.escrow?.payee, ev.seller, "the open hire's payee");
const gone = await light.verifyEscrow(BigInt(settled.escrowId));
same(`${gone.existed}/${gone.open}`, "true/false", "a settled escrow");
const never = await light.verifyEscrow(1_000_000n);
same(never.existed, false, "an id never given out");
console.log(`escrow ${ev.openEscrow}: open at ${open.height}; escrow ${settled.escrowId}: gone; escrow 1000000: never existed`);

// The seller's bond, after the arbiter's refund took from it.
const bond = await light.verifyBond(BigInt(ev.bond.id), ev.seller);
same(bond.uaeth, ev.bond.uaeth, "what the bond holds");
same(bond.arbiters.join(","), ev.arbiter, "the bond's arbiters");
console.log(`bond ${bond.escrowId}: ${bond.uaeth} uaeth of ${bond.seller.slice(0, 14)}…, takeable by ${bond.arbiters.length} arbiter(s), unlocks ${new Date(bond.unlocksAt * 1000).toISOString()}`);
await refused(() => light.verifyBond(BigInt(ev.openEscrow)), "not_a_bond", "a hire passed off as a bond");
await refused(() => light.verifyBond(BigInt(ev.bond.id), ev.buyer), "not_the_seller", "another seller's bond");

console.log(`TypeScript verified receipts: ok, ${checks} checks at ${light.latestTrusted().height}`);
