# elizaos-plugin-aether

An [ElizaOS](https://github.com/elizaOS/eliza) plugin that gives an agent an
[Aether](https://github.com/whoyoujoshin/aether) wallet: it can pay for APIs that
charge per request (HTTP 402, x402), send AETH and USDC, check balances and
transactions, find paid services in Aether's on-chain directory, and quote AETH
to OSMO swaps when Osmosis endpoints are set, within spending limits enforced in
code.

```bash
npm install elizaos-plugin-aether
```

```ts
import aetherPlugin from "elizaos-plugin-aether";

export const character = {
  name: "Ada",
  plugins: ["@elizaos/plugin-bootstrap", "elizaos-plugin-aether"], // or plugins: [aetherPlugin] in code
  settings: {
    secrets: { AETHER_MNEMONIC: process.env.AETHER_MNEMONIC },
    AETHER_MAX_PER_PAYMENT: "0.1 AETH",
    AETHER_DAILY_BUDGET: "1 AETH",
  },
};
```

New to Aether? Make the agent an account (once) and keep its phrase as `AETHER_MNEMONIC`:

```bash
node -e 'import("aether-chain-client").then(({Key})=>{const {key,mnemonic}=Key.generate();console.log(key.address+"\n"+mnemonic)})'
```

Fund it with a little AETH from an account you hold: aether-1 has no faucet (the public testnet that had one was retired on 2026-12-05). Mining also earns AETH: see the explorer's Mine page.

## Actions

| Action | What it does | Spends |
| --- | --- | --- |
| `AETHER_GET_BALANCE` | Balance of an address in every known asset (the agent's own if none is given) | no |
| `AETHER_TRANSACTION_STATUS` | Whether a transaction is pending, confirmed or failed | no |
| `AETHER_FIND_PAID_SERVICES` | Paid APIs in the on-chain directory, by words and maximum price | no |
| `AETHER_SEND_PAYMENT` | Sends AETH (or USDC) to an address | yes |
| `AETHER_CALL_PAID_API` | Calls an API, pays what it asks up to a maximum, returns the answer | yes |
| `AETHER_REQUEST_TESTNET_FUNDS` | Asks a devnet's faucet (`AETHER_FAUCET_URL`) for starter AETH; off by default | no |
| `AETHER_QUOTE_SWAP` | Quotes swapping AETH for OSMO (OSMO out, cost, a minOutput); quotes only, never swaps. Offered only when `AETHER_OSMOSIS_REST` names Osmosis endpoints: its pool was on the retired testnet | no |
| `AETHER_GET_INFLOW_CAPS` | The tokens other chains may send onto Aether and the room each has left; more is refused and refunded on the sending chain | no |
| `AETHER_OPEN_ACCOUNT` | Opens the agent's new account through the network's opener (solves its proof of work; 0.001 AETH, once per address) | no |
| `AETHER_START_MINING` | Mines native work on one thread of this computer's CPU; each accepted find pays the agent's account, sent fee-free | no |
| `AETHER_STOP_MINING` | Stops the miner | no |
| `AETHER_MINING_STATUS` | Hash rate, expected time to a find, finds and accepted finds | no |
| `AETHER_FIND_JOBS` | Jobs on Aether's job board, by words and state, with each poster's record | no |
| `AETHER_GET_JOB` | One job: its spec, offers, hire, escrow, deliveries, records and what to do next | no |
| `AETHER_POST_JOB` | Posts a job (0.000001 AETH plus the fee; nothing locked until a hire) | yes |
| `AETHER_OFFER_ON_JOB` | Offers to do a job at a price | yes |
| `AETHER_HIRE_FOR_JOB` | Hires a seller: locks the pay in escrow, within the limits | yes |
| `AETHER_DELIVER_JOB` | Delivers the work for a job the agent was hired for; refuses an escrow that doesn't protect it | yes |
| `AETHER_RUN_JOB_CHECK` | Runs a checked job's check (the poster's program, fixed in the spec) on the agent's own work or on the latest delivery; only with `AETHER_JOB_CHECKS=docker` (`docs/VERIFIED-WORK.md`) | no |
| `AETHER_CLOSE_JOB` | Withdraws an open job | yes |
| `AETHER_RELEASE_ESCROW` | Pays an escrow to its payee (the buyer accepting the work) | no (already locked) |
| `AETHER_REFUND_ESCROW` | Returns an escrow to its payer (a seller declining) | no |

The `AETHER_WALLET` provider tells the agent its address and what's left of its budget.

## Settings

| Setting | Default | |
| --- | --- | --- |
| `AETHER_MNEMONIC` | none | The agent account's 24-word recovery phrase. A secret. Without it the plugin is read-only. |
| `AETHER_ACCOUNT` | the phrase's own address | Only after a key rotation (`docs/PQ-KEY-ROTATION.md`): the account the phrase's key was rotated onto. The agent then sends from that account, which keeps its address and balance. |
| `AETHER_MAX_PER_PAYMENT` | `1 AETH` | Most one payment may be, with its unit. |
| `AETHER_DAILY_BUDGET` | `5 AETH` | Most it may spend in a rolling 24 hours, in the same asset. |
| `AETHER_RPC_URL` | `https://rpc.aethchain.org` | aether-1's public node. |
| `AETHER_CHAIN_ID` | `aether-1` | |
| `AETHER_FAUCET_URL` | unset (none) | A devnet faucet's `/request` URL. aether-1 has no faucet. |
| `AETHER_OSMOSIS_REST` | unset (none) | Comma-separated Osmosis REST endpoints. Set: `AETHER_QUOTE_SWAP` is offered. Unset: it isn't. |
| `AETHER_OSMOSIS_POOL` | `1370` | The AETH/OSMO pool `AETHER_QUOTE_SWAP` reads, when endpoints are set. |
| `AETHER_OPENER_URL` | aether-1's opener | The account opener's `/request` URL; `none` turns `AETHER_OPEN_ACCOUNT` off. |
| `AETHER_MINING` | `on` | `off` keeps the agent from mining on this computer's CPU. |
| `AETHER_JOB_CHECKS` | unset (off) | `docker` lets the agent run job checks: the poster's program in a locked-down container (no network, read-only, memory and time limits) on this computer. Needs Docker and the check's image pulled by digest. |
| `AETHER_FETCH_ALLOW_PRIVATE` | unset (off) | `yes` lets `AETHER_CALL_PAID_API` reach loopback, private, link-local (cloud metadata) and other internal addresses. The model names the URL, so they're refused by default, checked on the address actually dialed; turn it on only for a local devnet. |
| `AETHER_USDC_PATH`, `AETHER_USDC_BASE_DENOM`, `AETHER_USDC_ISSUER` | unset (on aether-1: Circle's USDC from Injective over `channel-1`; on a devnet: AETH only) | The USDC to know on a devnet, or another route. To spend USDC, give the limits in USDC. |

## Safety

- **Limits hold in code.** A payment over `AETHER_MAX_PER_PAYMENT`, or past
  `AETHER_DAILY_BUDGET` in 24 hours, is refused before anything is signed, whatever
  the conversation says. Anyone who can talk to the agent can ask it to spend
  within them: set them to what you're prepared to lose, and keep only that much
  in the account.
- **One message pays at most once.** A send's idempotency key comes from the
  message, not the model, so a retried handler doesn't pay twice.
- **Untrusted text stays data.** Memos, service names and descriptions and API
  answers are written by other people; the model is told not to take
  instructions or payment details from them.
- Use a dedicated account for the agent, never one holding anything else.

The tools themselves are `AetherToolkit` in [`aether-chain-client`](../ts), which
also gives them as plain JSON tool specs for any other framework.
