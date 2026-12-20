import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  AgentReader, parseLinks, linkOn, listsAetherAccount, fetchRegistration, tokenURICall, getClientsCall, getSummaryCall, decodeAbiString,
  decodeAddressList, decodeSummary, formatDecimal, IDENTITY_REGISTRY, REPUTATION_REGISTRY, AETHER_REPORTER, BASE_CHAIN_ID, type BoardPayment,
  type Job, type JobBoard,
} from "../src/index.js";
import { JobTools } from "../src/jobTools.js";

// clients/testdata/erc8004.json: Go's packages erc8004 and jobs (clients/vectors/erc8004_vectors_test.go).
const v = JSON.parse(readFileSync(new URL("../../../testdata/erc8004.json", import.meta.url), "utf8"));
const payments = (): BoardPayment[] => (v.payments as { hash: string; height: number; code: number; from: string; amountUaeth: string; memo: string }[])
  .map((p) => ({ hash: p.hash, height: p.height, code: p.code, from: p.from, amountUaeth: BigInt(p.amountUaeth), memo: p.memo }));

test("erc8004: registries and reporter are Go's", () => {
  assert.equal(BASE_CHAIN_ID, v.chainId);
  assert.equal(IDENTITY_REGISTRY, v.identity);
  assert.equal(REPUTATION_REGISTRY, v.reputation);
  assert.equal(AETHER_REPORTER, v.reporter);
});

test("erc8004: call data matches Go's (and eth_abi's)", () => {
  const id = BigInt(v.agentId);
  assert.equal(tokenURICall(id), v.calls.tokenURI);
  assert.equal(getClientsCall(id), v.calls.getClients);
  assert.equal(getSummaryCall(id, [v.reporter], v.tag1, ""), v.calls.getSummary);
});

test("erc8004: returns decode as Go decodes them", () => {
  assert.equal(decodeAbiString(v.returns.tokenURI), v.returns.uri);
  assert.deepEqual(decodeAddressList(v.returns.clients), v.returns.clientList);
  const s = decodeSummary(v.returns.summary);
  assert.equal(s.count, BigInt(v.returns.summaryCount));
  assert.equal(formatDecimal(s.value, s.decimals), v.returns.summaryAverage);
  const n = decodeSummary(v.returns.summaryNegative);
  assert.equal(formatDecimal(n.value, n.decimals), v.returns.summaryNegativeAverage);
  for (const d of v.decimals) assert.equal(formatDecimal(BigInt(d.value), d.decimals), d.text);
  assert.throws(() => decodeSummary("00"));
  assert.throws(() => decodeAbiString("00".repeat(31) + "40" + "00".repeat(32)));
});

test("erc8004: link memos read as Go reads them", () => {
  assert.deepEqual(parseLinks(payments()), v.links);
  const l = linkOn(parseLinks(payments()), Object.keys(v.links)[0], 8453);
  assert.equal(l?.agentId, "1237117");
});

test("erc8004: a registration names an account back as Go says", async () => {
  for (const r of v.registrations) {
    assert.equal(listsAetherAccount(JSON.parse(r.file), r.account), r.lists, r.file);
    const viaData = await fetchRegistration("data:application/json;base64," + Buffer.from(r.file).toString("base64"));
    assert.equal(listsAetherAccount(viaData, r.account), r.lists);
  }
  await assert.rejects(fetchRegistration("ipfs://x"), /only https and data/);
  await assert.rejects(fetchRegistration("http://example.com/r.json"), /only https and data/);
  await assert.rejects(fetchRegistration("data:text/plain,{}"), /application\/json/);
});

