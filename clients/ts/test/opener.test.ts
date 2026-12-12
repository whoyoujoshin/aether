import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { hexToBytes } from "@noble/hashes/utils.js";
import { AetherClient, AetherToolkit, Key, askOpener, solveChallenge, zeroBits, OpenerRefused } from "../src/index.js";

// clients/testdata/opener.json, as the Go opener package solves it.
const file = JSON.parse(readFileSync(new URL("../../../testdata/opener.json", import.meta.url), "utf8"));

test("the opener's proof of work matches Go", () => {
  for (const s of file.solutions) assert.equal(solveChallenge(s.challenge, s.bits), s.nonce, `${s.challenge}/${s.bits}`);
  for (const z of file.zeroBits) assert.equal(zeroBits(hexToBytes(z.hex)), z.zeroBits, z.hex);
});

// A fake opener: a challenge, then a request it checks.
function fakeOpener(reply: Record<string, unknown>, status = 200) {
  const seen: { address?: string; nonce?: string } = {};
  const f = (async (url: string | URL, init?: RequestInit) => {
    const u = String(url);
    if (u.includes("/challenge?address=")) {
      seen.address = decodeURIComponent(u.split("address=")[1]);
      return new Response(JSON.stringify({ challenge: file.solutions[3].challenge, bits: file.solutions[3].bits }), { status: 200 });
    }
    if (u.endsWith("/request") && init?.method === "POST") {
      const body = JSON.parse(String(init.body));
      seen.nonce = body.pow.nonce;
      return new Response(JSON.stringify(reply), { status });
    }
    return new Response("not found", { status: 404 });
  }) as typeof fetch;
  return { f, seen };
}

test("askOpener solves the challenge and sends the request", async () => {
  const { f, seen } = fakeOpener({ success: true, tx_hash: "ABC" });
  const r = await askOpener("http://opener.test/request", "aether1xyz", { fetch: f });
  assert.equal(r.txHash, "ABC");
  assert.equal(seen.address, "aether1xyz");
  assert.equal(seen.nonce, file.solutions[3].nonce);
});

test("an address the chain has already is a success; a refusal throws", async () => {
  const exists = fakeOpener({ success: false, code: "account_exists", message: "exists" }, 409);
  assert.equal((await askOpener("http://o.test/request", "aether1a", { fetch: exists.f })).code, "account_exists");
  const busy = fakeOpener({ success: false, code: "rate_limited", message: "slow down", retry_after_seconds: 30 }, 429);
  await assert.rejects(askOpener("http://o.test/request", "aether1a", { fetch: busy.f }), (e: unknown) => e instanceof OpenerRefused && e.reply.retryAfterSeconds === 30);
  await assert.rejects(askOpener("http://o.test/open", "aether1a", { fetch: busy.f }), /doesn't end in \/request/);
});

test("the toolkit's open_account and mining tools", async () => {
  const key = Key.fromMnemonic(JSON.parse(readFileSync(new URL("../../../testdata/pow.json", import.meta.url), "utf8")).mnemonic);
  const { f } = fakeOpener({ success: true, tx_hash: "DEF" });
  const client = new AetherClient({ rpc: "http://node.test", chainId: "aether-rc-test", fetch: f });
  const none = new AetherToolkit(client, key, { fetch: f });
  assert.equal(((await none.call("aether_open_account", {})).error as { code: string }).code, "NO_OPENER", "no opener off aether-1 unless given");
  const kit = new AetherToolkit(client, key, { fetch: f, openerUrl: "http://opener.test/request" });
  const opened = await kit.call("aether_open_account", {});
  assert.equal(opened.status, "opened");
  assert.equal(opened.txHash, "DEF");
  const names = kit.specs().map((s) => s.name);
  for (const n of ["aether_open_account", "aether_start_mining", "aether_stop_mining", "aether_get_mining_status"]) assert.ok(names.includes(n), n);
  assert.equal((await kit.call("aether_get_mining_status", {})).running, false);
  const off = new AetherToolkit(client, key, { fetch: f, mining: false });
  assert.equal(((await off.call("aether_start_mining", {})).error as { code: string }).code, "MINING_DISABLED");
  const readOnly = new AetherToolkit(client, undefined, { fetch: f });
  assert.ok(!readOnly.specs().some((s) => s.name === "aether_start_mining"), "no key, no mining tools");
  const onMainnet = new AetherToolkit(new AetherClient({ network: "mainnet", fetch: f }), key, { fetch: f });
  // The default opener on aether-1 is the network's (not called here).
  assert.ok(onMainnet.specs().some((s) => s.name === "aether_open_account"));
});
