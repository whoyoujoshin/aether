import { useEffect, useState } from "react";
import { api } from "./api";

/** The mainnet's chain ID. Every other chain keeps the testnet's wording. */
export const MAINNET_CHAIN_ID = "aether-1";

export interface Network {
  /** False until /api/agents has answered (once per page load). */
  loaded: boolean;
  /** The chain ID this explorer serves; empty until loaded. */
  chainId: string;
  /** Run on the mainnet: no testnet wording, no faucet, no hosted test wallet. */
  mainnet: boolean;
  /** Whether the operator advertises a faucet. */
  faucet: boolean;
  /** Whether the operator advertises the hosted test wallet. */
  testWallet: boolean;
}

const unknown: Network = { loaded: false, chainId: "", mainnet: false, faucet: false, testWallet: false };

let cached: Network | null = null;
let pending: Promise<Network> | null = null;

function load(): Promise<Network> {
  if (cached) return Promise.resolve(cached);
  pending ??= api
    .agents()
    .then((c) => {
      cached = {
        loaded: true,
        chainId: c.chainId,
        mainnet: c.chainId === MAINNET_CHAIN_ID,
        faucet: !!c.faucet,
        testWallet: !!c.mcp.testWallet,
      };
      return cached;
    })
    .catch(() => {
      pending = null; // try again on the next use
      return unknown;
    });
  return pending;
}

/** Which chain this explorer serves, from /api/agents; the testnet's wording until it answers. */
export function useNetwork(): Network {
  const [net, setNet] = useState<Network>(cached ?? unknown);
  useEffect(() => {
    let live = true;
    load().then((n) => live && setNet(n));
    return () => {
      live = false;
    };
  }, []);
  return net;
}
