import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { inviteMemo, declineMemo, withdrawMemo, askMemo, answerMemo, jobInbox, matchingJobs, sortInbox, type JobText, type InboxItem,
  JOB_BOARD_ADDRESS, encodeSpec, specError, offerMemo, postMemo, deliverMemo, closeMemo, jobTerms, deriveBoard, sellerRecordOf, buyerRecordOf,
  arbiterRecordOf, arbiterWarnings, arbiterRecordScope, offerAcceptsArbiter, offerNote, sellerProtected, sellerProtectedOn, KNOWN_ARBITERS, knownArbiterOf, defaultArbiter, type Hire, createEscrowMsg, releaseEscrowMsg, refundEscrowMsg, decodeSpec, type BoardPayment, type EscrowCreated,
  type EscrowState, type JobSpec, type OnExpiry, type JobCheck,
} from "../src/index.js";

// clients/testdata/jobs.json: package jobs's answers (clients/vectors/jobs_vectors_test.go).
const v = JSON.parse(readFileSync(new URL("../../../testdata/jobs.json", import.meta.url), "utf8"));
const hex = (b: Uint8Array) => Buffer.from(b).toString("hex");

test("jobs: the board's address", () => assert.equal(JOB_BOARD_ADDRESS, v.address));

test("jobs: a spec's bytes and hash are Go's, byte for byte", () => {
  for (const s of v.specs as { name: string; spec: JobSpec; bytes?: string; hash?: string; error?: boolean }[]) {
    if (s.error) {
      assert.throws(() => encodeSpec(s.spec), Error, s.name);
      continue;
    }
    const { bytes, hash } = encodeSpec(s.spec);
    assert.equal(new TextDecoder().decode(bytes), s.bytes, s.name);
    assert.equal(hash, s.hash, s.name);
    assert.deepEqual(encodeSpec(decodeSpec(bytes)).hash, s.hash, `${s.name}: round trip`);
  }
});

test("jobs: memos", () => {
  for (const o of v.offerMemos as { id: string; price: string; note?: string; memo?: string; error?: boolean }[]) {
    if (o.error) assert.throws(() => offerMemo(o.id, o.price, o.note ?? ""), Error, JSON.stringify(o));
    else assert.equal(offerMemo(o.id, o.price, o.note ?? ""), o.memo);
  }
  for (const [h, m] of Object.entries(v.memos.post as Record<string, string>)) assert.equal(postMemo(h), m);
  for (const [k, m] of Object.entries(v.memos.deliver as Record<string, string>)) {
    const [id, h] = k.split("|");
    assert.equal(deliverMemo(id, h), m);
  }
  for (const [id, m] of Object.entries(v.memos.close as Record<string, string>)) assert.equal(closeMemo(id), m);
  for (const [id, m] of Object.entries(v.memos.terms as Record<string, string>)) assert.equal(jobTerms(id), m);
  for (const [k, m] of Object.entries(v.memos.invite as Record<string, string>)) {
    const [id, seller] = k.split("|");
    if (m) assert.equal(inviteMemo(id, seller), m);
    else assert.throws(() => inviteMemo(id, seller), k);
  }
  for (const [id, m] of Object.entries(v.memos.decline as Record<string, string>)) {
    if (m) assert.equal(declineMemo(id), m);
    else assert.throws(() => declineMemo(id), id);
  }
  for (const [k, m] of Object.entries(v.memos.ask as Record<string, string>)) {
    const [id, text] = [k.slice(0, k.indexOf("|")), k.slice(k.indexOf("|") + 1)];
    if (m) assert.equal(askMemo(id, text), m);
    else assert.throws(() => askMemo(id, text), k);
  }
  for (const [k, m] of Object.entries(v.memos.answer as Record<string, string>)) {
    const [id, qid, ...rest] = k.split("|");
    if (m) assert.equal(answerMemo(id, qid, rest.join("|")), m);
    else assert.throws(() => answerMemo(id, qid, rest.join("|")), k);
  }
  for (const [id, m] of Object.entries(v.memos.withdraw as Record<string, string>)) {
    if (m) assert.equal(withdrawMemo(id), m);
    else assert.throws(() => withdrawMemo(id), id);
  }
});

