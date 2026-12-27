# Aether Pay for the browser (design)

Aether Pay as a browser extension: one wallet in Chrome, Brave or Edge that
holds a person's Aether accounts, their Osmosis account and an Ethereum
account under one password, and that websites can ask to sign. This is
"route 1" from the wallet discussion of 2026-12-14. Mainstream wallets (a
MetaMask Snap, Keplr/Leap) are route 2, a later extension of the same work.

**Status:** phase 1 is built (`extension/`, its README).
- **Tested** against a devnet in Chromium:
  - recovery, send, connect, payments and rejections;
  - refused addresses, x402 and a locked approval;
  - the explorer's Services page.
- **Ships** as a zip with each plain release tag, and in the Chrome Web
  Store (published 2026-12-16, version 1.0.18, publisher `whoyoujoshin`):
  <https://chromewebstore.google.com/detail/aether-pay/loignmfakhphihfikkclaokhihaifoej>. Firefox and Edge listings are later.
- **Phases 2 to 5** are designs.

## Why an extension

Aether accounts sign with ML-DSA-44, which no mainstream wallet supports.
Today the person who wants to do everything holds:
- Aether Pay on the desktop (Aether, plus an Osmosis account);
- an exchange app;
- for ERC-8004, an EVM wallet;
- for browser mining, a recovery phrase in the explorer page's own storage
  (`explorer-web/src/mine/keystore.ts`).

A website can't ask the desktop app to sign anything. It runs a local server
for its own window only, behind a per-launch token.

An extension fixes both problems:
- **one place for keys**, with the same recovery phrases as the desktop app;
- **a signing interface for websites:**
  - the explorer's Mine page stops keeping a key in page storage;
  - paid services become one click;
  - the job board can act, not just show;
  - the ERC-8004 registration can be signed without another wallet.

## What carries over, and what's new

The extension is written in TypeScript and built on `clients/ts`. The desktop
app's logic lives in Go (`cmd/walletapi`), which doesn't run in a browser.
The TypeScript client already does most of it, held to Go by shared vectors:

