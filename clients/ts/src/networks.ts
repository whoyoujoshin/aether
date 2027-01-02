import type { UsdcSetting } from "./amount.js";

/**
 * Aether's public networks, as every client names them (the Go wallet's
 * wallet.Network; shared vectors: clients/testdata/networks.json). Pick one
 * with `new AetherClient({ network: "mainnet", rpc })`.
 */
export interface Network {
  name: "mainnet";
  chainId: string;
  /** Public endpoints, "" where none is published yet: give your own then. */
  rpc: string;
  grpc: string;
  /** "" on a network with none: mainnet has no faucet. */
  faucet: string;
  /**
   * The account opener's /request URL, "" where none runs: it sends a new
   * miner's address 0.001 AETH once, only while the chain has no account for
   * it, so its first proof can land.
   */
  opener: string;
  jobBoard: string;
  /**
   * The USDC its tools accept, path "" where the network has none. On
   * mainnet: Circle's USDC on Injective over Aether's channel-1, the one
   * x/inflowcap lists (ibc/ED4C1954…1EC1 on Aether).
   */
  usdc: { path: string; baseDenom: string; issuer: string };
  /** Funds have real value: keep keys encrypted; nothing hands out free funds. */
  real: boolean;
}

export const MAINNET: Network = {
  name: "mainnet",
  chainId: "aether-1",
  rpc: "https://rpc.aethchain.org",
  grpc: "grpc.aethchain.org:443",
  faucet: "",
  opener: "https://open.aethchain.org/request",
  jobBoard: "https://explorer.aethchain.org/jobs",
  usdc: { path: "transfer/channel-1", baseDenom: "erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a", issuer: "Injective" },
  real: true,
};

export const NETWORKS: readonly Network[] = [MAINNET];

/** The network used when neither a network nor a chain is given. */
export const DEFAULT_NETWORK: Network = MAINNET;

/** The public testnet's chain ID: aether-testnet-1, retired on 2026-12-05 and no longer listed. */
export const RETIRED_TESTNET_CHAIN_ID = "aether-testnet-1";

/** The network called name ("mainnet") or with that chain ID. */
export function networkByName(name: string): Network {
  const n = NETWORKS.find((n) => n.name === name.toLowerCase() || n.chainId === name);
  if (n) return n;
  if (name.toLowerCase() === "testnet" || name === RETIRED_TESTNET_CHAIN_ID) {
    throw new Error(`the public testnet (${RETIRED_TESTNET_CHAIN_ID}) was retired on 2026-12-05: use mainnet (aether-1), or a devnet of your own`);
  }
  throw new Error(`unknown network "${name}": want mainnet`);
}

/** The public network with chainId, or undefined for any other chain (a devnet, a rehearsal). */
export function networkForChain(chainId: string): Network | undefined {
  return NETWORKS.find((n) => n.chainId === chainId);
}

/**
 * What given leaves out of the USDC setting, from the network's: given only
 * a path on mainnet, it is Circle's USDC on Injective over it, not Noble's
 * uusdc, which a bare path otherwise means. Nothing given: the network's own
 * USDC, if it has one.
 */
export function usdcWith(n: Network, given: UsdcSetting): UsdcSetting {
  const empty = !given.usdcChannel && !given.usdcPath && !given.usdcBaseDenom && !given.usdcIssuer;
  if (empty) {
    if (!n.usdc.path) return {};
    return { usdcPath: n.usdc.path, usdcBaseDenom: n.usdc.baseDenom, usdcIssuer: n.usdc.issuer };
  }
  if (given.usdcPath && !given.usdcBaseDenom && !given.usdcChannel && n.usdc.baseDenom) {
    return { ...given, usdcBaseDenom: n.usdc.baseDenom, usdcIssuer: given.usdcIssuer || n.usdc.issuer };
  }
  return given;
}
