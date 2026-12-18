// Buys one request from an x402 server with USDC on Base or Base Sepolia,
// using Coinbase's own client (@x402/fetch, @x402/evm). The key file holds
// a 0x private key (mode 600): use a throwaway key with a little test USDC.
//
//   node buy.mjs <key file> <url> [eip155:84532|eip155:8453]
import fs from "node:fs";
import { wrapFetchWithPaymentFromConfig } from "@x402/fetch";
import { ExactEvmScheme } from "@x402/evm";
import { privateKeyToAccount } from "viem/accounts";

const [keyFile, url, network = "eip155:84532"] = process.argv.slice(2);
if (!keyFile || !url) {
  console.error("usage: node buy.mjs <key file> <url> [network]");
  process.exit(2);
}
if ((fs.statSync(keyFile).mode & 0o077) !== 0) {
  console.error(`${keyFile} is readable by others: chmod 600 it`);
  process.exit(2);
}
const account = privateKeyToAccount(fs.readFileSync(keyFile, "utf8").trim());
console.log("buyer", account.address, "on", network);
const pay = wrapFetchWithPaymentFromConfig(fetch, { schemes: [{ network, client: new ExactEvmScheme(account) }] });
const resp = await pay(url);
console.log("status", resp.status);
console.log(await resp.text());
const settle = resp.headers.get("payment-response");
if (settle) console.log("settlement", Buffer.from(settle, "base64").toString());
process.exit(resp.ok ? 0 : 1);