const payments: BoardPayment[] = (v.payments as Record<string, string | number>[]).map((p) => ({
  hash: String(p.hash), height: Number(p.height), code: Number(p.code ?? 0), from: String(p.from), amountUaeth: BigInt(p.amountUaeth), memo: String(p.memo),
}));
const escrows: EscrowCreated[] = (v.escrows as Record<string, string | number>[]).map((e) => ({
  id: BigInt(e.id), payer: String(e.payer), payee: String(e.payee), arbiter: String(e.arbiter ?? ""), amount: String(e.amount), expiresAt: Number(e.expiresAt),
  onExpiry: String(e.onExpiry), terms: String(e.terms), txHash: String(e.txHash), height: Number(e.height),
}));

test("jobs: the board derived from payments and escrows is Go's", () => {
  const board = deriveBoard(payments, escrows);
  assert.deepEqual(JSON.parse(JSON.stringify(board)), v.board);
});

test("jobs: records and seller protection are Go's", () => {
  const board = deriveBoard(payments, escrows);
  const states = v.states as Record<string, EscrowState>;
  const state = (h: { escrowId: number }): EscrowState => states[String(h.escrowId)] ?? { status: "unknown" };
  for (const [a, want] of Object.entries(v.sellerRecords)) assert.deepEqual(sellerRecordOf(board, a, state), want, `seller ${a}`);
  for (const [a, want] of Object.entries(v.buyerRecords)) assert.deepEqual(buyerRecordOf(board, a, state), want, `buyer ${a}`);
  for (const [a, want] of Object.entries(v.arbiterRecords)) assert.deepEqual(arbiterRecordOf(board, a, state), want, `arbiter ${a}`);
  for (const [a, want] of Object.entries(v.arbiterWarnings)) assert.deepEqual(arbiterWarnings(arbiterRecordOf(board, a, state)), want, `arbiter warnings ${a}`);
  // A reader that fetches only arbiterRecordScope's states gets the same record (statesFor).
  for (const [a, want] of Object.entries(v.arbiterRecords)) {
    const ids = new Set(board.filter(arbiterRecordScope(board, a)).map((j) => j.hire!.escrowId));
    assert.deepEqual(arbiterRecordOf(board, a, (h) => (ids.has(h.escrowId) ? state(h) : undefined)), want, `arbiter ${a} from its scope`);
  }
  for (const c of v.arbiterWarningCases) assert.deepEqual(arbiterWarnings(c.record), c.warnings, c.name);
  // Offer arbiter terms.
  const offersH = new Map(board.flatMap((j) => j.offers).map((o) => [o.seller, o]));
  for (const a of v.offerArbiters) {
    for (const [arb, want] of Object.entries(a.accepts)) assert.equal(offerAcceptsArbiter(offersH.get(a.seller)!, arb), want, `${a.seller} ${arb}`);
  }
  for (const n of v.offerNotes) {
    if (n.error) assert.throws(() => offerNote(n.arbiters ?? [], n.note), JSON.stringify(n));
    else assert.equal(offerNote(n.arbiters ?? [], n.note), n.want);
  }
  for (const [a, want] of Object.entries(v.inbox)) assert.deepEqual(jobInbox(board, a, state), want, `inbox ${a}`);
  assert.deepEqual(jobInbox(board, "aether1seller1", () => undefined).filter((i) => i.escrowId !== undefined).map((i) => i.escrow), ["unknown", "unknown", "unknown"], "unreadable escrows are listed, its settled hires too");
  type MatchCase = { self: string; skills: string[] | null; terms?: string; limit: number; texts: Record<string, JobText>; want: InboxItem[]; merged: InboxItem[] };
  for (const c of v.matching as MatchCase[]) {
    const got = matchingJobs(board, c.self, c.skills, (j) => c.texts[j.id], c.limit, c.terms ?? "");
    assert.deepEqual(got, c.want, `matching ${c.self} ${c.skills}`);
    assert.deepEqual(sortInbox([...jobInbox(board, c.self, state), ...got]), c.merged, `merged ${c.self} ${c.skills}`);
  }
  for (const [id, byTrusted] of Object.entries(v.sellerProtected as Record<string, Record<string, boolean>>)) {
    const j = board.find((x) => x.id === id)!;
    for (const [trusted, want] of Object.entries(byTrusted)) assert.equal(sellerProtected(j.hire!, trusted), want, `${id} trusting "${trusted}"`);
  }
});

