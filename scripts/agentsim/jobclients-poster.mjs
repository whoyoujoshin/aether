// The TypeScript client's job tools as a poster, against a devnet
// (scripts/agentsim/devnet.sh with JOBCLIENTS=yes): post a job, wait for an
// offer, hire the seller, wait for the delivery, check it, release the
// escrow. The seller is jobclients-seller.py, the Python client's tools.
// With CHECK_IMAGE set (an image pinned by digest, pulled), the job is a
// checked one (docs/VERIFIED-WORK.md): its check runs in docker on the
// poster's reference before posting and on the delivery before release.
//
//   node jobclients-poster.mjs <rpc> <chain id> <job board URL> <work dir>
import { readFileSync, writeFileSync, existsSync } from "node:fs";
const [rpc, chainId, board, work] = process.argv.slice(2);
const ts = new URL("../../clients/ts/dist/src/index.js", import.meta.url);
const { AetherClient, AetherToolkit, Key } = await import(ts.href);

const client = new AetherClient({ rpc, chainId });
const key = Key.random();
writeFileSync(`${work}/poster.addr`, key.address);
const checkImage = process.env.CHECK_IMAGE || "";
const kit = new AetherToolkit(client, key, {
  maxPerPayment: "2 AETH", dailyBudget: "5 AETH", jobBoard: board, openerUrl: null, mining: false,
  jobChecks: checkImage ? "docker" : null,
});
const log = (step, r) => console.log(`[ts poster] ${step}: ${JSON.stringify(r)}`);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const fail = (why) => { console.log(`[ts poster] FAIL ${why}`); process.exit(1); };

for (let i = 0; i < 120 && (await client.balance(key.address)) === 0n; i++) await sleep(2000);
log("funded", await kit.call("aether_get_balance", {}));

const post = { title: "Translate <b>README</b> & café ✓", description: "Into Spanish.\nKeep code blocks.", budget: "1 AETH", deliver_within: "1h", tags: "translation, spanish", idempotency_key: "job-1" };
if (checkImage) {
  // The check: the translation keeps the code block and says "español".
  Object.assign(post, {
    check_image: checkImage,
    check_script: "grep -q '^```$' /aether/delivery && grep -qi 'español' /aether/delivery && echo looks-right",
    check_timeout_seconds: "30",
  });
  const wrongRef = await kit.call("aether_post_job", { ...post, reference: "Translate the README.", idempotency_key: "job-wrong-ref" });
  if (wrongRef.error?.code !== "JOB_CHECK_FAILED") fail(`a check failing its own reference wasn't refused: ${JSON.stringify(wrongRef)}`);
  console.log("[ts poster] a check that fails the poster's own reference was refused before posting");
  post.reference = "Traducir el README al español.\n```\nmy code\n```\n";
}
const posted = await kit.call("aether_post_job", post);
log("post", posted);
if (posted.status !== "confirmed" || !posted.jobId) fail("post");
const again = await kit.call("aether_post_job", post);
if (again.txHash !== posted.txHash) fail(`a retry under the same key sent again: ${again.txHash}`);
console.log("[ts poster] the same idempotency_key re-posted nothing");
writeFileSync(`${work}/job.id`, posted.jobId);

// Refused before anything is signed: over the per-payment limit.
let job;
for (let i = 0; i < 120; i++) {
  job = await kit.call("aether_get_job", { job_id: posted.jobId });
  if (job.offers?.length) break;
  await sleep(2000);
}
log("offers", job.offers);
if (!job.offers?.length) fail("no offer came");
const seller = job.offers[0].seller;
const tooMuch = await kit.call("aether_hire_for_job", { job_id: posted.jobId, seller, amount: "3 AETH", expires_in: "1h", idempotency_key: "hire-big" });
if (tooMuch.error?.code !== "PER_PAYMENT_LIMIT") fail(`a hire over the limit wasn't refused: ${JSON.stringify(tooMuch)}`);
console.log("[ts poster] a hire over maxPerPayment was refused before signing");

const hire = await kit.call("aether_hire_for_job", { job_id: posted.jobId, seller, amount: "1 AETH", expires_in: "1h", idempotency_key: "hire-1" });
log("hire", hire);
if (hire.escrow?.status !== "confirmed") fail("hire");
const escrowId = hire.escrow.escrowId;

for (let i = 0; i < 120; i++) {
  job = await kit.call("aether_get_job", { job_id: posted.jobId });
  if (job.state === "delivered") break;
  await sleep(2000);
}
if (job.state !== "delivered") fail("no delivery came");
const d = job.deliveries.at(-1);
log("delivery", { hash: d.hash, available: d.available, content: d.content });
if (!d.available || !d.content.startsWith("Traducir")) fail("the delivery isn't readable");
log("next", job.next);
if (checkImage) {
  if (!/aether_run_job_check/.test(job.next)) fail(`next doesn't name the check: ${job.next}`);
  const ran = await kit.call("aether_run_job_check", { job_id: posted.jobId });
  log("check on the delivery", ran);
  if (!ran.result?.passed || !String(ran.checked).startsWith("latest delivery")) fail("the delivery's check didn't pass");
  if (job.spec?.check?.referenceHash === undefined) fail("the spec carries no referenceHash");
}

const rel = await kit.call("aether_release_escrow", { escrow_id: String(escrowId) });
log("release", rel);
if (rel.status !== "confirmed") fail("release");
for (let i = 0; i < 30; i++) {
  job = await kit.call("aether_get_job", { job_id: posted.jobId });
  if (job.escrow?.status === "released") break;
  await sleep(2000);
}
log("escrow", job.escrow);
log("seller record", job.sellerRecords[seller]);
if (job.escrow?.status !== "released" || job.sellerRecords[seller].releasedByBuyer !== 1) fail("the release isn't on the board");
log("spending", kit.spendingStatus());
writeFileSync(`${work}/poster.done`, "ok");
console.log("[ts poster] PASS");
