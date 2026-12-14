// Relays window.aether's requests (inpage.ts, in the page's world) to the
// background worker, and its answers and events back. It adds nothing and
// keeps nothing.
window.addEventListener("message", (ev: MessageEvent) => {
  const d = ev.data;
  if (ev.source !== window || !d || d.target !== "aether-content" || typeof d.id !== "number" || typeof d.method !== "string") return;
  const reply = (r: unknown) => window.postMessage({ target: "aether-inpage", id: d.id, ...(r as object) }, window.location.origin);
  chrome.runtime.sendMessage({ kind: "provider", method: d.method, params: d.params }).then(
    (r) => reply(r ?? { ok: false, error: { code: -32603, message: "no answer from Aether Pay" } }),
    (e) => reply({ ok: false, error: { code: -32603, message: `Aether Pay didn't answer: ${e?.message ?? e}` } }),
  );
});

chrome.runtime.onMessage.addListener((m: { kind?: string; origin?: string; event?: string; data?: unknown }) => {
  if (m?.kind === "event" && m.origin === window.location.origin && typeof m.event === "string") {
    window.postMessage({ target: "aether-inpage", event: m.event, data: m.data }, window.location.origin);
  }
});