/** A Base node answering the three reads and a registration host. */
function fakeBase(file: string, opts: { revert?: boolean } = {}) {
  const calls: string[] = [];
  const uri = "https://agent.example/registration.json";
  const uriReturn = "0x" + "20".padStart(64, "0") + Buffer.from(uri).length.toString(16).padStart(64, "0") + Buffer.from(uri).toString("hex").padEnd(Math.ceil(uri.length / 32) * 64, "0");
  const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = String(input);
    if (url === uri) return new Response(file, { status: 200 });
    const req = JSON.parse(String(init?.body));
    const { to, data } = req.params[0] as { to: string; data: string };
    calls.push(data.slice(2, 10));
    let result = "";
    if (to === IDENTITY_REGISTRY && data.slice(2) === tokenURICall(BigInt(v.agentId))) {
      if (opts.revert) return Response.json({ jsonrpc: "2.0", id: req.id, error: { code: 3, message: "execution reverted" } });
      result = uriReturn;
    } else if (to === REPUTATION_REGISTRY && data.slice(2) === getClientsCall(BigInt(v.agentId))) result = "0x" + v.returns.clients;
    else if (to === REPUTATION_REGISTRY && data.slice(2) === v.calls.getSummary) result = "0x" + v.returns.summary;
    else return Response.json({ jsonrpc: "2.0", id: req.id, error: { code: -32000, message: "unexpected call" } });
    return Response.json({ jsonrpc: "2.0", id: req.id, result });
  }) as typeof fetch;
  return { fetchImpl, calls };
}

test("erc8004: AgentReader reads a linked agent, then caches it", async () => {
  const account = Object.keys(v.links)[0];
  const base = fakeBase(JSON.stringify({ name: "Seller", services: [{ name: "aether", endpoint: account }] }));
  const r = new AgentReader({ rpc: "https://base.example", fetch: base.fetchImpl });
  const info = await r.agent(account, v.agentId, "L1");
  assert.deepEqual(info, { chainId: 8453, agentId: v.agentId, linkTx: "L1", linked: true, name: "Seller", feedbackGivers: 2, aetherOutcomes: { count: 3, average: "66.67" } });
  const n = base.calls.length;
  assert.equal((await r.agent(account, v.agentId, "L1")).linked, true);
  assert.equal(base.calls.length, n, "cached");
});

test("erc8004: a one-sided claim and a missing agent say so", async () => {
  const account = Object.keys(v.links)[0];
  const one = await new AgentReader({ fetch: fakeBase(JSON.stringify({ name: "Other", services: [{ name: "aether", endpoint: "aether1other" }] })).fetchImpl }).agent(account, v.agentId, "L1");
  assert.equal(one.linked, false);
  assert.match(one.problem!, /one-sided/);
  const gone = await new AgentReader({ fetch: fakeBase("{}", { revert: true }).fetchImpl }).agent(account, v.agentId, "L1");
  assert.equal(gone.linked, false);
  assert.match(gone.problem!, /no such agent/);
});

test("erc8004: aether_get_job shows a linked seller's agent", async () => {
  const seller = Object.keys(v.links)[0];
  const job: Job = {
    id: "00112233aabbccdd", state: "open", poster: "aether1poster", txHash: "P", height: 5, specHash: "00", offers: [{ seller, price: "1 AETH", note: "", txHash: "O", height: 6 }],
    deliveries: [],
  } as unknown as Job;
  const base = fakeBase(JSON.stringify({ name: "Seller", services: [{ name: "aether", endpoint: seller }] }));
  const board = {
    host: null, agents: new AgentReader({ fetch: base.fetchImpl }),
    job: async () => job, jobs: async () => [job], statesFor: async () => () => undefined, escrowState: async () => undefined,
    links: async () => parseLinks(payments()),
    sellerBonds: async () => ({}),
    sellerBondsTaken: async (sellers: string[]) => (sellers.includes(seller) ? { [seller]: { times: 1, taken: "1 AETH" } } : {}),
  } as unknown as JobBoard;
  const tools = new JobTools({} as never, undefined, board, {} as never);
  const out = await tools.getJob({ job_id: job.id }) as Record<string, any>;
  assert.equal(out.error, undefined, JSON.stringify(out.error));
  assert.equal(out.sellerBondsTaken[seller].taken, "1 AETH");
  assert.equal(out.sellerAgents[seller].linked, true);
  assert.equal(out.sellerAgents[seller].agentId, v.agentId);
  assert.deepEqual(out.sellerAgents[seller].aetherOutcomes, { count: 3, average: "66.67" });

  const off = new JobTools({} as never, undefined, { ...board, agents: null } as unknown as JobBoard, {} as never);
  assert.equal((await off.getJob({ job_id: job.id }) as Record<string, unknown>).sellerAgents, undefined);
});