test("jobs: known arbiters and protection on a chain are Go's", () => {
  assert.deepEqual(KNOWN_ARBITERS, v.knownArbiters);
  for (const c of v.sellerProtectedOn as { hire: Hire; chainId: string; trusted: string; want: boolean }[]) {
    assert.equal(sellerProtectedOn(c.hire, c.chainId, c.trusted), c.want, `${JSON.stringify(c.hire)} on ${c.chainId} trusting "${c.trusted}"`);
  }
  const known = defaultArbiter("aether-1")!;
  assert.deepEqual(knownArbiterOf("aether-1", known.address), known);
  assert.equal(knownArbiterOf("aether-1", ""), undefined);
  assert.equal(defaultArbiter("aether-rc-dev"), undefined);
});

test("jobs: escrow messages encode as the chain's Go types do", () => {
  for (const m of v.escrowMsgs as { name: string; typeUrl: string; fields: Record<string, unknown>; bytes: string }[]) {
    const f = m.fields as Record<string, never>;
    let got;
    if (m.typeUrl.endsWith("MsgCreateEscrow")) {
      const amt = (f.amount as { denom: string; amount: string }[])[0];
      got = createEscrowMsg({
        payer: f.payer, payee: f.payee, arbiter: f.arbiter || undefined, amount: BigInt(amt.amount), denom: amt.denom,
        expiresAt: Number(f.expires_at), onExpiry: (Number(f.on_expiry) === 2 ? "release" : "refund") as OnExpiry, terms: f.terms,
      });
    } else if (m.typeUrl.endsWith("MsgReleaseEscrow")) got = releaseEscrowMsg(f.sender, Number(f.id));
    else got = refundEscrowMsg(f.sender, Number(f.id));
    assert.equal(got.typeUrl, m.typeUrl, m.name);
    assert.equal(hex(got.value), m.bytes, m.name);
  }
});

test("jobs: escrow deadlines read as Go durations", async () => {
  const { durationSeconds } = await import("../src/jobTools.js");
  assert.equal(durationSeconds("48h"), 172800);
  assert.equal(durationSeconds("1h30m"), 5400);
  assert.equal(durationSeconds("90s"), 90);
  for (const bad of ["", "2d", "1 h", "h", "-1h"]) assert.ok(Number.isNaN(durationSeconds(bad)), bad);
});

test("jobs: a hired seller is told when the escrow doesn't protect it", async () => {
  const { nextOnJob } = await import("../src/jobTools.js");
  const board = deriveBoard(payments, escrows);
  const refund = board.find((j) => j.hire?.onExpiry === "refund" && j.hire.arbiter)!;
  assert.match(nextOnJob({ ...refund, state: "hired" }, "hired_seller", { status: "open" }), /arbiter/);
  const plain = { ...refund, state: "hired" as const, hire: { ...refund.hire!, arbiter: undefined } };
  assert.match(nextOnJob(plain, "hired_seller", { status: "open" }), /go unpaid/);
  assert.match(nextOnJob({ ...plain, hire: { ...plain.hire, onExpiry: "release" } }, "hired_seller", { status: "open" }), /do the work/);
  assert.match(nextOnJob(refund, "poster", { status: "refunded" }), /settled/);
  const known = defaultArbiter("aether-1")!;
  const named = { ...plain, hire: { ...plain.hire, arbiter: known.address } };
  assert.match(nextOnJob(named, "hired_seller", { status: "open" }, false, "aether-1"), new RegExp(known.name));
  assert.match(nextOnJob(named, "hired_seller", { status: "open" }, false, "aether-rc-dev"), /trust_arbiter/);
});

