#!/usr/bin/env node
// aether-mcp: the read-only Aether MCP server, over stdio (see ../mcpServer.ts).
//
//   npx -y -p aether-chain-client aether-mcp
//
// Settings come from the environment: AETHER_NETWORK (mainnet, the default;
// the public testnet was retired on 2026-12-05),
// AETHER_RPC_URL (default the network's public node), AETHER_CHAIN_ID
// (default the network's), and
// AETHER_USDC_PATH / AETHER_USDC_BASE_DENOM / AETHER_USDC_ISSUER for USDC
// once a path is open. Only MCP messages go to stdout.

import { readFileSync } from "node:fs";
import { serveMcp } from "../mcpServer.js";

const env = (k: string) => process.env[k]?.trim() || undefined;
let version = "0.0.0";
try {
  version = JSON.parse(readFileSync(new URL("../../../package.json", import.meta.url), "utf8")).version;
} catch {
  // run from source
}

serveMcp({
  rpc: env("AETHER_RPC_URL"),
  chainId: env("AETHER_CHAIN_ID"),
  network: env("AETHER_NETWORK"),
  usdcPath: env("AETHER_USDC_PATH"),
  usdcBaseDenom: env("AETHER_USDC_BASE_DENOM"),
  usdcIssuer: env("AETHER_USDC_ISSUER"),
  erc8004Rpc: env("AETHER_ERC8004_RPC"),
  version,
}).catch((e) => {
  process.stderr.write(`aether-mcp: ${(e as Error).message}\n`);
  process.exit(1);
});
