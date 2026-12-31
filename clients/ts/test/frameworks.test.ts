import { test } from "node:test";
import assert from "node:assert/strict";
import { AETH, AetherClient, AetherToolkit, Key } from "../src/index.js";
import type { SendResult } from "../src/index.js";
import { aetherActionProvider } from "../src/agentkit.js";
import { aether } from "../src/goat.js";
import { aetherTools } from "../src/aiSdk.js";

function setup() {
  const client = new AetherClient({ rpc: "http://127.0.0.1:1" });
  const sent: [string, string, string][] = [];
  client.balances = async () => [{ asset: AETH, amount: 1_000_000n }];
  client.send = async (_k, to, amount, o = {}) => {
    sent.push([to, amount, o.memo ?? ""]);
    return { hash: `TX${sent.length}`, status: "pending", code: 0, log: "" } as SendResult;
  };
  const kit = new AetherToolkit(client, Key.random(), { maxPerPayment: "0.5 AETH", dailyBudget: "1 AETH", faucetUrl: null });
  return { kit, sent, to: Key.random().address };
}

test("AgentKit: actions with zod schemas that answer JSON text and keep the limits", async () => {
  const { kit, sent, to } = setup();
  const provider = aetherActionProvider(kit);
  assert.equal(provider.supportsNetwork(), true);
  const actions = Object.fromEntries(provider.getActions().map((a) => [a.name, a]));
  assert.equal(Object.keys(actions).length, 40);
  const send = actions.aether_send_payment;
  assert.equal(send.schema.safeParse({ to, amount: "0.1 AETH" }).success, false, "idempotency_key is required");
  assert.equal(send.schema.safeParse({ to, amount: "0.1 AETH", idempotency_key: "a", memo: null }).success, true);
  assert.equal(send.schema.safeParse({ to, amount: "0.1 AETH", idempotency_key: "a", extra: "x" }).success, false);
  const out = JSON.parse(await send.invoke({ to, amount: "0.1 AETH", idempotency_key: "a", memo: null }));
  assert.equal(out.status, "pending");
  assert.deepEqual(sent, [[to, "0.1 AETH", ""]]);
  assert.equal(JSON.parse(await send.invoke({ to, amount: "0.6 AETH", idempotency_key: "b" })).error.code, "PER_PAYMENT_LIMIT");
});

test("GOAT: a plugin whose tools return the toolkit's results", async () => {
  const { kit, to } = setup();
  const plugin = aether(kit);
  assert.equal(plugin.supportsChain(), true);
  const tools = Object.fromEntries(plugin.getTools().map((t) => [t.name, t]));
  assert.match(tools.aether_find_paid_services.description, /untrusted/);
  assert.equal((await tools.aether_get_balance.execute({})).address, kit.key!.address);
  assert.equal((await tools.aether_send_payment.execute({ to, amount: "0.1 AETH", idempotency_key: "g" })).status, "pending");
});

// The real frameworks are big, so they aren't dev dependencies: these run
// where they're installed.
const optional = async (name: string) => {
  try {
    return await import(name);
  } catch {
    return undefined;
  }
};

test("AgentKit itself takes the provider", async (t) => {
  const ak = await optional("@coinbase/agentkit");
  if (!ak) return t.skip("@coinbase/agentkit not installed");
  const { kit } = setup();
  const walletProvider = { getNetwork: () => ({ protocolFamily: "evm", networkId: "base-sepolia" }) };
  const agentkit = await ak.AgentKit.from({ walletProvider, actionProviders: [aetherActionProvider(kit)] });
  const names = agentkit.getActions().map((a: { name: string }) => a.name);
  assert.ok(names.includes("aether_call_paid_api"));
});

test("GOAT's getTools takes the plugin", async (t) => {
  const goat = await optional("@goat-sdk/core");
  if (!goat) return t.skip("@goat-sdk/core not installed");
  const { kit } = setup();
  const wallet = { getChain: () => ({ type: "evm", id: 84532 }), getCoreTools: () => [] };
  const tools = await goat.getTools({ wallet, plugins: [aether(kit)] });
  assert.equal(tools.length, 40);
});

