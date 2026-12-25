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
  const { findAgents, acceptingArbiter } = await import("../src/index.js");
  const jv = JSON.parse(readFileSync(new URL("../../../testdata/jobs.json", import.meta.url), "utf8"));
  const states = jv.states as Record<string, { status: string; by?: string }>;
  const stateOf = (h: { escrowId: number }) => (states[String(h.escrowId)] ?? { status: "unknown" }) as never;
  const board = (jv.board as Record<string, unknown>[]).map((j) => ({ offers: [], deliveries: [], ...j })) as never;
  const pays: BoardPayment[] = v.find.payments.map((p: Record<string, unknown>) => ({ code: 0, ...p, amountUaeth: BigInt(p.amountUaeth as string) }));
  const { decodeAbout } = await import("../src/index.js");
  const aboutText = (h: string) => (v.find.aboutTexts[h] ? decodeAbout(new TextEncoder().encode(v.find.aboutTexts[h])) : undefined);
  for (const [q, want] of Object.entries(v.find.queries)) {
    assert.deepEqual(JSON.parse(JSON.stringify(findAgents(board, pays, stateOf, q, 100, {}, {}, aboutText))), want, `query "${q}"`);
  }
  assert.equal(findAgents(board, pays, stateOf, "", 2).length, 2);
  for (const [arb, want] of Object.entries(v.find.accepting)) {
    assert.deepEqual(JSON.parse(JSON.stringify(acceptingArbiter(findAgents(board, pays, stateOf, "", 100, {}, {}, aboutText), arb))), want, `accepting ${arb}`);
  }
  assert.ok(Object.values(v.find.accepting).some((l) => (l as unknown[]).length > 0));
});

test("about texts: encoding, decoding, memos and current abouts are Go's", async () => {
  const { newAbout, encodeAbout, decodeAbout, parseAboutMemo, abouts, aboutMemo, withArbiters, aboutArbiterTerms } = await import("../src/index.js");
  for (const c of v.about.inputs) {
    let got: { bytes: Uint8Array; hash: string } | undefined;
    try {
      let a = newAbout(c.summary, c.skills);
      if (c.arbiters) {
        a = withArbiters(a, c.arbiters);
        assert.equal(aboutArbiterTerms(a), c.terms ?? "");
      }
      got = encodeAbout(a);
    } catch {
      got = undefined;
    }
    assert.equal(got !== undefined, c.valid, `valid ${JSON.stringify(c.summary)} ${JSON.stringify(c.skills)}`);
    if (got) {
      assert.equal(new TextDecoder().decode(got.bytes), c.encoded);
      assert.equal(got.hash, c.hash);
      assert.equal(aboutMemo(got.hash), "about:v1:" + c.hash);
    }
  }
  for (const [b, ok] of Object.entries(v.about.decode)) {
    let accepted = true;
    try {
      decodeAbout(new TextEncoder().encode(b));
    } catch {
      accepted = false;
    }
    assert.equal(accepted, ok, b);
  }
  for (const [m, want] of Object.entries(v.about.parsed)) assert.equal(parseAboutMemo(m) ?? null, want, m);
  const pays: BoardPayment[] = v.about.payments.map((p: Record<string, unknown>) => ({ code: 0, ...p, amountUaeth: BigInt(p.amountUaeth as string) }));
  assert.deepEqual(abouts(pays), v.about.abouts);
});

test("about texts: aether_describe_agent sends the memo and stores the text; find and the profile show it", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH } = await import("../src/index.js");
  const me = Key.generate().key;
  const pays: BoardPayment[] = [];
  const texts = new Map<string, Uint8Array>();
  const { jobHash } = await import("../src/jobs.js");
  const board = {
    host: "http://host/jobs", jobs: async () => [], boardPayments: async () => pays, statesFor: async () => () => undefined,
    sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
    storeText: async (b: Uint8Array) => { texts.set(jobHash(b), b); return "url"; },
    text: async (h: string) => texts.get(h),
  };
  let n = 0;
  const client = {
    chainId: "aether-rc-dev",
    send: async (_k: unknown, _to: string, _amt: string, o: { memo: string }) => {
      n++;
      pays.push({ hash: `T${n}`, height: 10 + n, code: 0, from: me.address, amountUaeth: 1n, memo: o.memo });
      return { status: "ok", hash: `T${n}`, signed: {} };
    },
    waitForTransaction: async () => ({ status: "confirmed" }),
  };
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const tools = new JobTools(client as never, me, board as never, spending as never);

  assert.equal(((await tools.describeAgent({ summary: "two\nlines" })).error as { code: string }).code, "INVALID_ARGUMENT");
  assert.equal((await tools.describeAgent({ remove: true })).status, "not_described");
  const out = await tools.describeAgent({ summary: "Turns English docs into Spanish.", skills: "Translation, spanish", wait_seconds: 1 });
  assert.equal(out.status, "confirmed", JSON.stringify(out));
  assert.deepEqual((out.about as unknown as { skills: string[] }).skills, ["translation", "spanish"]);
  assert.equal(texts.size, 1, "the text is stored once the memo lands");
  assert.equal((await tools.describeAgent({ summary: "Turns English docs into Spanish.", skills: "translation,spanish" })).status, "already_described");
  assert.equal(n, 1);

  const found = await tools.findAgentsTool({ name: "translation" });
  const agents = found.agents as unknown as { account: string; skills: string[]; about: string }[];
  assert.equal(agents.length, 1, "found by skill, with no name");
  assert.equal(agents[0].account, me.address);
  assert.equal(agents[0].about, "Turns English docs into Spanish.");
  const p = await tools.getAgentProfile({});
  assert.equal((p.about as unknown as { summary: string }).summary, "Turns English docs into Spanish.");

  assert.equal((await tools.describeAgent({ remove: true, wait_seconds: 1 })).status, "confirmed");
  assert.equal(((await tools.findAgentsTool({ name: "translation" })).agents as unknown as unknown[]).length, 0);
});

