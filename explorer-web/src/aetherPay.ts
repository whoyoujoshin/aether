// Aether Pay, the browser extension (docs/BROWSER-EXTENSION.md), from the
// explorer's side: window.aether, when it's installed.
import { useEffect, useState } from "react";

export interface AetherProvider {
  isAetherPay?: boolean;
  request(args: { method: string; params?: unknown }): Promise<unknown>;
}

export function provider(): AetherProvider | undefined {
  const p = (window as unknown as { aether?: AetherProvider }).aether;
  return p && typeof p.request === "function" ? p : undefined;
}

/** The provider, once the extension has announced it (it may load after the page). */
export function useAetherPay(): AetherProvider | undefined {
  const [p, setP] = useState(provider);
  useEffect(() => {
    if (p) return;
    const found = () => setP(provider());
    window.addEventListener("aether:announceProvider", found);
    window.dispatchEvent(new Event("aether:requestProvider"));
    return () => window.removeEventListener("aether:announceProvider", found);
  }, [p]);
  return p;
}

export interface PaidResult {
  status: number;
  body: string;
  txHash?: string;
  paid: boolean;
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

/**
 * Requests url; on an x402 402 (a PAYMENT-REQUIRED header), asks Aether Pay
 * to pay it (the person approves in its window) and asks again with the
 * payment. url must be on this page's own origin: paywalls send no CORS
 * headers.
 */
export async function fetchPaid(p: AetherProvider, url: string): Promise<PaidResult> {
  await p.request({ method: "aether_requestAccounts" });
  const first = await fetch(url, { redirect: "manual" });
  const required = first.headers.get("PAYMENT-REQUIRED");
  if (first.status !== 402 || !required) return { status: first.status, body: await first.text(), paid: false };
  const { paymentSignature, txHash } = (await p.request({ method: "aether_payX402", params: { paymentRequired: required } })) as { paymentSignature: string; txHash: string };
  for (let i = 0; ; i++) {
    const r = await fetch(url, { headers: { "PAYMENT-SIGNATURE": paymentSignature }, redirect: "manual" });
    // A payment the node hasn't put in a block yet: the paywall says to retry with the same one.
    if (r.status === 402 && r.headers.get("Retry-After") && i < 5) {
      await sleep(Math.min(10, Number(r.headers.get("Retry-After")) || 5) * 1000);
      continue;
    }
    return { status: r.status, body: await r.text(), txHash, paid: r.ok };
  }
}
