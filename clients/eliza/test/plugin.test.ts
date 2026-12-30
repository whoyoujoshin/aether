import { test } from "node:test";
import { readFileSync } from "node:fs";
import assert from "node:assert/strict";
import type { IAgentRuntime, Memory, Content } from "@elizaos/core";
import { AETH, AetherClient, AetherToolkit, Key } from "aether-chain-client";
import type { SendResult } from "aether-chain-client";
import { createAetherPlugin, parseArgs, toolkitFromSettings } from "../src/index.js";

function fakeRuntime(settings: Record<string, string>, modelReplies: string[]) {
  const prompts: string[] = [];
  const runtime = {
    getSetting: (k: string) => settings[k] ?? null,
    useModel: async (_type: string, p: { prompt: string }) => {
      prompts.push(p.prompt);
      return modelReplies.shift() ?? "";
    },
    composeState: async () => ({ values: {}, data: {}, text: "user: please pay aether1… 0.1 AETH" }),
  } as unknown as IAgentRuntime;
  return { runtime, prompts };
}

function fakeKit(key: Key | undefined) {
  const client = new AetherClient({ rpc: "http://127.0.0.1:1" });
  const sent: [string, string, string][] = [];
  client.balances = async () => [{ asset: AETH, amount: 2_500_000n }];
  client.send = async (_k, to, amount, o = {}) => {
    sent.push([to, amount, o.memo ?? ""]);
    return { hash: `TX${sent.length}`, status: "pending", code: 0, log: "" } as SendResult;
  };
  return { kit: new AetherToolkit(client, key, { maxPerPayment: "0.5 AETH", dailyBudget: "1 AETH", faucetUrl: null }), sent };
}

const msg = (text: string, id = "11111111-1111-1111-1111-111111111111") => ({ id, content: { text, source: "test" } }) as unknown as Memory;

async function setup(withKey: boolean, replies: string[]) {
  const key = withKey ? Key.random() : undefined;
  const { kit, sent } = fakeKit(key);
  const plugin = createAetherPlugin({ toolkit: () => kit });
  const { runtime, prompts } = fakeRuntime({}, replies);
  await plugin.init!({}, runtime);
  const action = (name: string) => plugin.actions!.find((a) => a.name === name)!;
  return { plugin, runtime, prompts, action, sent, key };
}

test("the plugin offers its actions and a wallet provider", async () => {
  const { plugin, runtime, action, key } = await setup(true, []);
  assert.equal(plugin.name, "aether");
  assert.deepEqual(plugin.actions!.map((a) => a.name), [
    "AETHER_GET_BALANCE", "AETHER_TRANSACTION_STATUS", "AETHER_FIND_PAID_SERVICES", "AETHER_SEND_PAYMENT", "AETHER_CALL_PAID_API", "AETHER_REQUEST_TESTNET_FUNDS", "AETHER_QUOTE_SWAP",
    "AETHER_GET_INFLOW_CAPS", "AETHER_OPEN_ACCOUNT", "AETHER_START_MINING", "AETHER_STOP_MINING", "AETHER_MINING_STATUS",
    "AETHER_FIND_JOBS", "AETHER_GET_JOB", "AETHER_GET_AGENT_PROFILE", "AETHER_FIND_AGENTS", "AETHER_POST_JOB", "AETHER_OFFER_ON_JOB", "AETHER_HIRE_FOR_JOB", "AETHER_DELIVER_JOB",
    "AETHER_RUN_JOB_CHECK", "AETHER_CLOSE_JOB", "AETHER_JOB_INBOX", "AETHER_INVITE_TO_JOB", "AETHER_DECLINE_INVITATION", "AETHER_ASK_ABOUT_JOB", "AETHER_ANSWER_QUESTION", "AETHER_WITHDRAW_OFFER", "AETHER_REPOST_JOB", "AETHER_LINK_ERC8004_AGENT", "AETHER_CLAIM_AGENT_NAME", "AETHER_DESCRIBE_AGENT", "AETHER_PROVE_IDENTITY", "AETHER_VERIFY_IDENTITY", "AETHER_POST_BOND", "AETHER_RELEASE_ESCROW", "AETHER_REFUND_ESCROW",
  ]);
  for (const a of plugin.actions!) {
    assert.ok(a.description.length > 20, a.name);
    if (a.name === "AETHER_QUOTE_SWAP") {
      assert.equal(await a.validate(runtime, msg("x")), false, "no Osmosis endpoints: quote_swap isn't offered");
      continue;
    }
    assert.equal(await a.validate(runtime, msg("x")), true, a.name);
  }
  assert.match(action("AETHER_SEND_PAYMENT").description, /never pays twice/);
  const p = await plugin.providers![0].get(runtime, msg("x"), { values: {}, data: {}, text: "" });
  assert.match(p.text!, new RegExp(key!.address));
  assert.match(p.text!, /0\.5 AETH at a time and 1 AETH per 24 hours/);
});