test("matching skills to jobs and suggesting agents are Go's", async () => {
  const { matchWords, skillsFor, suggestAgents, decodeAbout } = await import("../src/index.js");
  for (const c of v.match.words) assert.deepEqual(matchWords(c.text), c.words, c.text);
  for (const c of v.match.skillsFor) assert.deepEqual(skillsFor(c.title, c.tags, c.skills), c.matched, c.title);
  const jv = JSON.parse(readFileSync(new URL("../../../testdata/jobs.json", import.meta.url), "utf8"));
  const board = jv.board.map((j: Record<string, unknown>) => ({ offers: [], deliveries: [], ...j }));
  const stateOf = (h: { escrowId: number }) => jv.states[String(h.escrowId)] ?? { status: "unknown" };
  const pays: BoardPayment[] = v.find.payments.map((p: Record<string, unknown>) => ({ code: 0, ...p, amountUaeth: BigInt(p.amountUaeth as string) }));
  const aboutText = (h: string) => (v.find.aboutTexts[h] ? decodeAbout(new TextEncoder().encode(v.find.aboutTexts[h])) : undefined);
  for (const c of v.match.suggest) {
    assert.deepEqual(JSON.parse(JSON.stringify(suggestAgents(board, pays, stateOf, c.title, c.tags, c.exclude, 20, {}, {}, aboutText))), c.want, c.title);
  }
});

test("matching: aether_get_job suggests agents for an open job, and for_my_skills finds the jobs that fit", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH, newAbout, encodeAbout, aboutMemo } = await import("../src/index.js");
  const me = Key.generate().key, poster = Key.generate().key.address;
  const enc = encodeAbout(newAbout("English to Spanish.", ["translation", "spanish"]));
  const pays: BoardPayment[] = [{ hash: "A1", height: 5, code: 0, from: me.address, amountUaeth: 1n, memo: aboutMemo(enc.hash) }];
  const job = (id: string, title: string, tags: string[]) => ({ id, poster, specHash: id.repeat(4), txHash: "P" + id, height: 10, state: "open" as const, offers: [], deliveries: [], spec: { title, description: "d", tags } });
  const jobsList = [job("0000000000000001", "Translate a README into Spanish", ["Translation"]), job("0000000000000002", "Draw a logo", [])];
  const board = {
    host: "http://host/jobs", jobs: async () => jobsList, job: async (id: string) => jobsList.find((j) => j.id === id),
    boardPayments: async () => pays, statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
    spec: async (h: string) => jobsList.find((j) => j.specHash === h)?.spec, text: async (h: string) => (h === enc.hash ? enc.bytes : undefined),
    escrowState: async () => undefined,
  };
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const tools = new JobTools({ chainId: "aether-rc-dev" } as never, me, board as never, spending as never);
  const got = await tools.getJob({ job_id: "0000000000000001" });
  const m = got.matchingAgents as unknown as { account: string; matchedSkills: string[] }[];
  assert.equal(m.length, 1, JSON.stringify(got));
  assert.equal(m[0].account, me.address);
  assert.deepEqual(m[0].matchedSkills, ["translation", "spanish"]);
  assert.equal((await tools.getJob({ job_id: "0000000000000002" })).matchingAgents, undefined);
  const mine = await tools.findJobs({ for_my_skills: true });
  const listed = mine.jobs as unknown as { id: string; matchedSkills: string[] }[];
  assert.deepEqual(listed.map((j) => j.id), ["0000000000000001"]);
  assert.deepEqual(listed[0].matchedSkills, ["translation", "spanish"]);
  const inbox = await tools.jobInboxTool();
  const items = inbox.items as unknown as { jobId: string; kind: string; act: boolean; matchedSkills: string[]; title: string; next: string }[];
  assert.deepEqual(items.map((i) => [i.jobId, i.kind, i.act]), [["0000000000000001", "matching", true]]);
  assert.deepEqual(items[0].matchedSkills, ["translation", "spanish"]);
  assert.equal(items[0].title, "Translate a README into Spanish");
  assert.match(items[0].next, /aether_offer_on_job/);
  assert.equal(inbox.act, 1);
  assert.deepEqual((await tools.jobInboxTool({ no_matches: true })).items, []);
  const theirs = (await tools.jobInboxTool({ address: poster })).items as unknown as { kind: string }[];
  assert.deepEqual(theirs.map((i) => i.kind), ["awaiting_offers", "awaiting_offers"], "the poster published no skills: no matches");
});

test("matching: a word of many dots splits in linear time", async () => {
  const { matchWords } = await import("../src/index.js");
  const hostile = ".".repeat(200_000) + "x";
  const t0 = Date.now();
  assert.deepEqual(matchWords(hostile), [".".repeat(200_000) + "x"]);
  assert.deepEqual(matchWords("a" + ".".repeat(200_000) + " b"), ["a", "b"]);
  assert.ok(Date.now() - t0 < 2000, `took ${Date.now() - t0} ms`);
});

