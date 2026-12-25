// The light client against a running node (scripts/rc/light-client.sh runs
// it against a devnet; not part of npm test, which stays offline):
//
//   LIGHT_RPC=http://127.0.0.1:26657 LIGHT_CHAIN=aether-rc-light LIGHT_FROM=34 \
//     LIGHT_ACCOUNTS=aether1...,aether1... node dist/test/live/lightClientLive.js
//
// It trusts the block at LIGHT_FROM (its hash read from the node here; in
// real use it comes from a source you trust), follows the chain to the
// node's newest block and proves each account's balance and stored key.
import { LightClient, LightClientError, RpcLightProvider, headerHash } from "../../src/index.js";
import { toHex } from "../../src/tendermint.js";

const rpc = process.env.LIGHT_RPC ?? "";
const chainId = process.env.LIGHT_CHAIN ?? "";
const from = Number(process.env.LIGHT_FROM ?? "0");
const accounts = (process.env.LIGHT_ACCOUNTS ?? "").split(",").filter(Boolean);
if (!rpc || !chainId || !(from > 0)) {
  console.error("set LIGHT_RPC, LIGHT_CHAIN and LIGHT_FROM");
  process.exit(2);
}

let requests = 0;
const counting: typeof fetch = (input, init) => {
  requests++;
  return fetch(input, init);
};
const provider = new RpcLightProvider(rpc, counting);
const anchor = await provider.lightBlock(from);
const client = await LightClient.create({ chainId, provider, trust: { height: from, hash: headerHash(anchor.header) } });
const tip = await client.verifyHeader();
console.log(`trusted ${from} ${toHex(headerHash(anchor.header)).slice(0, 16)}… -> verified ${tip.height} ${tip.hash.slice(0, 16)}… (${tip.height - from} blocks, ${requests} requests)`);
if (tip.height <= from) throw new Error("the node has nothing above the trusted block");

for (const address of accounts) {
  try {
    const balance = await client.verifyBalance(address);
    const account = await client.verifyAccount(address);
    const rotation = await client.verifyRotation(address);
    const key = account?.pubKey ? `key ${toHex(account.pubKey).slice(0, 16)}…` : account ? "no key stored" : "no account";
    console.log(`${address}: ${balance} uaeth, ${key}${account ? `, sequence ${account.sequence}` : ""}${rotation.pendingRotation ? `, key change pending at ${rotation.pendingRotation.applyHeight}` : ""}`);
  } catch (e) {
    if (e instanceof LightClientError && e.code === "unprovable_absence") {
      console.log(`${address}: ${e.message}`);
      continue;
    }
    throw e;
  }
}
// A wrong trusted hash is refused.
try {
  await LightClient.create({ chainId, provider, trust: { height: from, hash: "00".repeat(32) } });
  throw new Error("a wrong trusted hash was accepted");
} catch (e) {
  if (!(e instanceof LightClientError) || e.code !== "trusted_hash_mismatch") throw e;
}
console.log(`TypeScript light client: ok at ${client.latestTrusted().height}`);