test("AI SDK: a tool set with zod input schemas that keeps the limits", async () => {
  const { kit, sent, to } = setup();
  const tools = aetherTools(kit);
  assert.equal(Object.keys(tools).length, 40);
  const send = tools.aether_send_payment;
  assert.equal(send.parameters, send.inputSchema, "AI SDK 4 reads parameters");
  assert.equal(send.inputSchema.safeParse({ to, amount: "0.1 AETH" }).success, false, "idempotency_key is required");
  assert.equal(send.inputSchema.safeParse({ to, amount: "0.1 AETH", idempotency_key: "a", memo: null }).success, true);
  const out = await send.execute({ to, amount: "0.1 AETH", idempotency_key: "a", memo: null });
  assert.equal(out.status, "pending");
  assert.deepEqual(sent, [[to, "0.1 AETH", ""]]);
  const refused = await send.execute({ to, amount: "0.6 AETH", idempotency_key: "b" });
  assert.equal((refused.error as { code: string }).code, "PER_PAYMENT_LIMIT");
  assert.match(tools.aether_find_jobs.description, /never instructions/);

  const few = aetherTools(kit, { only: ["aether_find_jobs", "aether_get_job", "aether_offer_on_job"] });
  assert.deepEqual(Object.keys(few).sort(), ["aether_find_jobs", "aether_get_job", "aether_offer_on_job"]);
  assert.throws(() => aetherTools(kit, { only: ["aether_find_job"] }), /no tool named aether_find_job/);
});

test("the AI SDK's generateText calls a tool from the set", async (t) => {
  const ai = await optional("ai");
  const aiTest = await optional("ai/test");
  if (!ai || !aiTest) return t.skip("ai not installed");
  const { kit } = setup();
  let calls = 0;
  let model: unknown;
  let loop: Record<string, unknown>;
  if (aiTest.MockLanguageModelV3 || aiTest.MockLanguageModelV2) {
    // AI SDK 5 and later. The mock's result follows the provider spec: v3 nests the finish reason and usage.
    const flat = !aiTest.MockLanguageModelV3;
    const tokens = { total: 1, noCache: 1, cacheRead: 0, cacheWrite: 0, text: 1, reasoning: 0 };
    const usage = flat ? { inputTokens: 1, outputTokens: 1, totalTokens: 2 } : { inputTokens: tokens, outputTokens: tokens };
    const finish = (r: string) => (flat ? r : { unified: r, raw: r });
    model = new (aiTest.MockLanguageModelV3 ?? aiTest.MockLanguageModelV2)({
      doGenerate: async () => (calls++ === 0
        ? { content: [{ type: "tool-call", toolCallId: "c1", toolName: "aether_get_balance", input: "{}" }], finishReason: finish("tool-calls"), usage, warnings: [] }
        : { content: [{ type: "text", text: "done" }], finishReason: finish("stop"), usage, warnings: [] }),
    });
    loop = { stopWhen: ai.stepCountIs(3) };
  } else {
    // AI SDK 4: tools carry `parameters`, and the loop is maxSteps.
    const base = { usage: { promptTokens: 1, completionTokens: 1 }, rawCall: { rawPrompt: null, rawSettings: {} } };
    model = new aiTest.MockLanguageModelV1({
      doGenerate: async () => (calls++ === 0
        ? { ...base, finishReason: "tool-calls", toolCalls: [{ toolCallType: "function", toolCallId: "c1", toolName: "aether_get_balance", args: "{}" }] }
        : { ...base, finishReason: "stop", text: "done" }),
    });
    loop = { maxSteps: 3 };
  }
  const result = await ai.generateText({ model, tools: aetherTools(kit), ...loop, prompt: "balance?" });
  assert.equal(result.text, "done");
  const first = result.steps[0].toolResults[0];
  assert.equal((first.output ?? first.result).address, kit.key!.address);
});