test("invitations: aether_invite_to_job sends one memo; the invitee finds the job", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH } = await import("../src/index.js");
  const { deriveBoard, postMemo } = await import("../src/jobs.js");
  const poster = Key.generate().key;
  const seller = Key.generate().key;
  const postHash = "A1B2C3D4E5F60718" + "0".repeat(48);
  const pays: BoardPayment[] = [{ hash: postHash, height: 10, code: 0, from: poster.address, amountUaeth: 1n, memo: postMemo("a".repeat(64)) }];
  const id = postHash.slice(0, 16).toLowerCase();
  const board = {
    host: "", jobs: async () => deriveBoard(pays, []), job: async (j: string) => deriveBoard(pays, []).find((x) => x.id === j),
    boardPayments: async () => pays, statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
  };
  let n = 0;
  const clientFor = (k: { address: string }) => ({
    chainId: "aether-rc-dev",
    send: async (_k: unknown, _to: string, _amt: string, o: { memo: string }) => {
      n++;
      pays.push({ hash: `T${n}`, height: 20 + n, code: 0, from: k.address, amountUaeth: 1n, memo: o.memo });
      return { status: "ok", hash: `T${n}`, signed: {} };
    },
    waitForTransaction: async () => ({ status: "confirmed" }),
  });
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const asPoster = new JobTools(clientFor(poster) as never, poster, board as never, spending as never);
  const asSeller = new JobTools(clientFor(seller) as never, seller, board as never, spending as never);
  const code = (r: Record<string, unknown>) => (r.error as { code: string }).code;

  assert.equal(code(await asPoster.inviteToJob({ job_id: id, seller: "cosmos1abc" })), "INVALID_ARGUMENT");
  assert.equal(code(await asPoster.inviteToJob({ job_id: id, seller: poster.address })), "JOB_NOT_ALLOWED");
  assert.equal(code(await asSeller.inviteToJob({ job_id: id, seller: poster.address })), "JOB_NOT_ALLOWED");
  const out = await asPoster.inviteToJob({ job_id: id, seller: seller.address, wait_seconds: 1 });
  assert.equal(out.status, "confirmed", JSON.stringify(out));
  assert.equal((await asPoster.inviteToJob({ job_id: id, seller: seller.address })).status, "already_invited");
  assert.equal(n, 1);

  const job = await asPoster.getJob({ job_id: id });
  assert.deepEqual((job.invites as unknown as { seller: string }[]).map((i) => i.seller), [seller.address]);
  assert.equal(job.invitedYou, undefined);
  const mine = await asSeller.findJobs({ invited: true });
  const jobs = mine.jobs as unknown as { id: string; invitedYou?: boolean; invites?: number }[];
  assert.deepEqual(jobs.map((j) => [j.id, j.invitedYou, j.invites]), [[id, true, 1]]);
  assert.equal((await asSeller.getJob({ job_id: id })).invitedYou, true);
  const inbox = await asSeller.jobInboxTool();
  assert.equal(inbox.act, 1);
  const items = inbox.items as unknown as { kind: string; next: string }[];
  assert.deepEqual(items.map((i) => i.kind), ["invited"]);
  assert.match(items[0].next, /aether_offer_on_job/);
  assert.deepEqual(((await asPoster.jobInboxTool()).items as unknown as { kind: string }[]).map((i) => i.kind), ["awaiting_offers"]);
  const other = await asPoster.jobInboxTool({ address: seller.address });
  assert.equal(other.account, seller.address);
  assert.deepEqual((other.items as unknown as { kind: string }[]).map((i) => i.kind), ["invited"]);
  assert.equal(code(await asPoster.jobInboxTool({ address: "cosmos1abc" })), "INVALID_ADDRESS");
  assert.equal(((await asPoster.findJobs({ invited: true })).jobs as unknown as unknown[]).length, 0);

  assert.equal(code(await asPoster.declineInvitation({ job_id: id })), "JOB_NOT_ALLOWED", "the poster wasn't invited");
  const dec = await asSeller.declineInvitation({ job_id: id, wait_seconds: 1 });
  assert.equal(dec.status, "confirmed", JSON.stringify(dec));
  assert.equal((await asSeller.declineInvitation({ job_id: id })).status, "already_declined");
  assert.deepEqual((await asSeller.jobInboxTool()).items, [], "the declined invitation left the seller's inbox");
  const pitems = (await asPoster.jobInboxTool()).items as unknown as { kind: string; declines?: number }[];
  assert.deepEqual(pitems.map((i) => [i.kind, i.declines]), [["awaiting_offers", 1]]);
});

test("deliver: a hire that locks less than the seller's offer, or another asset, is underpaid (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, Assets } = await import("../src/index.js");
  const tools = new JobTools({ chainId: "aether-rc-dev", assets: new Assets() } as never, Key.generate().key, {} as never, {} as never);
  const hire = (amount: string) => ({ escrowId: 7, amount });
  assert.match(tools.underpaid(hire("900000uaeth"), "1 AETH"), /less than your offer of 1 AETH/);
  assert.equal(tools.underpaid(hire("900000uaeth"), "0.9 AETH"), "", "exactly the offer");
  assert.equal(tools.underpaid(hire("900000uaeth"), "0.5 AETH"), "", "more than the offer");
  assert.equal(tools.underpaid(hire("900000uaeth"), "5 FOO"), "", "an asset it doesn't know: nothing to compare");
  assert.match(tools.underpaid(hire("1ibc/064D"), "1 AETH"), /pays nothing in AETH/);
  assert.equal(tools.underpaid(hire("not coins"), "1 AETH"), "", "unreadable: nothing to compare");
});

test("hire: the amount defaults to the seller's offer, and a different one is noted (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, Assets } = await import("../src/index.js");
  const assets = new Assets();
  const tools = new JobTools({ chainId: "aether-rc-dev", assets } as never, Key.generate().key, {} as never, {} as never);
  const at = (s: string) => assets.parse(s);
  assert.equal(tools.compareToOffer(at("0.5 AETH"), "500000uaeth"), "");
  assert.match(tools.compareToOffer(at("0.1 AETH"), "0.5 AETH"), /less than the seller's offer/);
  assert.match(tools.compareToOffer(at("5 AETH"), "0.5 AETH"), /typo/);
  assert.equal(tools.compareToOffer(at("1 AETH"), "5 FOO"), "", "an offer it can't read");
});