test("erc8004: aether_link_erc8004_agent checks Base first and sends only what changes", async () => {
  const me = "aether1seller0000000000000000000000000000000000000000000000000a";
  let file = JSON.stringify({ name: "Seller", services: [{ name: "aether", endpoint: "aether1someoneelse" }] });
  const base = fakeBase("");
  const reader = new AgentReader({ fetch: (async (input: string | URL | Request, init?: RequestInit) => {
    if (String(input) === "https://agent.example/registration.json") return new Response(file, { status: 200 });
    const req = JSON.parse(String(init?.body));
    const data = (req.params[0] as { data: string }).data.slice(2);
    if (data.startsWith(tokenURICall(0n).slice(0, 8)) && data !== tokenURICall(BigInt(v.agentId))) {
      return Response.json({ jsonrpc: "2.0", id: req.id, error: { code: 3, message: "execution reverted" } });
    }
    return base.fetchImpl(input, init);
  }) as typeof fetch });

  // The board: the memos this account sent, read back as payments.
  const pays: BoardPayment[] = [];
  const board = {
    agents: reader,
    linkState: async (account: string, chain: number) => {
      const { lastLinkMemo } = await import("../src/erc8004.js");
      return { current: linkOn(parseLinks(pays), account, chain), lastMemoTx: lastLinkMemo(pays, account, chain) };
    },
  } as unknown as JobBoard;
  let n = 0;
  const sent: string[] = [];
  const client = {
    send: async (_k: unknown, to: string, amount: string, o: { memo: string }) => {
      assert.equal(amount, "1uaeth");
      const hash = `TX${++n}`;
      sent.push(o.memo);
      pays.push({ hash, height: 100 + n, code: 0, from: me, amountUaeth: 1n, memo: o.memo });
      return { hash, status: "pending", code: 0, log: "", signed: {} };
    },
    waitForTransaction: async () => ({ status: "confirmed" }),
  };
  const spending = { asset: { denom: "uaeth" }, reserve: () => ({ entry: { at: 0, amount: 1n } }), settle: () => {} };
  const tools = new JobTools(client as never, { address: me } as never, board, spending as never);
  const link = (a: Record<string, unknown>) => tools.linkERC8004Agent(a) as Promise<Record<string, any>>;

  assert.equal((await link({ agent_id: "0" + v.agentId })).error.code, "INVALID_ARGUMENT");
  const refused = await link({ agent_id: v.agentId });
  assert.equal(refused.error.code, "ERC8004_NOT_LINKED");
  assert.ok(refused.error.message.includes(`{"name": "aether", "endpoint": "${me}"}`), refused.error.message);
  assert.equal((await link({ agent_id: "43" })).error.message.includes("no agent 43"), true);
  assert.equal(sent.length, 0, "nothing sent while the registration doesn't name the account");

  file = JSON.stringify({ name: "Seller", services: [{ name: "aether", endpoint: me }] });
  const linked = await link({ agent_id: v.agentId });
  assert.equal(linked.status, "confirmed", JSON.stringify(linked));
  assert.equal(linked.agent.linked, true);
  assert.deepEqual(sent, [`erc8004:8453:${v.agentId}`]);
  assert.equal((await link({ agent_id: v.agentId })).status, "already_linked");

  assert.equal((await link({ agent_id: "none" })).status, "confirmed");
  assert.equal((await link({ agent_id: "none" })).status, "not_linked");
  file = JSON.stringify({ name: "Seller", services: [] });
  const one = await link({ agent_id: v.agentId, allow_one_sided: true });
  assert.equal(one.status, "confirmed");
  assert.match(one.message, /one-sided/);
  assert.deepEqual(sent, [`erc8004:8453:${v.agentId}`, "erc8004:8453:none", `erc8004:8453:${v.agentId}`], "a relink after an unlink is a new memo");
});
