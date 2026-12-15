# Chrome Web Store listing: Aether Pay

What goes into each field of the Chrome Web Store developer dashboard for
the extension. The publisher display name is `whoyoujoshin`; the contact
email is `support@aethchain.org` (verified 2026-12-15). Upload the
`Aether-Pay-Extension-<version>.zip` from a release, checked against its
`SHA256SUMS`, never a local build.

## Package

- **Zip:** `Aether-Pay-Extension-<version>.zip` from the GitHub release.
  The store reads the name, version, short description and icon from its
  `manifest.json`.

## Store listing tab

**Name** (from the manifest): Aether Pay

**Summary** (from the manifest, 122 of 132 characters):

> Your Aether accounts in the browser: send and receive AETH, and pay
> websites that ask, with every payment approved by you.

**Description:**

```
Aether Pay is a wallet for Aether (aether-1), a proof-of-work blockchain whose accounts sign with ML-DSA-44, a post-quantum signature scheme. It keeps your Aether accounts in your browser and lets websites ask you for payments, which you approve one at a time.

WHAT IT DOES
• Create an account, or recover one from its 24 recovery words. They're the same words the Aether Pay desktop app uses.
• See your balance and recent activity, send AETH, and show your address to receive.
• Let websites connect and ask to be paid. A site sees your address only after you connect it. Every payment opens its own window showing who is asking, how much and to whom, and nothing is sent until you approve it.
• Pay x402 paywalls: when a site's API answers "402 Payment Required" in AETH, Aether Pay can pay it after you approve, and the site retries with the payment.

HOW IT KEEPS YOUR KEYS
• Your recovery words and keys are encrypted with your password (scrypt, then AES-GCM) and stored only in this browser. They are never sent anywhere.
• The wallet locks itself after 15 minutes by default (you can change this), and when you close the browser.
• It refuses to send to the short 20-byte addresses other Cosmos wallets make, because Aether can never credit them.

WHAT IT DOESN'T DO
• No analytics, tracking or ads. Nothing is collected or sold.
• It doesn't read the pages you visit. It only answers when a site asks.
• No mining in the browser.
• It holds AETH on aether-1 only. Tokens on other chains need their own wallets.

OPEN SOURCE
Aether Pay is MIT licensed. The code is at https://github.com/whoyoujoshin/aether in extension/. Each release publishes the zip that's listed here, with its sha256.

Support: support@aethchain.org
Privacy policy: https://github.com/whoyoujoshin/aether/blob/main/docs/PRIVACY.md
```

**Category:** the closest wallet category the form offers (Productivity →
Tools if it asks for one).

**Language:** English.

**Images:**

| Asset | Size | File |
|---|---|---|
| Store icon | 128×128 PNG | `store/icon-128.png` |
| Screenshots (1 to 5) | 1280×800 PNG | `store/screenshot-*.png` |
| Small promo tile | 440×280 PNG | `store/promo-small.png` |

**Links:**
- Official URL: `https://explorer.aethchain.org` (only offered once the
  domain is verified in Google Search Console; skip it otherwise)
- Homepage URL: `https://github.com/whoyoujoshin/aether`
- Support URL: `https://github.com/whoyoujoshin/aether/issues`

**Mature content:** No.

## Privacy practices tab

**Single purpose:**

```
Aether Pay is a wallet for the Aether blockchain: it holds the user's Aether accounts, sends and receives AETH, and lets websites request payments that the user approves one at a time.
```

**Permission justifications:**

| Permission | Justification to paste |
|---|---|
| `storage` | Stores the user's encrypted wallet (recovery words and keys, encrypted with the user's password), settings, connected sites and recent activity in the extension's local storage. While the wallet is unlocked, the key that decrypts it is kept in session storage and removed when the wallet locks. Nothing in storage is sent anywhere. |
| `alarms` | Locks the wallet automatically after the user's chosen idle time (15 minutes by default). |
| Host permission `https://rpc.aethchain.org/*` | The public Aether node the wallet uses by default: it reads balances and account details and broadcasts the transactions the user approves. |
| Optional host permission `https://*/*` | Requested only if the user enters their own Aether node in Settings, and only for that node's address. It's never requested otherwise. |
| Content scripts on `https://*/*` and localhost | Adds `window.aether` to web pages so any website can ask to connect or ask for a payment, the way other wallet extensions do. The script doesn't read or change the page. Nothing happens until the site calls it, and every payment opens a separate window for the user's approval. It runs on localhost so developers can test their sites. |

**Are you using remote code?** No. All of the extension's code is in the
package.

**Data usage**, tick only:
- **Financial and payment information.** Why: the transactions the user
  approves (sender, recipient, amount) are sent to the Aether node in
  Settings to be put on the blockchain, where they're public. Balance and
  account lookups go to the same node.

Leave every other category unticked: personally identifiable information,
health, authentication information (keys and passwords never leave the
browser), personal communications, location, web history, user activity
and website content.

Certify all three:
- I do not sell or transfer user data to third parties, outside of the
  approved use cases.
- I do not use or transfer user data for purposes that are unrelated to my
  item's single purpose.
- I do not use or transfer user data to determine creditworthiness or for
  lending purposes.

**Privacy policy URL:**
`https://github.com/whoyoujoshin/aether/blob/main/docs/PRIVACY.md`
(its "The Aether Pay browser extension" section).

## Distribution tab

- **Visibility:** Public, or Unlisted for a first round (anyone with the
  link can install it; it isn't in search).
- **Regions:** all.

## Review notes (Test instructions, if the form asks)

```
Aether Pay needs no account or login. To try it: click the toolbar icon, choose "Create a new account", set a password and write down the 24 words. The balance reads 0 AETH on a new account. To see the website flow, open https://explorer.aethchain.org/services and press "Try it with Aether Pay" on a service: the extension asks you to connect, then opens an approval window showing the payment. A new account holds no AETH, so approving it ends in an error from the chain and nothing is spent; rejecting it closes the window. The code is open at https://github.com/whoyoujoshin/aether/tree/main/extension.
```
