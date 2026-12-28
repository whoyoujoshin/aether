import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { AetherClient, DEFAULT_NETWORK, MAINNET, NETWORKS, networkByName, networkForChain, usdcWith } from "../src/index.js";

// clients/testdata/networks.json: the public networks every client names
// (the Go wallet's wallet/network.go, the Python client's networks.py).
const file = JSON.parse(readFileSync(new URL("../../../testdata/networks.json", import.meta.url), "utf8"));

const setting = (u: { channel?: string; path?: string; baseDenom?: string; issuer?: string }) => {
  const out: Record<string, string> = {};
  if (u.channel) out.usdcChannel = u.channel;
  if (u.path) out.usdcPath = u.path;
  if (u.baseDenom) out.usdcBaseDenom = u.baseDenom;
  if (u.issuer) out.usdcIssuer = u.issuer;
  return out;
};

test("networks match the shared vectors", () => {
  assert.equal(NETWORKS.length, file.networks.length);
  file.networks.forEach((v: any, i: number) => {
    const n = NETWORKS[i];
    assert.deepEqual({ ...n }, v);
    assert.equal(networkByName(v.name), n);
    assert.equal(networkByName(v.chainId), n);
    assert.equal(networkForChain(v.chainId), n);
  });
  assert.throws(() => networkByName("devnet"), /unknown network/);
  assert.equal(networkForChain("aether-rc-1"), undefined);
  assert.ok(file.retired.length);
  for (const r of file.retired) assert.throws(() => networkByName(r), /retired/, r);
  assert.equal(networkForChain("aether-testnet-1"), undefined);
  assert.equal(DEFAULT_NETWORK, MAINNET);
});

test("usdcWith matches the shared vectors", () => {
  for (const c of file.usdcWith) {
    const got = usdcWith(networkByName(c.network), setting(c.given));
    assert.deepEqual(got, setting(c.usdc), c.name);
  }
});

test("a client on a network takes its chain ID, RPC and USDC", () => {
  assert.throws(() => new AetherClient({ network: "testnet" }), /retired/);
  assert.throws(() => new AetherClient({ chainId: "aether-testnet-1" }), /retired/);
  assert.equal(new AetherClient({ chainId: "aether-testnet-1", rpc: "http://x" }).chainId, "aether-testnet-1", "a node of one's own still works");

  assert.equal(new AetherClient({ network: "mainnet" }).chainId, "aether-1", "its public RPC");
  const m = new AetherClient({ network: "mainnet", rpc: "http://localhost:26657", usdcPath: "transfer/channel-7" });
  assert.equal(m.chainId, "aether-1");
  const usdc = m.assets.bySymbol("USDC");
  assert.ok(usdc);
  assert.match(usdc!.origin, /^Injective over transfer\/channel-7$/);
  for (const c of file.usdcAssets) {
    const { network, ...asset } = c;
    for (const opts of [{ network }, { network, rpc: "http://localhost:26657" }, { chainId: networkByName(network).chainId }]) {
      assert.deepEqual({ ...new AetherClient(opts).assets.bySymbol("USDC") }, asset, "the network's own USDC with none given");
    }
  }
  assert.equal(new AetherClient({}).assets.bySymbol("USDC")!.denom, file.usdcAssets[0].denom, "no network: aether-1's USDC");
  assert.equal(new AetherClient({ chainId: "aether-rc-dev", rpc: "http://x" }).assets.bySymbol("USDC"), undefined, "a devnet has none unless given");

  assert.throws(() => new AetherClient({ network: "mainnet", rpc: "http://x", chainId: "aether-testnet-1" }), /is chain aether-1/);
  const d = new AetherClient({});
  assert.equal(d.chainId, "aether-1", "no network: aether-1");
  assert.equal(d.opts.rpc, undefined);
  assert.equal(new AetherClient({ rpc: "http://x" }).chainId, "aether-1", "no network, an rpc: still aether-1");
  assert.throws(() => new AetherClient({ chainId: "aether-rc-dev" }), /rpc is required/);
});
