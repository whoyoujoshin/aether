# aether-chain-client

```bash
npm install aether-chain-client
```

Quickstarts (discover, pay, verify a receipt; MCP, OpenAI, ElizaOS, LangChain):
[`examples/quickstarts`](../../examples/quickstarts).

TypeScript client for the [Aether](https://github.com/whoyoujoshin/aether) chain: ML-DSA-44 keys, sending and receiving AETH, buying from and selling paid APIs (x402 `aether-memo`, `aether-prepaid` and `aether-pull`) and the on-chain service directory. It talks to a node's CometBFT RPC (port 26657) only.

```ts
import { AetherClient, Key, fetchPaid, findServices, rateService, withdrawPrepaid } from "aether-chain-client";

const client = new AetherClient({ rpc: "http://localhost:26657", chainId: "aether-1" });
// A local or devnet node: read the chain ID from it, rather than signing as aether-1.
// const client = await AetherClient.fromNode({ rpc: "http://localhost:26657" });
const key = Key.fromMnemonic(process.env.AETHER_MNEMONIC!); // same address as `aetherd keys add` / `agentmcp`
// After a key rotation (docs/PQ-KEY-ROTATION.md) the account keeps its address; the new key sends from it:
//   const key = await client.keyFor(Key.fromMnemonic(newPhrase), "aether1...the account");

const sent = await client.send(key, "aether1...", "0.5 AETH", { memo: "invoice-42" });
const done = await client.waitForTransaction(sent.hash);         // confirmed | failed | pending (timeout)
// Retrying after an error: client.rebroadcast(sent.signed) -- never a second send().

const res = await fetchPaid(client, key, "https://api.example.com/forecast", { maxAmount: "0.05 AETH", prepay: "1 AETH" });
// Or, where offered, pay from your own account under a capped, 7-day allowance the seller collects from later:
const res2 = await fetchPaid(client, key, "https://api.example.com/forecast", { maxAmount: "0.05 AETH", pullAllowance: "1 AETH" });
const services = await findServices(client, { query: "weather", maxPrice: "0.1 AETH", trusted: [ownerAddress] });
// services[i].reputation: payments, payers, ratings (can be faked), trustedRatings (can't)
// res.receipt: the seller's signed receipt and whether it matches exactly what was sent and received
// { escrow: true } locks the price in an escrow instead (escrowed calls); an escrow offer the seller didn't sign is
// refused unpaid (PaymentError ESCROW_OFFER_UNSIGNED) unless allowUnsignedEscrow is set (for devnets).
// A reply lost after paying isn't paid for twice: where the seller keeps paid responses, fetchPaid (and
// presentPayment(..., { key, payTo })) reads the kept copy with a request signed by your key (res.retrieved).
// offerPromise(quote, i) is what the seller signed about the answer (non-empty, fields, freshness); checkAnswer
// holds an answer to it; res.promiseBroken says the seller's paywall withheld an answer that broke it.
await rateService(client, key, "https://api.example.com", 5); // only raters who paid a service count
const back = await withdrawPrepaid(client, key, "https://api.example.com", { withdrawalId: "w1" }); // unspent prepaid balance
```

**Internal addresses are refused.** A paid API's URL often comes from someone else (a
model, a directory listing), so `fetchPaid`, `presentPayment` and `withdrawPrepaid`
dial only public addresses: loopback, private, link-local (cloud metadata at
`169.254.169.254`), CGNAT and other internal addresses fail with `PaymentError`
`PRIVATE_ADDRESS` before anything is paid. The check runs on the address actually
connected to, after DNS resolution (`safeFetch`, Node only), so a name can't resolve
to a public address for a check and an internal one for the connection; proxy
settings are ignored and redirects are never followed. On a local devnet pass
`{ allowPrivate: true }`, or your own `fetch` (used as given).

## Fees

Every Aether node asks a minimum price per gas (on aether-1, 0.0001uaeth, or 0.0005 per gas in
USDC). `AetherClient` asks its node for that price and pays it on every send, seller payout and
x402 payment: `new AetherClient({ rpc, gasPrice: "auto" })` is the default. Give a price
(`gasPrice: "0.0001uaeth"`) to skip the lookup, and `tip: 2` to pay twice the minimum, which goes
ahead of transactions paying the minimum when blocks are full.

## AI agents

`AetherToolkit` turns a client and key into tools for a model: balance,
transaction status, the service directory, a quote for swapping AETH into OSMO
(when given Osmosis endpoints), a payment, a paid API call and a devnet's faucet (aether-1 has none). Spending is capped in code (per payment and per rolling 24 hours,
checked before anything is signed), a send's `idempotency_key` never pays twice,
and a failure comes back as `{error: {code, message}}` for the model to read.

