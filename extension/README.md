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

**Beside other devnets,** `e2e/devnet.sh` starts a smaller one on its own
ports (36xxx by default, `PORT_BASE` to move them; `AETHERD=<path>` uses a
built `aetherd`), with only what these tests need, and writes `env.sh` for
them. Every test's browser resolves nothing but this computer.

```sh
WORK=/tmp/aether-ext-e2e bash extension/e2e/devnet.sh && . /tmp/aether-ext-e2e/env.sh   # from the repo root
cd extension && npm run build:dev
node e2e/run.mjs /tmp/aether-ext-e2e /tmp/aether-pay-e2e        # the 28 checks above
node e2e/lock.mjs /tmp/aether-ext-e2e /tmp/aether-pay-lock      # the auto-lock: about 5 minutes
node e2e/approval.mjs /tmp/aether-ext-e2e /tmp/aether-pay-appr  # an approval pays what its window showed
WORK=/tmp/aether-ext-e2e bash e2e/devnet.sh stop
```

- **`e2e/lock.mjs`** watches the real `chrome.alarms` alarm and the vault key
  in session storage. A page asking four times a second, a payment left
  waiting, and an approval window left open must not move the lock; a click
  in the popup must. After the lock, the open approval window refuses
  Approve, asks for the password, and then pays. It uses a 1-minute lock
  written to the extension's storage (`AETHER_E2E_LOCK_MINUTES=5` picks
  "5 minutes" in Settings instead). To see that it tells the two apart, run
  it against a build from before that rule with
  `AETHER_E2E_EXT=<its dist> AETHER_E2E_EXPECT=stays-unlocked`.
- **`e2e/approval.mjs`** has a page ask for two payments at once from an
  account holding AETH and a second denom, approves one, and reads the
  transaction and every balance back from the chain.