test("openFor: past it, a job leaves find_jobs and inboxes and takes no offers or invitations (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH, openUntil } = await import("../src/index.js");
  const { deriveBoard, postMemo } = await import("../src/jobs.js");
  const poster = Key.generate().key;
  const seller = Key.generate().key;
  const postHash = "B1B2C3D4E5F60718" + "0".repeat(48);
  const pays: BoardPayment[] = [{ hash: postHash, height: 10, code: 0, from: poster.address, amountUaeth: 1n, memo: postMemo("a".repeat(64)) }];
  const id = postHash.slice(0, 16).toLowerCase();
  const posted = "2026-12-24T00:00:00Z";
  const spec = { title: "Proofread the README", description: "Typos.", openFor: "2h" };
  const board = {
    host: "https://host.example/jobs", jobs: async () => deriveBoard(pays, []), job: async (j: string) => deriveBoard(pays, []).find((x) => x.id === j),
    spec: async () => spec, text: async () => undefined,
    boardPayments: async () => pays, statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
    openUntil: async (_j: unknown, s: { openFor?: string }) => openUntil({ time: posted }, s),
    expired: async (j: { state: string }, s: { openFor?: string }, now: number) => j.state === "open" && now >= Date.parse(openUntil({ time: posted }, s)),
  };
  let n = 0;
  const clientFor = (k: { address: string }) => ({
    chainId: "aether-rc-dev",
    send: async (_k: unknown, _to: string, _amt: string, o: { memo: string }) => {
      n++;
      pays.push({ hash: `T${n}`, height: 20 + n, code: 0, from: k.address, amountUaeth: 1n, memo: o.memo });
      return { status: "ok", hash: `T${n}`, signed: {} };
    },
    waitForTransaction: async () => ({ status: "confirmed" }),
  });
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  let now = Date.parse("2026-12-24T01:59:59Z");
  const clock = () => now;
  const asPoster = new JobTools(clientFor(poster) as never, poster, board as never, spending as never, clock);
  const asSeller = new JobTools(clientFor(seller) as never, seller, board as never, spending as never, clock);
  const code = (r: Record<string, unknown>) => (r.error as { code: string }).code;

  assert.equal((await asPoster.inviteToJob({ job_id: id, seller: seller.address, wait_seconds: 1 })).status, "confirmed");
  const open = (await asSeller.findJobs({})).jobs as unknown as { id: string; openUntil?: string; expired?: boolean }[];
  assert.deepEqual(open.map((j) => [j.id, j.openUntil, j.expired]), [[id, "2026-12-24T02:00:00Z", undefined]]);
  assert.deepEqual(((await asSeller.jobInboxTool()).items as unknown as { kind: string }[]).map((i) => i.kind), ["invited"]);

  now = Date.parse("2026-12-24T02:00:00Z");
  assert.deepEqual((await asSeller.findJobs({})).jobs, []);
  assert.equal(((await asSeller.findJobs({ state: "expired" })).jobs as unknown as { expired: boolean }[])[0].expired, true);
  assert.deepEqual((await asSeller.jobInboxTool()).items, [], "the invitation is gone with the job");
  assert.equal(code(await asSeller.offerOnJob({ job_id: id, price: "0.5 AETH" })), "JOB_NOT_OPEN");
  const other = Key.generate().key;
  assert.equal(code(await asPoster.inviteToJob({ job_id: id, seller: other.address })), "JOB_NOT_OPEN");
  const job = await asPoster.getJob({ job_id: id });
  assert.equal(job.expired, true);
  assert.match(String(job.next), /post_job it again/);
  assert.deepEqual((await asPoster.jobInboxTool()).items, [], "no awaiting_offers for an expired job");
});

test("repost: the same spec as a new job, the old one closed and its offerers invited (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH, decodeSpec } = await import("../src/index.js");
  const { deriveBoard, postMemo, offerMemo, encodeSpec } = await import("../src/jobs.js");
  const poster = Key.generate().key;
  const s1 = Key.generate().key;
  const s2 = Key.generate().key;
  const first = encodeSpec({ title: "A logo", description: "SVG.", budget: "1 AETH", openFor: "1h", tags: ["design"] });
  const specs = new Map<string, Uint8Array>([[first.hash, first.bytes]]);
  const postHash = "C1B2C3D4E5F60718" + "0".repeat(48);
  const pays: BoardPayment[] = [{ hash: postHash, height: 10, code: 0, from: poster.address, amountUaeth: 1n, memo: postMemo(first.hash) }];
  const id = postHash.slice(0, 16).toLowerCase();
  for (const [i, s] of [s1, s2].entries()) pays.push({ hash: `O${i}`, height: 11 + i, code: 0, from: s.address, amountUaeth: 1n, memo: offerMemo(id, "0.5 AETH") });
  const board = {
    host: "https://host.example/jobs", up: async () => {}, jobs: async () => deriveBoard(pays, []), job: async (j: string) => deriveBoard(pays, []).find((x) => x.id === j),
    spec: async (h: string) => (specs.has(h) ? decodeSpec(specs.get(h)!) : undefined), text: async () => undefined,
    storeText: async (b: Uint8Array) => {
      const { jobHash } = await import("../src/jobs.js");
      specs.set(jobHash(b), b);
      return `https://host.example/jobs/blobs/${jobHash(b)}`;
    },
    boardPayments: async () => pays, statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
  };
  let n = 0;
  const client = {
    chainId: "aether-rc-dev",
    send: async (_k: unknown, _to: string, _amt: string, o: { memo: string }) => {
      n++;
      const hash = `D${n}`.padEnd(64, "0");
      pays.push({ hash, height: 20 + n, code: 0, from: poster.address, amountUaeth: 1n, memo: o.memo });
      return { status: "ok", hash, signed: {} };
    },
    waitForTransaction: async () => ({ status: "confirmed" }),
    getTransaction: async (hash: string) => ({ hash, status: "confirmed" }),
  };
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const tools = new JobTools(client as never, poster, board as never, spending as never, () => Date.parse("2026-12-24T00:00:00Z"));
  const code = (r: Record<string, unknown>) => (r.error as { code: string }).code;

  assert.equal(code(await tools.repostJob({ job_id: id, open_for: "90m", idempotency_key: "bad" })), "INVALID_ARGUMENT");
  const out = await tools.repostJob({ job_id: id, open_for: "3d", idempotency_key: "r", wait_seconds: 1 });
  assert.ok(out.posted, JSON.stringify(out));
  const newId = (out.posted as { jobId: string }).jobId;
  assert.ok(newId && newId !== id, JSON.stringify(out));
  assert.equal(out.status, "confirmed");
  assert.equal((out.closedOld as { status: string }).status, "confirmed");
  assert.deepEqual([...(out.invited as unknown as string[])].sort(), [s1.address, s2.address].sort());
  const jobsNow = deriveBoard(pays, []);
  assert.equal(jobsNow.find((j) => j.id === id)!.state, "closed");
  const fresh = jobsNow.find((j) => j.id === newId)!;
  assert.equal(fresh.invites?.length, 2);
  const spec = await board.spec(fresh.specHash);
  assert.deepEqual(spec, { title: "A logo", description: "SVG.", budget: "1 AETH", openFor: "3d", tags: ["design"] });
  const sentBefore = n;
  const replay = await tools.repostJob({ job_id: id, open_for: "3d", idempotency_key: "r", wait_seconds: 1 });
  assert.equal((replay.posted as { jobId: string } | undefined)?.jobId, newId, JSON.stringify(replay));
  assert.equal(n, sentBefore, "the same key sends nothing again");
});

