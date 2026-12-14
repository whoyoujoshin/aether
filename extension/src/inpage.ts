// window.aether, in the page's own world (a MAIN-world content script, so it
// exists before the page's scripts run). It holds nothing: every request goes
// to the extension through content.ts, and only addresses and signed results
// come back.
interface Waiting {
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}

(() => {
  const w = window as unknown as { aether?: { isAetherPay?: boolean } };
  if (w.aether?.isAetherPay) return;
  let seq = 0;
  const waiting = new Map<number, Waiting>();
  const listeners = new Map<string, Set<(data: unknown) => void>>();

  window.addEventListener("message", (ev: MessageEvent) => {
    const d = ev.data;
    if (ev.source !== window || !d || d.target !== "aether-inpage") return;
    if (typeof d.event === "string") {
      for (const fn of listeners.get(d.event) ?? []) {
        try {
          fn(d.data);
        } catch {
          // a listener's error is the page's own
        }
      }
      return;
    }
    const p = waiting.get(d.id);
    if (!p) return;
    waiting.delete(d.id);
    if (d.ok) p.resolve(d.result);
    else {
      const e = new Error(String(d.error?.message ?? "request failed")) as Error & { code?: number };
      e.code = typeof d.error?.code === "number" ? d.error.code : -32603;
      p.reject(e);
    }
  });

  const provider = Object.freeze({
    isAetherPay: true,
    /** EIP-1193 style: aether.request({ method, params }). */
    request(args: { method: string; params?: unknown }): Promise<unknown> {
      if (!args || typeof args.method !== "string") return Promise.reject(Object.assign(new Error("request({ method, params })"), { code: -32602 }));
      return new Promise((resolve, reject) => {
        const id = ++seq;
        waiting.set(id, { resolve, reject });
        window.postMessage({ target: "aether-content", id, method: args.method, params: args.params }, window.location.origin);
      });
    },
    on(event: string, fn: (data: unknown) => void) {
      if (!listeners.has(event)) listeners.set(event, new Set());
      listeners.get(event)!.add(fn);
    },
    removeListener(event: string, fn: (data: unknown) => void) {
      listeners.get(event)?.delete(fn);
    },
  });

  if (!("aether" in window)) Object.defineProperty(window, "aether", { value: provider, configurable: false, enumerable: true, writable: false });

  // Discovery that works beside other wallets (after EIP-6963).
  const detail = Object.freeze({ info: Object.freeze({ uuid: crypto.randomUUID(), name: "Aether Pay", rdns: "org.aethchain.pay" }), provider });
  const announce = () => window.dispatchEvent(new CustomEvent("aether:announceProvider", { detail }));
  window.addEventListener("aether:requestProvider", announce);
  announce();
})();
