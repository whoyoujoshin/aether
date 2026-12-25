import { AetherClient, Key, discoverResources, fetchExact } from "aether-chain-client";

const client = new AetherClient({ network: "mainnet" });
const key = Key.fromMnemonic(process.env.AETHER_MNEMONIC!);
const svc = (await discoverResources({ network: "cosmos:aether-1" })).items[0];
const paid = await fetchExact(client, key, svc.resource, { maxAmount: "0.01 AETH" });
console.log(paid.response.status, paid.txHash, paid.receipt?.status ?? "no receipt");