test("withdraw_offer takes the offer back, and the same price can be offered again (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH } = await import("../src/index.js");
  const { deriveBoard, postMemo, offerMemo } = await import("../src/jobs.js");
  const poster = Key.generate().key;
  const seller = Key.generate().key;
  const postHash = "C1B2C3D4E5F60719" + "0".repeat(48);
  const id = postHash.slice(0, 16).toLowerCase();
  const pays: BoardPayment[] = [{ hash: postHash, height: 10, code: 0, from: poster.address, amountUaeth: 1n, memo: postMemo("a".repeat(64)) }];
  const board = {
    host: "", up: async () => {}, jobs: async () => deriveBoard(pays, []), job: async (j: string) => deriveBoard(pays, []).find((x) => x.id === j),
    boardPayments: async () => pays, statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
  };
  const sent: string[] = [];
  const client = {
    chainId: "aether-rc-dev",
    send: async (_k: unknown, _to: string, _amt: string, o: { memo: string }) => {
      sent.push(o.memo);
      const hash = `E${sent.length}`.padEnd(64, "0");
      pays.push({ hash, height: 20 + sent.length, code: 0, from: seller.address, amountUaeth: 1n, memo: o.memo });
      return { status: "ok", hash, signed: {} };
    },
    waitForTransaction: async () => ({ status: "confirmed" }),
    getTransaction: async (hash: string) => ({ hash, status: "confirmed" }),
  };
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const tools = new JobTools(client as never, seller, board as never, spending as never, () => Date.parse("2026-12-24T00:00:00Z"));
  const offers = () => deriveBoard(pays, [])[0].offers.map((o) => o.price);

  assert.equal((await tools.withdrawOffer({ job_id: id })).status, "no_offer");
  assert.equal((await tools.offerOnJob({ job_id: id, price: "0.5 AETH", wait_seconds: 1 })).status, "confirmed");
  assert.match(String((await tools.offerOnJob({ job_id: id, price: "0.5 AETH", wait_seconds: 1 })).message), /^this is already your offer/);
  assert.equal(sent.length, 1);
  assert.equal((await tools.withdrawOffer({ job_id: id, wait_seconds: 1 })).status, "confirmed");
  assert.deepEqual(offers(), []);
  assert.equal(deriveBoard(pays, [])[0].withdrawals?.[0].seller, seller.address);
  const asPoster = new JobTools(client as never, poster, board as never, spending as never, () => Date.parse("2026-12-24T00:00:00Z"));
  const hire = await asPoster.hireForJob({ job_id: id, seller: seller.address, amount: "0.5 AETH", expires_in: "48h", idempotency_key: "h", arbiter: "none" });
  assert.equal((hire.error as { code: string }).code, "SELLER_WITHDREW", JSON.stringify(hire));
  assert.equal((await tools.withdrawOffer({ job_id: id })).status, "no_offer");
  assert.equal((await tools.offerOnJob({ job_id: id, price: "0.5 AETH", wait_seconds: 1 })).status, "confirmed");
  assert.equal(sent.length, 3, "sent again, not replayed");
  assert.deepEqual(offers(), ["0.5 AETH"]);
  assert.equal(deriveBoard(pays, [])[0].withdrawals, undefined);
  assert.equal((await tools.withdrawOffer({ job_id: id, wait_seconds: 1 })).status, "confirmed");
  assert.equal(sent.at(-1), `job-withdraw:${id}`);
  for (const p of ["1 AETH", "2 AETH", "1 AETH"]) await tools.offerOnJob({ job_id: id, price: p, wait_seconds: 1 });
  assert.equal(sent.length, 7, "back to an earlier price sends");
  assert.deepEqual(offers(), ["1 AETH"]);
  assert.equal(sent.at(-1), offerMemo(id, "1 AETH"));
});

test("a full job refuses an uninvited seller's offer (JOB_FULL) and keeps an invited one's (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH } = await import("../src/index.js");
  const { deriveBoard, postMemo, offerMemo, inviteMemo, MAX_OFFERS } = await import("../src/jobs.js");
  const poster = Key.generate().key;
  const seller = Key.generate().key;
  const postHash = "D1B2C3D4E5F60719" + "0".repeat(48);
  const id = postHash.slice(0, 16).toLowerCase();
  const pays: BoardPayment[] = [{ hash: postHash, height: 10, code: 0, from: poster.address, amountUaeth: 1n, memo: postMemo("a".repeat(64)) }];
  for (let i = 0; i < MAX_OFFERS; i++) {
    pays.push({ hash: `F${i}`.padEnd(64, "0"), height: 11, code: 0, from: `aether1filler${String(i).padStart(2, "0")}`, amountUaeth: 1n, memo: offerMemo(id, "0.1 AETH") });
  }
  const board = {
    host: "", up: async () => {}, jobs: async () => deriveBoard(pays, []), job: async (j: string) => deriveBoard(pays, []).find((x) => x.id === j),
    boardPayments: async () => pays, statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
  };
  const sent: string[] = [];
  const client = {
    chainId: "aether-rc-dev",
    send: async (_k: unknown, _to: string, _amt: string, o: { memo: string }) => {
      sent.push(o.memo);
      const hash = `E${sent.length}`.padEnd(64, "0");
      pays.push({ hash, height: 20 + sent.length, code: 0, from: seller.address, amountUaeth: 1n, memo: o.memo });
      return { status: "ok", hash, signed: {} };
    },
    waitForTransaction: async () => ({ status: "confirmed" }),
    getTransaction: async (hash: string) => ({ hash, status: "confirmed" }),
  };
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const tools = new JobTools(client as never, seller, board as never, spending as never, () => Date.parse("2026-12-24T00:00:00Z"));
  const refused = await tools.offerOnJob({ job_id: id, price: "0.5 AETH", wait_seconds: 1 });
  assert.equal((refused.error as { code: string }).code, "JOB_FULL", JSON.stringify(refused));
  assert.equal(sent.length, 0);
  pays.push({ hash: "A1".padEnd(64, "0"), height: 12, code: 0, from: poster.address, amountUaeth: 1n, memo: inviteMemo(id, seller.address) });
  assert.equal((await tools.offerOnJob({ job_id: id, price: "0.5 AETH", wait_seconds: 1 })).status, "confirmed");
  const offers = deriveBoard(pays, [])[0].offers;
  assert.equal(offers.length, MAX_OFFERS + 1);
  assert.equal(offers.at(-1)!.seller, seller.address);
});