| Piece | In `clients/ts` today | Held to Go by |
|---|---|---|
| ML-DSA keys from 24 words (the same address as the desktop app) | yes (`keys.ts`) | `testdata/vectors.json` (`key`) |
| Transactions: build, fee, sign, broadcast | yes (`tx.ts`, `fees.ts`) | `vectors.json` (`txs`), `fees.json` |
| Rotated accounts (`forAccount`) | yes | `rotation.json` |
| x402 payments (exact, `cosmos:aether-1`) | yes (`x402.ts`) | x402 tests |
| Escrow and job board actions | yes (`escrow.ts`, `jobs.ts`, `jobTools.ts`) | `jobs.json` |
| Account opener, native PoW | yes (`opener.ts`, `pow.ts`) | `opener.json`, `pow.json` |
| Inflow caps | yes | `inflowcaps.json` |
| History as Aether Pay shows it (#294's rules) | **no** (Go, `wallet`) | new vectors |
| Osmosis account (secp256k1, Keplr's path), swaps in pool 3737, IBC | **no** (Go, `osmo`) | new vectors from `osmo/testdata` |
| Ethereum account (secp256k1, `m/44'/60'/0'/0/0`), EIP-1559 signing | **no** | new vectors |

**Not carried over:**
- **Native-speed mining.** Browser workers hash at about 2,000 H/s a thread
  against about 3,300 in Go, and a browser extension can't keep a long job
  running reliably. Mining stays on the explorer's Mine page, which now signs
  through the extension (below), and in the desktop app.
- **The account-authentication screens** (session keys, guardians). They come
  later, once the basics are used.

## How it's built (Manifest V3)

```
web page ──window.aether──▶ inpage script ──postMessage──▶ content script
                                                              │ runtime.sendMessage
                                                              ▼
                       approval window ◀──────────── background service worker
                       (shows the request,                (holds the unlocked
                        you approve or reject)              vault; signs; talks
                                                             to Aether, Osmosis
                                                             and Ethereum RPC)
```

- **The vault** sits in `chrome.storage.local`, encrypted with AES-GCM
  (WebCrypto). The key comes from the password via scrypt (`@noble/hashes`,
  N=2^17). It holds:
  - the recovery phrases (one per Aether account, as in the desktop app);
  - the Osmosis phrase, which derives the Ethereum account too, on its own path.
- **Unlocking** puts the vault key in `chrome.storage.session`, which lives
  only in memory, is cleared when the browser closes, and is visible only to
  the extension. So the service worker, which Chrome stops when idle, picks
  it up again without asking for the password. It auto-locks after 5, 15 or
  60 minutes, or never, as on the desktop. Only the person using the wallet
  pushes the lock out: anything in the popup, and unlocking, approving or
  rejecting in an approval window. A website's requests never do, connected
  or not, and neither does an approval window while it waits for an answer.
- **Keys never leave the background worker.** Pages and content scripts see
  addresses and signed results only.
- **The popup** is the wallet itself: balances, send, receive, history, the
  Osmosis and Ethereum lines, and settings. It reuses the desktop window's
  screens and wording (`web/AetherPayDesktop.jsx`) where they fit.
- **No remote code:** everything is bundled, and dependencies are pinned. The
  build is reproducible, like `aetherd`'s, and its sha256 is published with
  each release.

## What websites can ask: `window.aether`

The interface has one entry point, `aether.request({ method, params })`, in
the style of EIP-1193. Wallets announce themselves with an event
(`aether:announceProvider`, after EIP-6963), so this one never fights another
extension for `window.aether`.

| Method | What it does | Asks you |
|---|---|---|
| `aether_requestAccounts` | Connects the site; returns the address you pick | Once per site |
| `aether_chainId` | `aether-1` | No |
| `aether_sendPayment` `{to, amount, memo?}` | A bank send | Every time (no allowances in phase 1) |
| `aether_payX402` `{paymentRequired}` | Pays a paywall's 402 (its `PAYMENT-REQUIRED` header) and returns the `PAYMENT-SIGNATURE` header (x402 v2) the paywall takes | Every time (no allowances in phase 1) |
| `aether_signAndBroadcast` `{messages, memo?}` | Any Aether message the wallet can show in plain words (send, escrow, job memos, …) | Every time. A message it can't describe is refused |
| `aether_signMessage` `{text}` | Signs a login or proof text, ADR-036 style, so it can never be a transaction | Every time |
| `aether_watchMining` `{}` | Lets the site have the wallet sign lone native `MsgSubmitPoW` finds for the connected account, and nothing else | Once per site; revocable |

The wallet also emits `accountsChanged` and `locked` events.

**Site allowances** (not in phase 1) are the browser's version of agentmcp's
spending limits. For a site you trust, you could approve small payments
without a window each time: at most X per payment and Y per day, in AETH.
They'd be off by default and listed in Settings, where you can revoke them.

An allowance is the one place a site could take money without you seeing a
window: a site that's hacked, or turns hostile, could drain one up to its
limit. So phase 1 asks every time. Allowances come later only if people find
the windows tiresome in real use, and with low ceilings: per site, per day,
in AETH only. Mining (`aether_watchMining`) is a different permission. It
signs fee-free finds that move no money, so it's fine from phase 2.

**Approval windows** show:
- the site's origin, prominently, with a warning when the site is new;
- what will happen, in plain words: amount, recipient, memo, fee;
- the recipient checks from the desktop app: a 20-byte address is refused,
  since aether-1 would refuse it too, and a never-seen address is flagged.

## What the sites gain

| Site | Today | With the extension |
|---|---|---|
| Explorer, Mine | Recovery phrase in page storage | The wallet's account; finds signed under `aether_watchMining`; the phrase moves into the vault ("Import my miner key") |
| Explorer, paid services | Agents only (x402 from code) | A "Pay with Aether Pay" button: a 402 is paid in one approval |
| Explorer, job board | Read-only | Post, offer, hire, deliver and release from the page, each one an approval, with `run_job_check` results shown when the site has them |
| ERC-8004 | Needs Rabby or MetaMask | The Ethereum account signs `register` and `setAgentURI` from the popup |
| Anyone's site | — | Takes AETH payments with a few lines of JavaScript |

## Phases

1. **The wallet.** The vault, create/recover/import (the same 24 words as the
   desktop app), balances, send, receive, history, auto-lock;
   `aether_requestAccounts`, `aether_sendPayment`, `aether_payX402`. On the
   explorer: "Pay with Aether Pay" on the paid services. Chrome, Brave and Edge
   share one build. Every payment asks for approval: no allowances.
2. **Mining and the job board.** The Mine page signs through the extension
   (`aether_watchMining`) and imports its old key. The job board gets action
   buttons. `aether_signAndBroadcast` and `aether_signMessage` arrive here.
3. **Osmosis.** The Osmosis account, Buy and Sell in pool 3737, Send to
   Osmosis and Send home. This is a TypeScript port of `osmo`, held to Go by
   vectors generated from it.
4. **Ethereum and Base.** The Ethereum account: ETH balances, send, and the
   ERC-8004 calls (`register`, `setAgentURI`, later the Aether link and
   feedback from docs/ERC-8004.md).
5. **Route 2.** A MetaMask Snap built from the same signing code, and an ask
   to Keplr and Leap once people use it.

Each phase is a release. The extension ships in GitHub releases as a zip with
its sha256, so it can be loaded unpacked, and in the browser stores once
they've approved it.

## Risks

- **A wallet that holds real money is a target.** Phishing sites, malicious
  updates and lookalike extensions are the usual attacks. The defences:
  - pinned and reproducible builds;
  - origin shown on every approval, and no blind signing;
  - store listings under Aether's name;
  - a `SECURITY.md` route for reports, and the same "no professional audit"
    notice as the release notes.
- **Store review.** Chrome Web Store and Firefox Add-ons allow crypto wallets
  but review them, and can take days or reject a listing over wording. The
  Chrome listing passed its in-depth review (published 2026-12-16); each
  update is reviewed again, and the GitHub zip stays available meanwhile.
- **Chrome stops idle service workers.** Signing must survive that, which is
  why the vault key is in session storage. Long operations, like following an
  IBC transfer to its acknowledgement, keep their state in storage and
  resume.
- **Two apps with the same keys.** The desktop app and the extension derive
  the same accounts from the same words, but don't sync. A sequence clash
  from signing in both at once is retried, as agentmcp does on code 32.

## Decided (Joshua, 2026-12-14)

1. **Name:** "Aether Pay", for the desktop app and the extension alike.
2. **Store accounts:** the Chrome Web Store (and later Firefox and Edge)
   developer account is Joshua Darden's, and the listings are published
   under it with the publisher display name `whoyoujoshin`, the name
   Aether goes by on GitHub (Joshua, 2026-12-15). The listings' contact and support email is
   support@aethchain.org (Cloudflare Email Routing, forwarding to Joshua;
   set up 2026-12-15), so no personal address is public. The privacy
   policy is `docs/PRIVACY.md`, extended for the
   extension: no analytics, and nothing leaves the browser except what's
   sent to the chain's public nodes and the sites you approve.
3. **Allowances:** not in phase 1; every payment asks (see "Site
   allowances" above). Revisit after phase 2, with use to go on.
4. **Order:** Ethereum stays phase 4. Rabby covers the ERC-8004 registration
   until then.