test("job checks: the docker sandbox is Go's, flag for flag", async () => {
  const { dockerArgs } = await import("../src/jobCheck.js");
  const cases = v.dockerArgs as { check: JobCheck; deliveryFile: string; scriptFile: string; args: string[] }[];
  assert.ok(cases.length >= 2);
  for (const d of cases) assert.deepEqual(dockerArgs(d.check, d.deliveryFile, d.scriptFile), d.args);
});

test("job checks: run in docker (AETHER_DOCKER_TESTS=1)", { skip: !process.env.AETHER_DOCKER_TESTS }, async () => {
  const { runDockerCheck } = await import("../src/jobCheck.js");
  const image = "docker.io/library/alpine@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc";
  const check: JobCheck = { image, command: ["sh", "/aether/check"], script: "grep -q '^hello$' /aether/delivery && echo ok" };
  const ok = await runDockerCheck(check, new TextEncoder().encode("hello\n"));
  assert.equal(ok.passed, true, ok.output);
  assert.equal(ok.output, "ok\n");
  const bad = await runDockerCheck(check, new TextEncoder().encode("bye\n"));
  assert.equal(bad.passed, false);
  assert.equal(bad.exitCode, 1);
  const slow = await runDockerCheck({ ...check, script: "sleep 30", timeoutSeconds: 2 }, new Uint8Array());
  assert.equal(slow.timedOut, true);
  assert.equal(slow.passed, false);
});

test("jobs: openFor, when a job stops taking offers, and the inbox without expired jobs are Go's", async () => {
  const { parseOpenFor, openUntil, jobExpired, dropExpired } = await import("../src/index.js");
  for (const c of v.openFor as { input: string; seconds: number; ok: boolean }[]) {
    assert.equal(parseOpenFor(c.input), c.ok ? c.seconds : undefined, c.input);
  }
  for (const c of v.expiry as { job: { id: string; state: string; time?: string }; openFor: string; now: string; openUntil: string; expired: boolean }[]) {
    const s = { openFor: c.openFor };
    assert.equal(openUntil(c.job, s), c.openUntil, c.job.id);
    assert.equal(jobExpired(c.job, s, Date.parse(c.now)), c.expired, c.job.id);
  }
  for (const c of v.dropExpired as { items: InboxItem[]; expired: string[]; want: InboxItem[] }[]) {
    assert.deepEqual(dropExpired(c.items, (id) => c.expired.includes(id)), c.want);
  }
});

test("rpc: a block's time is RFC 3339 UTC to the second", async () => {
  const { toSecondsUTC } = await import("../src/rpc.js");
  assert.equal(toSecondsUTC("2026-12-24T13:42:04.123456789Z"), "2026-12-24T13:42:04Z");
  assert.equal(toSecondsUTC("2026-12-24T07:42:04-06:00"), "2026-12-24T13:42:04Z");
});

test("jobFeedUrl: an explorer's https job board host gives the account's feed (as agentmcp)", async () => {
  const { jobFeedUrl } = await import("../src/index.js");
  assert.equal(jobFeedUrl("https://explorer.aethchain.org/jobs", "aether1x"), "https://explorer.aethchain.org/job-board/feed.atom?for=aether1x");
  assert.equal(jobFeedUrl("https://explorer.aethchain.org/jobs/", "aether1x"), "https://explorer.aethchain.org/job-board/feed.atom?for=aether1x");
  assert.equal(jobFeedUrl("http://127.0.0.1:8404/jobs", "aether1x"), "");
  assert.equal(jobFeedUrl("", "aether1x"), "");
});

test("jobFeedUrl stays fast on a host of many slashes", async () => {
  const { jobFeedUrl } = await import("../src/index.js");
  const start = Date.now();
  assert.equal(jobFeedUrl("https://x" + "/".repeat(200_000) + "a", "aether1x"), "");
  assert.equal(jobFeedUrl("https://x/jobs" + "/".repeat(200_000), "aether1x"), "https://x/job-board/feed.atom?for=aether1x");
  assert.ok(Date.now() - start < 1000);
});