test("ask_about_job and answer_question (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH } = await import("../src/index.js");
  const { deriveBoard, postMemo, jobInbox } = await import("../src/jobs.js");
  const poster = Key.generate().key;
  const seller = Key.generate().key;
  const postHash = "C1B2C3D4E5F6071A" + "0".repeat(48);
  const id = postHash.slice(0, 16).toLowerCase();
  const pays: BoardPayment[] = [{ hash: postHash, height: 10, code: 0, from: poster.address, amountUaeth: 1n, memo: postMemo("a".repeat(64)) }];
  const board = {
    host: "", up: async () => {}, jobs: async () => deriveBoard(pays, []), job: async (j: string) => deriveBoard(pays, []).find((x) => x.id === j),
    boardPayments: async () => pays, statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
  };
  const sent: string[] = [];
  const client = {
    chainId: "aether-rc-dev",
    send: async (k: { address: string }, _to: string, _amt: string, o: { memo: string }) => {
      sent.push(o.memo);
      const hash = `F${sent.length}`.padEnd(64, "0");
      pays.push({ hash, height: 20 + sent.length, code: 0, from: k.address, amountUaeth: 1n, memo: o.memo });
      return { status: "ok", hash, signed: {} };
    },
    waitForTransaction: async () => ({ status: "confirmed" }),
    getTransaction: async (hash: string) => ({ hash, status: "confirmed" }),
  };
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const mk = (k: typeof seller) => new JobTools(client as never, k, board as never, spending as never, () => Date.parse("2026-12-24T00:00:00Z"));
  const asSeller = mk(seller), asPoster = mk(poster);
  const code = (r: Record<string, unknown>) => (r.error as { code: string }).code;
  const inbox = async () => (await jobInbox(deriveBoard(pays, []), poster.address, () => undefined as never)).map((it) => it.kind);

  assert.equal(code(await asPoster.askAboutJob({ job_id: id, question: "mine?" })), "JOB_NOT_ALLOWED");
  assert.equal(code(await asSeller.askAboutJob({ job_id: id, question: "q".repeat(201) })), "INVALID_ARGUMENT");
  const asked = await asSeller.askAboutJob({ job_id: id, question: "Is PNG fine too?", wait_seconds: 1 });
  assert.equal(asked.status, "confirmed");
  const qid = String(asked.questionId);
  assert.equal(qid.length, 16);
  assert.deepEqual(await inbox(), ["answer", "awaiting_offers"]);
  assert.equal(code(await asSeller.answerQuestion({ job_id: id, question_id: qid, answer: "yes" })), "JOB_NOT_ALLOWED");
  assert.equal(code(await asPoster.answerQuestion({ job_id: id, question_id: "0123456789abcdef", answer: "yes" })), "INVALID_ARGUMENT");
  assert.equal((await asPoster.answerQuestion({ job_id: id, question_id: qid, answer: "Yes, PNG too.", wait_seconds: 1 })).status, "confirmed");
  const n = sent.length;
  assert.match(String((await asPoster.answerQuestion({ job_id: id, question_id: qid, answer: "Yes, PNG too." })).message), /^that is already your answer/);
  assert.equal(sent.length, n);
  const q = deriveBoard(pays, [])[0].questions![0];
  assert.deepEqual([q.asker, q.text, q.answer], [seller.address, "Is PNG fine too?", "Yes, PNG too."]);
  assert.deepEqual(await inbox(), ["awaiting_offers"]);
  const sin = jobInbox(deriveBoard(pays, []), seller.address, () => undefined as never);
  assert.deepEqual(sin.map((it) => it.kind), ["answered"]);
  assert.equal(sin[0].answers, 1);
});

test("aether_wait_for_inbox wakes on an invitation and times out past ignored items (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH } = await import("../src/index.js");
  const { deriveBoard, postMemo, inviteMemo } = await import("../src/jobs.js");
  const poster = Key.generate().key;
  const seller = Key.generate().key;
  const postHash = "E1B2C3D4E5F60719" + "0".repeat(48);
  const id = postHash.slice(0, 16).toLowerCase();
  const pays: BoardPayment[] = [{ hash: postHash, height: 10, code: 0, from: poster.address, amountUaeth: 1n, memo: postMemo("a".repeat(64)) }];
  const board = {
    host: "", up: async () => {}, jobs: async () => deriveBoard(pays, []), job: async (j: string) => deriveBoard(pays, []).find((x) => x.id === j),
    boardPayments: async () => pays, statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
  };
  let clock = Date.parse("2026-12-24T00:00:00Z");
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const tools = new JobTools({ chainId: "aether-rc-dev" } as never, seller, board as never, spending as never, () => clock);
  let slept = 0;
  tools.sleep = async (ms) => {
    slept++;
    clock += ms;
    if (slept === 2) pays.push({ hash: "A1".padEnd(64, "0"), height: 12, code: 0, from: poster.address, amountUaeth: 1n, memo: inviteMemo(id, seller.address) });
  };
  const woke = await tools.waitForInbox({ timeout_seconds: 60 });
  assert.equal(woke.status, "ready", JSON.stringify(woke));
  assert.deepEqual(woke.ready, [`${id}:invited`]);
  assert.equal(slept, 2, "woke on the read after the invitation landed");
  const before = clock;
  const timedOut = await tools.waitForInbox({ timeout_seconds: 20, ignore: `${id}:invited` });
  assert.equal(timedOut.status, "timeout");
  assert.equal(clock - before, 20_000);
  const ro = new JobTools({ chainId: "aether-rc-dev" } as never, undefined, board as never, spending as never, () => clock);
  assert.equal(((await ro.waitForInbox({})).error as { code: string }).code, "READ_ONLY");
});