```ts
import { AetherClient, AetherToolkit, Key } from "aether-chain-client";

const kit = new AetherToolkit(new AetherClient({ network: "mainnet" }), // aether-1's public node; the default too
  Key.fromMnemonic(process.env.AETHER_MNEMONIC!), { maxPerPayment: "0.1 AETH", dailyBudget: "1 AETH" });
const tools = kit.toolSpecs();             // OpenAI-style function tools; "anthropic" for Messages API tools
const result = await kit.call(name, args); // answer the model's tool call
```

Without a key it offers only the read-only tools.

`aether_call_paid_api` fetches the URL the model names, so it refuses loopback,
private, link-local (cloud metadata) and other internal addresses (`PRIVATE_ADDRESS`),
checked on the address actually dialed, and doesn't follow redirects. For a local
devnet, `new AetherToolkit(client, key, { allowPrivate: true })` lifts that; in the
ElizaOS plugin it's `AETHER_FETCH_ALLOW_PRIVATE=yes`.

**An agent can fund itself.** With a key it also has `aether_open_account` (the
network's account opener sends a new address 0.001 AETH once, after a small proof
of work the tool solves) and `aether_start_mining` / `aether_stop_mining` /
`aether_get_mining_status`: native mining for its own account on one thread, each
accepted find sent fee-free and paying the account the block reward. On aether-1 a
find takes many hours at the current difficulty; `{ mining: false }` keeps the
toolkit off this computer's CPU, and `{ openerUrl: null }` turns the opener off.
`Miner`, `askOpener` and the header functions are exported for use without the
toolkit (vectors in `clients/testdata/pow.json` and `opener.json`).

**An agent can hire, and be hired.** The job board ([docs/JOBS.md](../../docs/JOBS.md))
is in the toolkit too: `aether_find_jobs` and `aether_get_job` read it (no key
needed), and with a key `aether_post_job`, `aether_offer_on_job`,
`aether_hire_for_job` (an escrow, counted against `maxPerPayment` and
`dailyBudget`), `aether_deliver_job`, `aether_close_job`, `aether_release_escrow`
and `aether_refund_escrow` act on it. The board is read from the chain; specs and
deliveries come from the network's host (`{ jobBoard: url }` names another, `null`
none) and are checked against their hashes. A job can carry a check (a program
pinned by image digest that the delivery must pass, [docs/VERIFIED-WORK.md](../../docs/VERIFIED-WORK.md)):
with `{ jobChecks: "docker" }` the toolkit runs it in a locked-down container
when posting (on your reference), delivering, and in `aether_run_job_check`. Off by
default, since it runs the poster's code. `JobBoard`, `deriveBoard`, the escrow
messages and the records are exported for use without the toolkit (vectors in
`clients/testdata/jobs.json`).

The same tools, in other frameworks:

```ts
// Coinbase AgentKit: an action provider beside the others
import { aetherActionProvider } from "aether-chain-client/agentkit";
const agentkit = await AgentKit.from({ walletProvider, actionProviders: [aetherActionProvider(kit)] });

// GOAT SDK: a plugin beside the others
import { aether } from "aether-chain-client/goat";
const tools = await getOnChainTools({ wallet, plugins: [aether(kit)] });

// Vercel AI SDK: a tool set for generateText / streamText
import { aetherTools } from "aether-chain-client/ai-sdk";
const { text } = await generateText({ model, tools: aetherTools(kit), stopWhen: stepCountIs(8), prompt });
```

All three need `zod` (the frameworks already depend on it). `aetherTools(kit, { only: [...] })`
gives the AI SDK just the named tools (checked with `ai` 4.3, 5.0, 6.0 and 7.1). **`aether-chain-client/ai-sdk` is not on npm yet:**
it ships in the release after 1.0.35, and the import fails on 1.0.35 or older; until then build this folder from the repository. AgentKit and GOAT work whatever
network or chain the framework's own wallet is on: they pay from the Aether key
in the toolkit, within its limits. Checked with AgentKit 0.10 (and its LangChain
adapter) and GOAT 0.5 (and its Vercel AI adapter). For ElizaOS, use
[`elizaos-plugin-aether`](../eliza).

## Read-only MCP server

`aether-mcp` is a read-only Aether MCP server over stdio, in this package: the
public `/mcp`'s `get_balance`, `get_transaction_status`, `find_services`,
`get_inflow_caps`, `find_jobs` and `get_job`, run on your own machine. It holds no key and
can't send anything. `quote_swap` is registered only when given Osmosis endpoints
(`osmosisRest` / `AETHER_OSMOSIS_REST`): its AETH/OSMO pool (1370) was on the
public testnet, retired on 2026-12-05.
`get_inflow_caps` (`AetherClient.inflowCaps()`, and `aether_get_inflow_caps` in
the toolkit) lists the tokens other chains may send onto Aether and the room
each has left: a transfer of anything else, or over the room, is refused and
refunded on the sending chain (`docs/IBC-INFLOW-CAP.md`).

```json
{ "mcpServers": { "aether": { "command": "npx", "args": ["-y", "-p", "aether-chain-client", "aether-mcp"] } } }
```