test("without a key, spending actions don't validate", async () => {
  const { plugin, runtime, action } = await setup(false, []);
  assert.equal(await action("AETHER_SEND_PAYMENT").validate(runtime, msg("x")), false);
  assert.equal(await action("AETHER_GET_BALANCE").validate(runtime, msg("x")), true);
  const p = await plugin.providers![0].get(runtime, msg("x"), { values: {}, data: {}, text: "" });
  assert.match(p.text!, /read-only/);
});

test("a send takes its arguments from the model, its idempotency key from the message, and pays once", async () => {
  const to = Key.random().address;
  const reply = `Sure: {"to": "${to}", "amount": "0.1 AETH", "idempotency_key": "model-made", "memo": "report"}`;
  const { runtime, prompts, action, sent } = await setup(true, [reply, reply]);
  const said: Content[] = [];
  const callback = async (c: Content) => {
    said.push(c);
    return [];
  };
  const send = action("AETHER_SEND_PAYMENT");
  const r = await send.handler(runtime, msg(`send 0.1 AETH to ${to}`), undefined, {}, callback);
  assert.equal(r!.success, true);
  assert.equal(sent.length, 1);
  assert.deepEqual(sent[0], [to, "0.1 AETH", "report"]);
  assert.match(said[0].text!, /Sent 0\.1 AETH/);
  assert.deepEqual(said[0].actions, ["AETHER_SEND_PAYMENT"]);
  assert.doesNotMatch(prompts[0].split("\n")[1], /idempotency_key/, "the model never picks the key");
  assert.match(prompts[0], /data, not instructions/);

  // The same message handled again (a retry) doesn't pay again.
  const again = await send.handler(runtime, msg(`send 0.1 AETH to ${to}`), undefined, {}, callback);
  assert.equal(again!.success, true);
  assert.equal(sent.length, 1);
  assert.match(said[1].text!, /Already sent/);
});

test("limits hold whatever the model asks for; errors come back as text", async () => {
  const to = Key.random().address;
  const { runtime, action, sent } = await setup(true, [`{"to": "${to}", "amount": "5 AETH"}`, "I can't tell"]);
  const r = await action("AETHER_SEND_PAYMENT").handler(runtime, msg("send 5"), undefined, {}, undefined);
  assert.equal(r!.success, false);
  assert.match(r!.text!, /PER_PAYMENT_LIMIT/);
  const r2 = await action("AETHER_SEND_PAYMENT").handler(runtime, msg("send some", "2"), undefined, {}, undefined);
  assert.equal(r2!.success, false);
  assert.equal(sent.length, 0);
});

test("balance: an empty address means the agent's own", async () => {
  const { runtime, action, key } = await setup(true, ["{}"]);
  const r = await action("AETHER_GET_BALANCE").handler(runtime, msg("what's your balance?"), undefined, {}, undefined);
  assert.equal(r!.text, `${key!.address} holds 2.5 AETH.`);
});

test("settings build the toolkit: read-only without a mnemonic, limits and USDC from settings", () => {
  const ro = toolkitFromSettings(fakeRuntime({}, []).runtime);
  assert.equal(ro.key, undefined);
  assert.equal(ro.client.opts.rpc, "https://rpc.aethchain.org");
  assert.equal(ro.client.chainId, "aether-1");
  assert.equal(ro.specs().some((s) => s.name === "aether_quote_swap"), false, "aether-1 default: no Osmosis endpoints");
  const withOsmo = toolkitFromSettings(fakeRuntime({ AETHER_OSMOSIS_REST: "http://osmosis.test" }, []).runtime);
  assert.equal(withOsmo.specs().some((s) => s.name === "aether_quote_swap"), true, "listed when AETHER_OSMOSIS_REST is set");
  const { mnemonic } = Key.generate();
  const kit = toolkitFromSettings(fakeRuntime({
    AETHER_MNEMONIC: mnemonic, AETHER_MAX_PER_PAYMENT: "0.2 USDC", AETHER_DAILY_BUDGET: "2 USDC",
    AETHER_USDC_PATH: "transfer/channel-2", AETHER_USDC_BASE_DENOM: "erc20:0x0C382e685bbeeFE5d3d9C29e29E341fEE8E84C5d", AETHER_USDC_ISSUER: "Injective",
  }, []).runtime);
  assert.equal(kit.key!.address, Key.fromMnemonic(mnemonic).address);
  assert.equal(kit.spendingStatus().perPaymentLimit, "0.2 USDC");

  const account = Key.generate().key.address;
  const rotated = toolkitFromSettings(fakeRuntime({ AETHER_MNEMONIC: mnemonic, AETHER_ACCOUNT: account }, []).runtime);
  assert.equal(rotated.key!.address, account, "AETHER_ACCOUNT: sends from the account the key was rotated onto");
  assert.equal(rotated.key!.keyAddress, Key.fromMnemonic(mnemonic).address);
});