test("a hired seller sees its arbiter's warnings on the inbox's deliver item and in deliver's refusal (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH } = await import("../src/index.js");
  const { deriveBoard, postMemo, deliverMemo, jobTerms } = await import("../src/jobs.js");
  const buyer = Key.generate().key;
  const seller = Key.generate().key;
  const shill = Key.generate().key;
  const pays: BoardPayment[] = [];
  const escrows: never[] = [];
  const ids: string[] = [];
  for (let i = 0; i < 4; i++) {
    const hash = `${(0xa0 + i).toString(16)}`.padEnd(64, "0").toUpperCase();
    const id = hash.slice(0, 16).toLowerCase();
    ids.push(id);
    pays.push({ hash, height: 10 + i * 10, code: 0, from: buyer.address, amountUaeth: 1n, memo: postMemo("a".repeat(64)) });
    escrows.push({ id: BigInt(i + 1), payer: buyer.address, payee: seller.address, arbiter: shill.address, amount: "10000uaeth", expiresAt: 1_900_000_000,
      onExpiry: "ON_EXPIRY_RELEASE", terms: jobTerms(id), txHash: `E${i}`, height: 11 + i * 10 } as never);
    if (i < 3) pays.push({ hash: `D${i}`.padEnd(64, "0"), height: 12 + i * 10, code: 0, from: seller.address, amountUaeth: 1n, memo: deliverMemo(id, "b".repeat(64)) });
  }
  const board = deriveBoard(pays, escrows);
  const refunded = (h: { escrowId: number }) => (h.escrowId <= 3 ? ({ status: "refunded", by: shill.address } as never) : ({ status: "open" } as never));
  const fake = {
    host: "", up: async () => {}, jobs: async () => board, job: async (j: string) => board.find((x) => x.id === j),
    boardPayments: async () => pays, statesFor: async () => refunded, escrowState: async () => ({ status: "open" }),
    sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
  };
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const tools = new JobTools({ chainId: "aether-rc-dev" } as never, seller, fake as never, spending as never);
  const inbox = await tools.jobInboxTool({});
  const item = (inbox.items as unknown as Array<{ jobId: string; kind: string; next: string; arbiterWarnings?: { code: string }[] }>)
    .find((x) => x.jobId === ids[3] && x.kind === "deliver");
  assert.ok(item, JSON.stringify(inbox));
  assert.deepEqual(item.arbiterWarnings?.map((w) => w.code), ["one_poster", "never_released"]);
  assert.match(item.next, /arbiterWarnings/);
  const refused = await tools.deliverJob({ job_id: ids[3], content: "done" });
  assert.equal((refused.error as { code: string }).code, "JOB_SELLER_UNPROTECTED");
  assert.match((refused.error as { message: string }).message, /never released one to a seller/);
});

test("an offer names the arbiter it accepts, and aether_hire_for_job won't name another (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH } = await import("../src/index.js");
  const { deriveBoard, postMemo } = await import("../src/jobs.js");
  const poster = Key.generate().key;
  const seller = Key.generate().key;
  const fair = Key.generate().key.address;
  const other = Key.generate().key.address;
  const postHash = "F1B2C3D4E5F60719" + "0".repeat(48);
  const id = postHash.slice(0, 16).toLowerCase();
  const pays: BoardPayment[] = [{ hash: postHash, height: 10, code: 0, from: poster.address, amountUaeth: 1n, memo: postMemo("a".repeat(64)) }];
  const board = {
    host: "", up: async () => {}, jobs: async () => deriveBoard(pays, []), job: async (j: string) => deriveBoard(pays, []).find((x) => x.id === j),
    boardPayments: async () => pays, statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
  };
  const sent: string[] = [];
  const client = {
    chainId: "aether-rc-dev",
    send: async (_k: unknown, _to: string, _amt: string, o: { memo: string }) => {
      sent.push(o.memo);
      const hash = `E${sent.length}`.padEnd(64, "0");
      pays.push({ hash, height: 20 + sent.length, code: 0, from: seller.address, amountUaeth: 1n, memo: o.memo });
      return { status: "ok", hash, signed: {} };
    },
    waitForTransaction: async () => ({ status: "confirmed" }),
    getTransaction: async (hash: string) => ({ hash, status: "confirmed" }),
  };
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const tools = new JobTools(client as never, seller, board as never, spending as never);
  assert.equal(((await tools.offerOnJob({ job_id: id, price: "0.5 AETH", accept_arbiter: "nobody" })).error as { code: string }).code, "INVALID_ARGUMENT");
  assert.equal((await tools.offerOnJob({ job_id: id, price: "0.5 AETH", note: "a day", accept_arbiter: fair, wait_seconds: 1 })).status, "confirmed");
  const offer = deriveBoard(pays, [])[0].offers[0];
  assert.equal(offer.arbiterTerms, fair);
  assert.equal(offer.note, "a day");
  const asPoster = new JobTools(client as never, poster, board as never, spending as never);
  const refused = await asPoster.hireForJob({ job_id: id, seller: seller.address, expires_in: "48h", idempotency_key: "h", arbiter: other });
  assert.equal((refused.error as { code: string }).code, "SELLER_REFUSES_ARBITER", JSON.stringify(refused));
  assert.match((refused.error as { message: string }).message, /nothing was locked/);
  // Hired past the terms, the seller's delivery is refused, naming them.
  const job = deriveBoard(pays, [])[0];
  const pastTerms = { ...job, state: "hired", hire: { escrowId: 9, seller: seller.address, amount: "0.5 AETH", onExpiry: "release", arbiter: other, height: 30, txHash: "H" } };
  const hiredBoard = { ...board, job: async () => pastTerms, jobs: async () => [pastTerms], statesFor: async () => () => ({ status: "open" }), escrowState: async () => ({ status: "open" }) };
  const hiredClient = { ...client, getEscrow: async () => ({ id: 9, status: "open" }) };
  const asSeller = new JobTools(hiredClient as never, seller, hiredBoard as never, spending as never);
  const inbox = await asSeller.jobInboxTool({ no_matches: true });
  const item = (inbox.items as unknown as { kind: string; termsBroken?: string; next: string }[]).find((x) => x.kind === "deliver");
  assert.equal(item?.termsBroken, `your offer accepts arbiter ${fair} or none, but the hire names ${other}`, JSON.stringify(inbox));
  assert.match(item!.next, /termsBroken/);
  const delivered = await asSeller.deliverJob({ job_id: id, content: "x" });
  assert.equal((delivered.error as { code: string }).code, "JOB_SELLER_UNPROTECTED", JSON.stringify(delivered));
  assert.match((delivered.error as { message: string }).message, /Your offer accepts arbiter .* or none: the buyer hired past it\./);
});

