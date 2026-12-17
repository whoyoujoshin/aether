# Aether Pay for the browser

The browser extension of Aether Pay (Chrome, Brave, Edge). The design is in
[docs/BROWSER-EXTENSION.md](../docs/BROWSER-EXTENSION.md). This is phase 1:
- **The wallet:** create or recover accounts (the same 24 words as the desktop
  app), balance, send, receive, activity, lock and auto-lock, settings.
- **`window.aether` for websites:** connect, send a payment, pay an x402 402.
  Every payment opens a window for your approval.

## Install

From the Chrome Web Store (Chrome, Brave, Edge):
<https://chromewebstore.google.com/detail/aether-pay/loignmfakhphihfikkclaokhihaifoej>

Check that the publisher is `whoyoujoshin`; lookalike extensions are the usual
way wallets get phished.

### From a release instead

1. Download `Aether-Pay-Extension-<version>.zip` from a release. Check its
   sha256 against the release's `SHA256SUMS`.
2. Unzip it.
3. Open `chrome://extensions` and turn on **Developer mode**.
4. Choose **Load unpacked** and pick the unzipped folder.

## For websites

`window.aether` exists before your page's scripts run. The extension also
announces itself with an `aether:announceProvider` event, after EIP-6963.

```js
const [address] = await aether.request({ method: "aether_requestAccounts" });
const chainId = await aether.request({ method: "aether_chainId" }); // "aether-1"

// A payment: the person approves it in Aether Pay's window.
const { txHash, status } = await aether.request({
  method: "aether_sendPayment",
  params: { to: "aether1…", amount: "0.5 AETH", memo: "order 1234" },
});

// x402: pay a paywall's 402 and ask again with the payment.
const r = await fetch("/svc/hello");
if (r.status === 402) {
  const { paymentSignature } = await aether.request({
    method: "aether_payX402",
    params: { paymentRequired: r.headers.get("PAYMENT-REQUIRED") },
  });
  const paid = await fetch("/svc/hello", { headers: { "PAYMENT-SIGNATURE": paymentSignature } });
}
```

**Errors** carry EIP-1193 codes:

| Code | Meaning |
|---|---|
| `4001` | The person rejected the request, or closed its window |
| `4100` | The site isn't connected |
| `4200` | No such method |
| `-32602` | Bad parameters, such as a 20-byte address or an amount without its unit |

**What the wallet refuses:**
- A payment to a 20-byte address (aether-1 refuses those).
- An x402 option that isn't the exact scheme in AETH on the wallet's chain.

**Paywalls send no CORS headers,** so a page pays the services on its own site.
On explorer.aethchain.org that's `/svc/…`. The explorer's Services page has a
"Try it with Aether Pay" button for them.

## Build and test

```sh
npm ci
npm run typecheck
npm test               # the vault, and what websites may ask
npm run build          # dist/: load it unpacked
npm run build:dev      # also lets it reach nodes on 127.0.0.1 and localhost (devnets)
```

The build bundles everything, including the TypeScript client's source from
`../clients/ts/src`. The extension loads no remote code. A release zip is
reproducible: fixed file times and sorted entries (see `.github/workflows/release.yml`).

**End to end, against a devnet in Chromium** (28 checks: recovery, send,
connect, pay, reject, refused addresses, x402, locked approval, the
explorer's Services page):

```sh
WORK=/tmp/aether-agentsim ROLES=miner=1 DURATION=60m bash scripts/agentsim/devnet.sh &   # from the repo root; wait for "== agents"
(cd clients/ts && npm ci && npm run build) && (cd explorer-web && npm ci && npm run build)
cd extension && npm run build:dev && node e2e/run.mjs /tmp/aether-agentsim /tmp/aether-pay-e2e
```
