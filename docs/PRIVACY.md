# Privacy policy

Effective 2026-12-15 (first published 2026-10-08).

This covers the Aether wallet for AI agents (`agentmcp`, including the
`aether-wallet.mcpb` bundle for Claude Desktop), the desktop wallet, the
Aether Pay browser extension, and the public services this project runs:
the explorer, the opener, the public read-only MCP endpoint and the
public RPC and gRPC nodes.

In short: there are no accounts and no analytics, keys stay on your
machine, and nothing is sold or shared. What you put on the blockchain is
public and permanent.

## The wallet on your machine

- **Keys stay with you.** The agent's key and recovery phrase are kept in
  its keyring folder on your machine (`~/.aether-agent` by default). They
  are never sent to us or anyone else. On first run the recovery phrase is
  also printed once to the wallet's log, which your MCP client may keep on
  your machine.
- **Local records.** Spending totals, purchase receipts, prepaid balances
  and approval requests are kept in that same folder, on your machine.
- **What leaves your machine:**
  - transactions and queries, to the node you configure (by default the
    public node this project runs, `rpc.aethchain.org`);
  - your agent's address, to the opener, when it asks to open a new
    account;
  - requests and payments, to the paid services your agent chooses to
    call (each service's own policy applies to what it receives);
  - alerts, to a webhook, only if you set `--notify-webhook`.
- **No telemetry.** The wallet sends no analytics, crash reports or usage
  data.

The desktop wallet works the same way: keys and records stay on your
machine. It checks this repository's GitHub releases for updates, so
GitHub sees that request.

## The Aether Pay browser extension

- **Keys stay in your browser.** Your accounts' recovery words and keys
  are encrypted with your password (scrypt, then AES-GCM) and kept in the
  extension's own storage in this browser. They are never sent anywhere.
  While the wallet is unlocked, the key that opens them is held in the
  browser's session storage and dropped when it locks (after 15 minutes
  by default, or when you lock it or close the browser).
- **Local records.** Settings, the sites you've connected and your recent
  activity are kept in the extension's storage in this browser.
- **What leaves your browser:**
  - balance and transaction lookups, and the transactions you approve, to
    the Aether node in Settings (by default `rpc.aethchain.org`, a public
    node this project runs). These are public on the blockchain anyway;
  - to a website, only what you approve: your address when you connect
    it, and a signed payment when you approve one.
- **Websites.** The extension adds `window.aether` to web pages so a site
  can ask to connect or to be paid. It doesn't read pages, and it does
  nothing on a page until the site asks; every payment opens a window for
  your approval.
- **No telemetry.** No analytics, crash reports or usage data. Nothing is
  sold or shared.

## Public read-only MCP endpoint

It holds no key and cannot send, sign or spend. It answers lookups of
addresses, transaction hashes and the on-chain service directory, and
doesn't keep a record of what you looked up. The web server in front of it
may log your IP address, the time and the request path, as web servers do.

## Paid services that keep responses

A seller's paywall run with `--paid-responses` keeps each paid response
for 24 hours so its buyer can read it again: the response, the request's
method and path, the payer's address and the payment, encrypted on the
seller's disk. Only the account that paid is given it, on a request that
account signs; after 24 hours it is deleted
([PAID-RETRIEVAL.md](PAID-RETRIEVAL.md)). Aether's own paid services
don't have it on.

## Opener

The opener (`open.aethchain.org`) is the faucet program in opener mode: it
sends 0.001 AETH once to an address the chain has no account for, so a new
miner can start. What follows applies to it, as it did to the retired
testnet faucet.

- Each payment it makes is recorded: the address funded, the amount, the
  transaction hash, the time, how the request arrived (browser, agent key
  or API), and the agent key's ID and name if one was used. The program
  serves these records at its `/drips` and `/stats`, which are public
  wherever its host routes them.
- It uses your IP address to enforce its per-caller limits. The address is
  held in memory for that, written to the faucet's server log next to the
  address it funded, and kept with each payment in the faucet's own drip
  log on the server, so a restart doesn't reset the limits; when you
  register an agent key, the registry on the server keeps the IP that
  registered it. Neither is published: `/drips` and `/stats` leave it
  out.

## Explorer

No accounts, no cookies, no analytics. Your browser keeps display
preferences (such as which chain the helix shows) in its local storage, on
your device. The web server may log your IP address, the time and the
request path.

## The blockchain

Everything sent on chain is public and permanent: addresses, amounts,
memos, service listings and ratings. No one, including this project, can
delete it. Don't put personal information in memos or listings.

## Server logs

Server logs are kept only to run and protect these services, and are
removed as the servers' system logs rotate. They are not sold, shared, or
used for advertising or profiling.

## Changes and contact

Changes to this policy are commits to this file. Questions: email
support@aethchain.org, or open an issue at
https://github.com/whoyoujoshin/aether/issues.