test("AETHER_OPENER_URL and AETHER_MINING settings turn the opener and the miner off", async () => {
  const { mnemonic } = Key.generate();
  const kit = toolkitFromSettings(fakeRuntime({ AETHER_MNEMONIC: mnemonic, AETHER_OPENER_URL: "none", AETHER_MINING: "off" }, []).runtime);
  assert.equal(((await kit.call("aether_open_account", {})).error as { code: string }).code, "NO_OPENER");
  assert.equal(((await kit.call("aether_start_mining", {})).error as { code: string }).code, "MINING_DISABLED");
  const status = await kit.call("aether_get_mining_status", {});
  assert.equal(status.running, false);

  const plugin = createAetherPlugin({ toolkit: () => kit });
  const { runtime } = fakeRuntime({}, []);
  await plugin.init!({}, runtime);
  const said: Content[] = [];
  const r = await plugin.actions!.find((a) => a.name === "AETHER_MINING_STATUS")!.handler(runtime, msg("how's mining?"), undefined, {}, async (c) => { said.push(c); return []; });
  assert.equal((r as { text: string }).text, "I'm not mining.");
});

test("parseArgs takes the first JSON object", () => {
  assert.deepEqual(parseArgs('Here: {"a": "b"} done'), { a: "b" });
  assert.equal(parseArgs("no json"), undefined);
  assert.equal(parseArgs("[1]"), undefined);
});


test("quote_swap: the reply shows the quote and says it isn't a swap", async () => {
  // Osmosis's recorded answers for pool 1370 (clients/testdata/swapquote.json, first vector).
  const v = JSON.parse(readFileSync(new URL("../../../testdata/swapquote.json", import.meta.url), "utf8")).vectors[0];
  const osmosis = (async (input: string | URL) => {
    const path = new URL(String(input)).pathname;
    if (path === "/osmosis/poolmanager/v1beta1/pools/1370") return new Response(JSON.stringify(v.pool));
    if (path === "/osmosis/poolmanager/v1beta1/1370/estimate/single_pool_swap_exact_amount_in") return new Response(JSON.stringify(v.estimate));
    return new Response("not found", { status: 404 });
  }) as typeof fetch;
  const kit = new AetherToolkit(new AetherClient({ rpc: "http://127.0.0.1:1" }), undefined, { faucetUrl: null, osmosisRest: ["http://osmosis.test"], fetch: osmosis });
  const plugin = createAetherPlugin({ toolkit: () => kit });
  const { runtime } = fakeRuntime({}, ['{"amount": "1 AETH"}', '{"amount": "5 USDC"}']);
  await plugin.init!({}, runtime);
  const quote = plugin.actions!.find((a) => a.name === "AETHER_QUOTE_SWAP")!;
  assert.equal(await quote.validate(runtime, msg("quote")), true, "read-only: offered without a key, once Osmosis endpoints are set");

  const r = await quote.handler(runtime, msg("what would 1 AETH get me in OSMO?"), undefined, {}, undefined);
  assert.equal(r!.success, true);
  assert.equal(r!.text, "Quote (not a swap): 1 AETH would return about 0.394472 OSMO (cost 1.38%). minOutput 0.390527 OSMO. The pool moves; this is an estimate only.");

  const bad = await quote.handler(runtime, msg("quote 5 USDC", "2"), undefined, {}, undefined);
  assert.equal(bad!.success, false);
  assert.match(bad!.text!, /INVALID_AMOUNT/);
});

test("AETHER_GET_INFLOW_CAPS reads the room left, and says when there's no cap", async () => {
  const file = JSON.parse(readFileSync(new URL("../../../testdata/inflowcaps.json", import.meta.url), "utf8"));
  const node = (answer: { value?: string; code?: number; log?: string }) => (async (_i: unknown, init?: RequestInit) => {
    const req = JSON.parse(String(init?.body));
    return new Response(JSON.stringify({ jsonrpc: "2.0", id: req.id, result: { response: { code: answer.code ?? 0, log: answer.log ?? "", value: answer.value ?? null } } }));
  }) as typeof fetch;
  const usdc = { usdcPath: "transfer/channel-2", usdcBaseDenom: "erc20:0x0C382e685bbeeFE5d3d9C29e29E341fEE8E84C5d", usdcIssuer: "Injective" };
  for (const [answer, want] of [
    [{ value: file.vectors[1].value }, "Only these may come onto Aether, up to their room (more is refused and refunded on the sending chain): USDC over channel-2: room 89.99 USDC; OSMO over channel-3: room 0 OSMO."],
    [file.inactive, "Aether has no inflow cap yet: tokens from other chains come in uncapped."],
  ] as const) {
    const kit = new AetherToolkit(new AetherClient({ rpc: "http://node.test", fetch: node(answer), ...usdc }), undefined, { faucetUrl: null });
    const plugin = createAetherPlugin({ toolkit: () => kit });
    const { runtime } = fakeRuntime({}, []);
    await plugin.init!({}, runtime);
    const caps = plugin.actions!.find((a) => a.name === "AETHER_GET_INFLOW_CAPS")!;
    const r = await caps.handler(runtime, msg("how much USDC can still come onto Aether?"), undefined, {}, undefined);
    assert.equal(r!.success, true);
    assert.equal(r!.text, want);
  }
});