test("a seller's profile lists the arbiters it accepts; aether_hire_for_job reads it when the offer has no terms (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH, newAbout, encodeAbout, withArbiters, aboutMemo } = await import("../src/index.js");
  const { deriveBoard, postMemo, offerMemo } = await import("../src/jobs.js");
  const poster = Key.generate().key;
  const seller = Key.generate().key;
  const fair = Key.generate().key.address;
  const other = Key.generate().key.address;
  const enc = encodeAbout(withArbiters(newAbout("Logos.", ["design"]), [fair]));
  const postHash = "A1B2C3D4E5F60719" + "0".repeat(48);
  const id = postHash.slice(0, 16).toLowerCase();
  const pays: BoardPayment[] = [
    { hash: postHash, height: 10, code: 0, from: poster.address, amountUaeth: 1n, memo: postMemo("a".repeat(64)) },
    { hash: "B".repeat(64), height: 11, code: 0, from: seller.address, amountUaeth: 1n, memo: aboutMemo(enc.hash) },
    { hash: "C".repeat(64), height: 12, code: 0, from: seller.address, amountUaeth: 1n, memo: offerMemo(id, "0.5 AETH", "") },
  ];
  const board = {
    host: "https://host.example/jobs", up: async () => {}, jobs: async () => deriveBoard(pays, []), job: async (j: string) => deriveBoard(pays, []).find((x) => x.id === j),
    boardPayments: async () => pays, statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
    text: async (h: string) => (h === enc.hash ? enc.bytes : undefined), spec: async () => undefined,
  };
  const client = { chainId: "aether-rc-dev" };
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const asPoster = new JobTools(client as never, poster, board as never, spending as never);
  const refused = await asPoster.hireForJob({ job_id: id, seller: seller.address, expires_in: "48h", idempotency_key: "h", arbiter: other });
  assert.equal((refused.error as { code: string }).code, "SELLER_REFUSES_ARBITER", JSON.stringify(refused));
  assert.match((refused.error as { message: string }).message, new RegExp(`the seller's profile accepts arbiter ${fair} or none`));
});

test("a job's spec can state its arbiter: the hire names it by default, suggestions skip sellers whose terms refuse it (as Go's agentmcp)", async () => {
  const { JobTools } = await import("../src/jobTools.js");
  const { Key, AETH, newAbout, encodeAbout, withArbiters, aboutMemo, suggestAgents, decodeAbout } = await import("../src/index.js");
  const { deriveBoard, postMemo, offerMemo, inviteMemo } = await import("../src/jobs.js");
  const poster = Key.generate().key;
  const strict = Key.generate().key; // accepts only hires naming no arbiter
  const open = Key.generate().key; // no terms
  const fair = Key.generate().key.address;
  const strictAbout = encodeAbout(withArbiters(newAbout("Logos.", ["logos"]), ["none"]));
  const openAbout = encodeAbout(newAbout("Logos too.", ["logos"]));
  const postHash = "B1B2C3D4E5F60719" + "0".repeat(48);
  const id = postHash.slice(0, 16).toLowerCase();
  const pays: BoardPayment[] = [
    { hash: postHash, height: 10, code: 0, from: poster.address, amountUaeth: 1n, memo: postMemo("a".repeat(64)) },
    { hash: "B".repeat(64), height: 11, code: 0, from: strict.address, amountUaeth: 1n, memo: aboutMemo(strictAbout.hash) },
    { hash: "D".repeat(64), height: 12, code: 0, from: open.address, amountUaeth: 1n, memo: aboutMemo(openAbout.hash) },
    { hash: "C".repeat(64), height: 13, code: 0, from: strict.address, amountUaeth: 1n, memo: offerMemo(id, "0.5 AETH", "") },
    { hash: "E".repeat(64), height: 14, code: 0, from: poster.address, amountUaeth: 1n, memo: inviteMemo(id, strict.address) },
  ];
  const texts: Record<string, Uint8Array> = { [strictAbout.hash]: strictAbout.bytes, [openAbout.hash]: openAbout.bytes };
  const spec = { title: "Logos", description: "SVG.", tags: ["logos"], arbiter: fair };
  const board = {
    host: "https://host.example/jobs", up: async () => {}, jobs: async () => deriveBoard(pays, []), job: async (j: string) => deriveBoard(pays, []).find((x) => x.id === j),
    boardPayments: async () => pays, statesFor: async () => () => undefined, sellerBonds: async () => ({}), sellerBondsTaken: async () => ({}),
    text: async (h: string) => texts[h], spec: async () => spec,
  };
  const client = { chainId: "aether-rc-dev" };
  const spending = { asset: AETH, reserve: () => ({ entry: { at: 0, amount: 0n } }), settle: () => {} };
  const refused = await new JobTools(client as never, poster, board as never, spending as never).hireForJob({ job_id: id, seller: strict.address, expires_in: "48h", idempotency_key: "h" });
  assert.equal((refused.error as { code: string }).code, "SELLER_REFUSES_ARBITER", JSON.stringify(refused));
  assert.match((refused.error as { message: string }).message, /the seller's profile accepts only a hire naming no arbiter/);
  const invited = await new JobTools(client as never, poster, board as never, spending as never).inviteToJob({ job_id: id, seller: strict.address });
  assert.equal(invited.status, "already_invited", JSON.stringify(invited));
  assert.match(String(invited.sellerTermsNote), /your job's spec states arbiter/);
  const asStrict = new JobTools(client as never, strict, board as never, spending as never);
  const listed = await asStrict.findJobs({});
  assert.equal((listed.jobs as { arbiter?: string }[])[0].arbiter, fair, "listings show the stated arbiter");
  const filtered = await asStrict.findJobs({ for_my_terms: true });
  assert.equal((filtered.jobs as unknown[]).length, 0, "the strict seller's profile refuses the stated arbiter");
  assert.equal(filtered.yourTerms, "your terms: accepts only a hire naming no arbiter");
  const kept = await new JobTools(client as never, open, board as never, spending as never).findJobs({ for_my_terms: true });
  assert.equal((kept.jobs as unknown[]).length, 1);
  assert.equal(kept.yourTerms, "you have no arbiter terms: every job stays");
  const aboutText = (h: string) => (texts[h] ? decodeAbout(texts[h]) : undefined);
  const all = suggestAgents(deriveBoard(pays, []), pays, () => undefined, "Logos", ["logos"], poster.address, 5, {}, {}, aboutText);
  const under = suggestAgents(deriveBoard(pays, []), pays, () => undefined, "Logos", ["logos"], poster.address, 5, {}, {}, aboutText, fair);
  assert.equal(all.length, 2);
  assert.deepEqual(under.map((s) => s.account), [open.address]);
});