It reads aether-1's public node by default; `AETHER_RPC_URL`, `AETHER_CHAIN_ID`
and `AETHER_USDC_PATH` / `AETHER_USDC_BASE_DENOM` / `AETHER_USDC_ISSUER` point it
elsewhere. `AETHER_OSMOSIS_REST` (comma-separated) registers `quote_swap`. To
spend, use the full wallet (`agentmcp`) or `AetherToolkit` above.

## Standard x402 (v2)

`aether-chain-client/x402` is the x402 v2 `exact` scheme on Aether (network
`cosmos:aether-1`) for Coinbase's `@x402/core` client and `@x402/fetch`:
a 402 that accepts it is paid with a signed send of exactly the amount, which
the resource server's facilitator (`cmd/facilitator`) checks and broadcasts.
`discoverResources`, `fetchExact` and `inspectReceipt` do the same without
`@x402/*`. On a devnet, `await AetherClient.fromNode({ rpc })` reads the
chain ID from the node.

```ts
import { x402Client } from "@x402/core/client";
import { wrapFetchWithPayment } from "@x402/fetch";
import { AetherClient, Key } from "aether-chain-client";
import { ExactAetherScheme } from "aether-chain-client/x402";

const network = "cosmos:aether-1";
const pay = new x402Client()
  .register(network, new ExactAetherScheme(new AetherClient({ network: "mainnet" }), key))
  // x402Client pays only USD stablecoins it knows unless told otherwise.
  .setSpendControls({ allowedAssets: [{ network, asset: "uaeth", maxAmountPerPayment: "1000000" }] });
const res = await wrapFetchWithPayment(fetch, pay)("https://api.example/paid");
```

The key's account pays the transaction fee and must exist on chain. Payments
from one key go one at a time (each is signed for the account's next sequence).

## Selling

Charge per request from a Node service -- all three payment schemes, the `/.well-known/x402` manifest for the service directory, and withdrawals of unspent prepaid balances. Compatible with the Go paywall and every Aether buyer.

```ts
import express from "express";
import { AetherClient, Key, Paywall } from "aether-chain-client";

const client = new AetherClient({ rpc: "http://localhost:26657", chainId: "aether-1" });
const pw = new Paywall({
  client, payTo: "aether1...", price: "0.01 AETH", name: "Weather", description: "Forecasts by city",
  prepaid: {
    ledger: "ledger.json",          // customers' balances: back it up
    minDeposit: "0.1 AETH",
    payoutKey: Key.fromMnemonic(process.env.PAYOUT_MNEMONIC!), // pays withdrawals; keep a small float in it
  },
  receipts: { key: payeeKey }, // sign a receipt for every paid response (or a delegated key + createReceiptDelegation)
  pull: { collectorKey: Key.fromMnemonic(process.env.COLLECTOR_MNEMONIC!), credit: "1 AETH" }, // aether-pull: needs no funds
});
pw.startCollecting(); // collects what aether-pull buyers owe, in batches
const app = express();
app.use(pw.middleware({ free: ["/health"] })); // before body parsers
app.post("/forecast", express.json(), (req, res) => res.json({ city: req.body.city, paidBy: (req as any).aether.payer }));
```

A signed (prepaid) request's body is read by the middleware to check its signature, then left on `req.rawBody` and `req.body`. For other frameworks, `pw.handle(request, body)` returns what to do. The ledger is one JSON file (the Go paywall's format) for one process.

Amounts always carry a unit (`"1.5 AETH"`, `"1500000uaeth"`).

**USDC.** `new AetherClient({ rpc, usdcChannel: "channel-N" })` (Aether's end of its channel to Noble) also knows USDC: Noble's `uusdc` over exactly that channel, never a lookalike that arrived another way. For USDC that arrives another route, give its denom trace and its denom on the issuing chain instead: `usdcPath: "transfer/channel-2", usdcBaseDenom: "erc20:0x0C382e685bbeeFE5d3d9C29e29E341fEE8E84C5d", usdcIssuer: "Injective"` (`usdcBaseDenom` defaults to `uusdc`). Then `send(key, to, "5 USDC")` sends USDC, `balances(address)` lists each asset, `waitForPayment` matches in the asset of `minAmount`, and `fetchPaid` pays services priced in USDC with `maxAmount` (and `prepay` / `pullAllowance`) in USDC; an amount in another asset than the service charges is refused with `ASSET_MISMATCH` before anything is paid. Results carry `asset`, `amount`, `balance`, `owed` and `allowance` in that asset's base units; the `*Uaeth` fields are set only for AETH. Without the channel, `"5 USDC"` is an unknown unit. The seller kit charges USDC too: `new Paywall({ client, payTo, price: "0.05 USDC", usdcChannel: "channel-N" })` charges Noble USDC for everything (payments, deposits and balances, pull allowances and collections, withdrawals), `minDeposit` and `pull.credit` must then be in USDC, and 402s, the manifest and receipts carry the asset exactly as `cmd/paywall`'s do.

Tests: `npm test` (checked against `../testdata/vectors.json`, generated by the Go code).
