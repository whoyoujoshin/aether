import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  AetherClient, Key, discoverResources, discoverSearch, exactAccept, fetchExact, inspectReceipt,
  parsePaymentRequired, parseReceipt, verifyReceipt, x402Network,
} from "../src/index.js";
import { ExactAetherScheme } from "../src/x402.js";

const v = JSON.parse(readFileSync(new URL("../../../testdata/x402v2.json", import.meta.url), "utf8"));
const vectors = JSON.parse(readFileSync(new URL("../../../testdata/vectors.json", import.meta.url), "utf8"));

test("conformance: PAYMENT-REQUIRED header parses as x402 v2 exact on cosmos:aether-1", async () => {
  const resp = new Response("{}", { status: 402, headers: { "PAYMENT-REQUIRED": v.paymentRequiredHeader } });
  const parsed = await parsePaymentRequired(resp);
  assert.equal(parsed.x402Version, 2);
  assert.equal(parsed.accepts[0].scheme, "exact");
  assert.equal(parsed.accepts[0].network, "cosmos:aether-1");
  assert.equal(parsed.accepts[0].payTo, v.filters.payTo);
  assert.equal(parsed.accepts[0].amount, "1");
});

test("conformance: discovery payload and filters", async () => {
  const seen: string[] = [];
  const fake: typeof fetch = async (input) => {
    const url = String(input);
    seen.push(url);
    if (url.includes("/discovery/search")) return new Response(JSON.stringify(v.discoverySearch), { status: 200 });
    return new Response(JSON.stringify(v.discovery), { status: 200 });
  };
  const list = await discoverResources({ host: "https://explorer.test", network: v.filters.network, payTo: v.filters.payTo, fetch: fake });
  assert.equal(list.x402Version, 2);
  assert.equal(list.items[0].resource, v.discovery.items[0].resource);
  assert.equal(exactAccept(list.items[0], v.filters.network)?.scheme, "exact");
  assert.match(seen[0], /network=cosmos%3Aaether-1/);
  assert.match(seen[0], /payTo=/);
  const found = await discoverSearch({ host: "https://explorer.test", query: "hello", fetch: fake });
  assert.equal(found.resources[0].serviceName, "hello");
});

test("conformance: receipt header verifies and reports status", () => {
  const parsed = parseReceipt(v.receiptHeader);
  assert.equal(parsed.receipt?.payTo, v.receipt.payTo);
  assert.equal(verifyReceipt(v.receipt), undefined);
  const ok = inspectReceipt(v.receiptHeader);
  assert.equal(ok.verified, true);
  assert.equal(ok.status, "verified");
  const bad = inspectReceipt(v.errors.unreadableReceipt);
  assert.equal(bad.verified, false);
  assert.equal(bad.status, "unreadable");
  assert.match(bad.problem ?? "", /base64 JSON|X-PAYMENT-RECEIPT/);
  const tampered = inspectReceipt({ ...v.receipt, amount: "1" });
  assert.equal(tampered.status, "invalid");
});

test("fromNode reads the chain ID from the node", async () => {
  const fake: typeof fetch = async () => new Response(JSON.stringify({
    jsonrpc: "2.0", id: 1, result: { node_info: { network: "aether-rc-dev" }, sync_info: { latest_block_height: "10" } },
  }), { status: 200 });
  const client = await AetherClient.fromNode({ rpc: "http://node.test", fetch: fake });
  assert.equal(client.chainId, "aether-rc-dev");
  await assert.rejects(AetherClient.fromNode({ rpc: "http://node.test", chainId: "aether-1", fetch: fake }), /chain aether-rc-dev/);
});

test("a network mismatch names the devnet fix", async () => {
  const key = Key.fromMnemonic(vectors.key.mnemonic);
  const client = new AetherClient({ rpc: "http://127.0.0.1:1", chainId: "aether-1" });
  const scheme = new ExactAetherScheme(client, key);
  await assert.rejects(
    scheme.createPaymentPayload(2, { scheme: "exact", network: "cosmos:aether-rc-dev", asset: "uaeth", amount: "1", payTo: v.filters.payTo, maxTimeoutSeconds: 60 }),
    /fromNode|chainId/,
  );
  assert.equal(x402Network("aether-1"), "cosmos:aether-1");
});

test("fetchExact pays a PAYMENT-REQUIRED 402 and inspects the receipt", async () => {
  const key = Key.fromMnemonic(vectors.key.mnemonic);
  const client = new AetherClient({ rpc: "http://127.0.0.1:1", chainId: "aether-1" });
  client.accountInfo = async () => ({ accountNumber: 7n, sequence: 3n });
  client.latestHeight = async () => 100;
  client.fee = async () => undefined;
  let paid = false;
  const fake: typeof fetch = async (_input, init) => {
    const headers = new Headers(init?.headers);
    if (!headers.get("PAYMENT-SIGNATURE")) {
      return new Response("{}", { status: 402, headers: { "PAYMENT-REQUIRED": v.paymentRequiredHeader } });
    }
    paid = true;
    const settle = Buffer.from(JSON.stringify({ success: true, transaction: "ABC", network: "cosmos:aether-1", amount: "1" })).toString("base64");
    return new Response("hello", { status: 200, headers: { "PAYMENT-RESPONSE": settle } });
  };
  const result = await fetchExact(client, key, "https://explorer.aethchain.org/svc/hello/", { maxAmount: "0.01 AETH", fetch: fake });
  assert.equal(paid, true);
  assert.equal(result.status, "paid");
  assert.equal(result.txHash, "ABC");
  assert.equal(result.response.status, 200);
});
