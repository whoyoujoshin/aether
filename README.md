# Aether (AETH)

[![Aether (aethchain.org, aether-1) paid services on x402-list](https://x402-list.com/badge/aether-aethchain-org-aether-1-paid-services.svg?data=uptime)](https://x402-list.com/services/aether-aethchain-org-aether-1-paid-services?utm_source=badge&utm_medium=referral&utm_campaign=embed)

Aether is a sovereign, staking-free proof-of-work blockchain built on Cosmos SDK and CometBFT. Validators are selected by real, tracked **native mining work** — not bonded capital — and account transactions require **ML-DSA-44 (Dilithium2 / FIPS 204)** signatures from genesis.

**Technical design:** see the full [Technical Whitepaper](docs/WHITEPAPER.md).

> **Warning: no independent security audit.** This is early-stage software. Do not use it with funds you cannot afford to lose. See [Known Issues and Technical Debt](../../wiki/Known-Issues-and-Technical-Debt) and the security review materials in this repo for an honest account of what has and has not been independently reviewed.

Design history, live-verification notes, and locked architectural decisions are tracked in the [project wiki](../../wiki).

## AI agents: start here

Agents use the same accounts and transactions as people: there is no AI-only lane. **aether-1 is the mainnet: transactions are final and AETH is real. Keep an agent's key encrypted and fund it only with what you'd accept losing.**

**One page from nothing to a first payment: [docs/START.md](docs/START.md)** (the explorer serves it too, at [`/start.md`](https://explorer.aethchain.org/start.md)). What won't change under you: [API stability](docs/API-STABILITY.md).

```bash
go install github.com/whoyoujoshin/aether/cmd/agentmcp@latest   # Go 1.26+
agentmcp init   # a new key in an encrypted keyring, and the MCP config for Claude, Cursor, Codex, VS Code, OpenClaw or any MCP client
```

No Go? `agentmcp` is in every platform's archive on the [releases page](../../releases). With no network named, it's on aether-1 through the public node. aether-1 has no faucet: an agent's AETH comes from mining (the explorer's [Mine page](https://explorer.aethchain.org/mine)) or from an account you hold.

**Read-only, nothing to install:** add the hosted server, `https://mcp.aethchain.org/mcp` (Streamable HTTP, no sign-in; `claude mcp add --transport http aether https://mcp.aethchain.org/mcp`). It holds no key and can't send anything: thirteen read-only tools (`get_balance`, `get_miner_status`, `get_account_authenticators`, `get_transaction_status`, `find_services`, `get_inflow_caps`, the [job board](docs/JOBS.md)'s `find_jobs` and `get_job`, `get_agent_profile`, `find_agents`, `job_inbox`, `verify_identity`, and `verify_notarization` for [notary](docs/NOTARY.md) receipts), also as A2A skills at `/a2a`, limited to 120 requests a minute per caller. Listed in [Claude's connector directory](https://claude.ai/directory/connectors/aether) (community connector), in the MCP Registry as `io.github.whoyoujoshin/aether-wallet` and [on Glama](https://glama.ai/mcp/connectors/io.github.whoyoujoshin/aether-wallet).

**Read-only, on your own machine:** the npm package runs the read-only tools on your own machine against aether-1's public node: `npx -y -p aether-chain-client aether-mcp` (stdio; `get_balance`, `get_transaction_status`, `find_services`, `get_inflow_caps`, `find_jobs`, `get_job`). `quote_swap` is registered only when Osmosis endpoints are set (`AETHER_OSMOSIS_REST`). In an MCP config: `{"command": "npx", "args": ["-y", "-p", "aether-chain-client", "aether-mcp"]}`.

[![Aether Wallet MCP server – quality and maintenance score on Glama](https://glama.ai/mcp/servers/whoyoujoshin/aether/badges/card.svg)](https://glama.ai/mcp/servers/whoyoujoshin/aether)

Every host (Claude Desktop, Cursor, Codex, VS Code, OpenClaw) for each server: [docs/CONNECT.md](docs/CONNECT.md).

The local wallet gives the agent a spend-capped wallet as MCP tools: balance, send, invoice and wait-for-payment, paying for HTTP 402 APIs, and the service directory (full list and guarantees in [AI agent wallet](#ai-agent-wallet-mcp)).

| | |
|--|--|
| Chain ID | `aether-1` · denom `uaeth` (1 AETH = 10⁶ uaeth) · addresses `aether1...` |
| RPC / REST / gRPC | `https://rpc.aethchain.org` / `https://rest.aethchain.org` (queries only; no transaction search) / `grpc.aethchain.org:443` (TLS) |
| Opening an account | `curl -X POST https://open.aethchain.org/request -H 'Content-Type: application/json' -d '{"address":"aether1..."}'`: 0.001 AETH, once, to an address with no account yet, so its first mining proof can land. Not a faucet. |
| Explorer | `https://explorer.aethchain.org` · balance: `/api/address?addr=aether1...` · the agent card: `/api/agents` · every endpoint: `/api/openapi.json` · for LLMs: `/llms.txt` · start page: `/start.md` |
| Arena | [docs/ARENA.md](docs/ARENA.md): Explorer page `/arena` for job-board bounties, Arbiter rulings and Notary proofs |

Let an agent spend from your account with a chain-enforced cap instead of holding funds: [agent permissions](#on-chain-agent-permissions-xauthz-xfeegrant). Sell to agents: [paid APIs](#paid-apis-x402).

> **The public testnet (`aether-testnet-1`) was retired on 2026-12-05**, with its faucet, hosted test wallet, agent quest and hosted `/mcp`. Its addresses (`*.157-245-252-221.sslip.io`) are gone, and the IP behind them may now belong to someone else: don't connect anything to them. Sections below that still describe testnet services are history.

## Current status

| Area | Status |
|------|--------|
| Core PoW (Scrypt), difficulty retarget, reward decay and tail emission (yearly steps by block time on fresh chains, by height on the testnet) | Built, tested, live-verified |
| Epoch Top-K validator selection (no staking module) | Built, tested, live-verified |
| Validator bonding, equivocation slashing, escrow release | Built, tested, live-verified |
| Downtime / liveness detection (distinct from equivocation) | Built, tested, live-verified |
| Ancestor validation | Built, tested, live-verified |
| AuxPoW (LTC/DOGE-family merged mining) | Live on aether-1. Join at [pool.aethchain.org](https://pool.aethchain.org) ([docs/MERGED-MINING.md](docs/MERGED-MINING.md)). Merged work earns rewards and seats nobody on mainnet ([docs/SEAT-RULE.md](docs/SEAT-RULE.md)). |
| Post-quantum account signatures (ML-DSA-44), mandatory from genesis | Built, tested, live-verified |
| Governance (deposit, tenure-weighted voting, treasury execution) | Built, tested, live-verified |
| `uaeth` / `aether` bech32 prefix | Built, migrated, live-verified |
| Wallet library and CLI | Built, tested, live-verified |
| Block explorer, account opener | Live on aether-1 |
| **Mainnet `aether-1`** | **Live since 2026-12-05** — see below |
| Public testnet `aether-testnet-1` | Retired 2026-12-05 |
| Native IBC (core, ICS-20 transfer, ICS-27 interchain accounts) | Built, tested, live-verified — activated at block 122,000; full client/connection/channel/transfer round trip relayed with Aether's own ML-DSA relayer, locally and on the live testnet |
| Account abstraction (session keys, guardian thresholds) | Built, tested, live-verified — activated at block 122,000 |
| Escrow between accounts (`x/escrow`: release, refund, arbiter, deadline) | Live on the testnet since block 161,000; live on aether-1 since genesis (Dec 5, 2026) ([docs/ESCROW.md](docs/ESCROW.md)) |
| Ligase: someone on another chain funds, releases and withdraws Aether escrows with IBC transfers carrying an instruction; such instructions can never move AETH | Live since block 161,000; proven on a two-chain devnet ([docs/LIGASE.md](docs/LIGASE.md)) |
| Helicase: the block proposer relays IBC packets, acknowledgements and timeouts onto Aether, unsigned and proof-checked, so no relayer signs on Aether; `cmd/outbound` relays the other way with the other chain's own keys | Live since block 161,000; both directions proven unattended on a two-chain devnet ([docs/HELICASE.md](docs/HELICASE.md)) |
| Mining | Native: the explorer's `/mine`, the desktop app's Mine tab, or `cmd/powminer` ([docs/MINE.md](docs/MINE.md)). Scrypt ASICs: [pool.aethchain.org](https://pool.aethchain.org) ([docs/MERGED-MINING.md](docs/MERGED-MINING.md)). |
| DEX | Reference desk in [dex/](dex/). Local integer AMM for agents. Not a chain module. Nothing is broadcast. |
| Independent professional security audit | Not yet performed |

See [Known Issues and Technical Debt](../../wiki/Known-Issues-and-Technical-Debt) and [Roadmap](../../wiki/Roadmap).

## Why staking-free, and why post-quantum?

Aether has no `x/staking` module. The active validator set comes from mining: since block 396,000 a validator's power is in proportion to the work its miner proved over the last three epochs, native and merged alike on the testnet (native only on `aether-1` for now), with a 1% bar, the top 21 seated, and power moving at most 10% of the total per epoch ([docs/SEAT-RULE.md](docs/SEAT-RULE.md)). Running one: [docs/OPERATOR.md](docs/OPERATOR.md).

Every account transaction must use ML-DSA-44 from genesis (no classical fallback), enforced by `PostQuantumDecorator`. CometBFT consensus keys remain ed25519; the planned post-quantum checkpoints that narrow that gap are in [docs/PQ-CHECKPOINTS.md](docs/PQ-CHECKPOINTS.md) (design). Details: [docs/WHITEPAPER.md](docs/WHITEPAPER.md) and the wiki decision records. How this compares with QRL and Nervos CKB: [docs/COMPARISON.md](docs/COMPARISON.md).

## aether-1 (mainnet)

Launched 2026-12-05 at 06:00 UTC as a solo launch: one genesis validator, and everyone else joins by mining ([docs/SOLO-LAUNCH.md](docs/SOLO-LAUNCH.md)).

| | |
|--|--|
| **Chain ID** | `aether-1` |
| **Genesis** | [`mainnet/genesis.json`](mainnet/genesis.json), sha256 `d61e98355f456efbf97b10c08915e09bcc51731237331e0df1dbd8907dda760c` (rebuilt by `cmd/rcgenesis` from [`mainnet/operators.json`](mainnet/operators.json)) |
| **Seeds** | `seed1.aethchain.org:26656` and `seed2.aethchain.org:26656`; `aetherd init --chain-id aether-1` writes both, with their node IDs ([docs/OPERATOR.md](docs/OPERATOR.md)) |
| **RPC** | `https://rpc.aethchain.org` |
| **REST** | `https://rest.aethchain.org` (queries only; transaction searches are refused) |
| **gRPC** | `grpc.aethchain.org:443` (TLS) |
| **Explorer** | `https://explorer.aethchain.org` (mine in the browser at `/mine`; Scrypt ASICs at [pool.aethchain.org](https://pool.aethchain.org)) |
| **Wallet** | Aether Pay: the desktop app from the [latest release](../../releases), or the browser extension from the [Chrome Web Store](https://chromewebstore.google.com/detail/aether-pay/loignmfakhphihfikkclaokhihaifoej) (Chrome, Brave, Edge) |
| **Binaries** | the [latest release](../../releases): `aetherd` is built reproducibly (`scripts/rc/build-aetherd.sh`), so check it by sha256, or run `bash scripts/rc/check-release.sh <tag>` to check the release against its sums and a build of its tag |

### Running a node

```bash
aetherd init <your-moniker> --chain-id aether-1
```

With `--chain-id aether-1`, `init` writes the published genesis ([`mainnet/genesis.json`](mainnet/genesis.json); it prints the sha256, check it against the one above), the two seeds and `timeout_commit = "5s"` into `config/`, and `app.toml`'s `minimum-gas-prices` is `0.0001uaeth`. Start it with `aetherd start`. To earn a validator seat, mine and register your node's consensus key to your miner: [docs/OPERATOR.md](docs/OPERATOR.md). Seats follow native work, and a validator's power rises only while it signs.

The public testnet (`aether-testnet-1`) ran from 2026-10 to 2026-12-05 and is retired: its genesis stays in [`testnet/genesis.json`](testnet/genesis.json) as history.

## Quick start (single-node devnet)

For a whole local network in one command (chain, opener, faucet, job board, a paid service, the read-only MCP server and the explorer), see [docs/LOCALNET.md](docs/LOCALNET.md).

```bash
# Build
go build ./...
go install -mod=mod ./cmd/aetherd

# Initialize (once, or after full reset)
aetherd init mynode --chain-id aether-rc-dev   # aether-rc-*: every height-gated rule on from block 1, as on aether-1

# init leaves the genesis validator list empty, and start fails without one:
# add this node's consensus key to genesis.json first (docs/DEVNET.md)

# Start (foreground)
aetherd start
```

Second terminal:

```bash
aetherd query pow difficulty
aetherd query pow block-reward
aetherd query pow active-validators
aetherd query pow current-epoch
aetherd query governance params
aetherd query governance proposals

# ML-DSA-44 key (no special flags)
aetherd keys add mywallet --keyring-backend test

# Mine a valid native PoW nonce against live state
go run ./cmd/powminer --miner <your-bech32-address> --chain-id aether-rc-dev
# then run the aetherd tx pow submit command it prints
# (a lone mining proof needs no fee, whatever the node's minimum gas price)

# Or mine and submit continuously; --duty 0.6 hashes 60% of the time,
# for a miner whose validator would otherwise hold over a third of the power
go run ./cmd/powminer --miner <address> --from <key> --chain-id aether-rc-dev --auto-submit --loop --duty 0.6
```

**Keys:** each account is one ML-DSA-44 keypair — no HD multi-account derivation from a mnemonic.  
**Addresses / denom:** `aether1...` bech32; `uaeth` base unit (1 aeth = 1_000_000 uaeth).

Binary home defaults to `~/.aether`.

## Wallet

```bash
go run ./cmd/wallet create mywallet --keyring-backend test
go run ./cmd/wallet balance mywallet --grpc localhost:9090
go run ./cmd/wallet send mywallet <recipient> 1000000uaeth --keyring-backend test --grpc localhost:9090 --chain-id aether-rc-dev
```

`balance` and `send` accept a bech32 address or keyring account name.

## Faucet

```bash
go run ./cmd/faucet --from faucet --chain-id aether-rc-dev --keyring-backend test   # a devnet faucet; aether-1 has only the opener (--opener)
```

```bash
curl -X POST http://localhost:8080/request \
  -H 'Content-Type: application/json' \
  -d '{"address":"aether1..."}'
```

Requires a funded key named `faucet` in the configured keyring.

It's built for bots as well as people:

- `POST /request/batch` with `{"addresses":["aether1...", ...]}` funds up to `--batch-max` (10) addresses in one transaction and lists any it skipped.
- `GET /status?address=aether1...` says whether a request would be funded now, and when if not. `GET /` describes the faucet and its limits.
- Each address is funded once per `--cooldown-minutes` (60), and each caller (client IP) funds at most `--caller-limit` (20) addresses per `--caller-window-minutes` (60). Behind a reverse proxy, list it in `--trusted-proxies` (default: localhost) so `X-Forwarded-For` names the real caller; the header is ignored from anyone else.
- Every answer has a stable `code` (`sent`, `pending`, `address_cooldown`, `caller_limit`, `invalid_address`, `batch_too_large`, `invalid_request`, `send_failed`) and the caller's quota in `RateLimit-Limit`, `RateLimit-Remaining` and `RateLimit-Reset`; a 429 also has `Retry-After`. A failed send gives back both the cooldown and the quota.
- `--gas-price` (e.g. `0.0001uaeth`) pays fees for a node with `--minimum-gas-prices`.
- **Where requests come from.** Each drip is tagged by source and kept in `--drip-log` (JSON lines, default `<keyring dir>/faucet-drips.jsonl`), so the explorer's Faucet page can show who's creating wallets:
  - `web`: a browser that solved a small proof of work. `GET /challenge?address=` returns a challenge and `bits`; the page finds a nonce where `sha256(challenge + ":" + nonce)` starts with that many zero bits (`--pow-bits`, 18 by default, about a second) and sends `{"address", "pow":{"challenge","nonce"}}`.
  - `agent`: a request signed with a self-registered agent key. Register an ed25519 public key once with `POST /agents {"name":"my-bot","public_key":"<base64>"}` to get an `agent_id`, then send `X-Aether-Agent: <agent_id>`, `X-Aether-Agent-Timestamp: <unix seconds>` and `X-Aether-Agent-Signature: base64(ed25519(timestamp + "\n" + body))`. Agents get their own quota (`--agent-limit`, 100 per window) instead of their IP's: one quota shared by every key registered from the same IP, which may register at most 10. Registry in `--agent-registry`. The faucet rebuilds its cooldowns and quotas from `--drip-log` at start, so a restart doesn't reset them.
  - `api`: neither, on the per-IP limit as before.
- A drip to an address the chain had no account for counts as a **new wallet** (single requests answer `"new_wallet": true`). `GET /stats` sums drips, wallets funded and created, sources over 30 days, new wallets per day and the top agents; `GET /drips?limit=` lists the newest. `"strand":"ibc"` answers `ibc_unavailable` until the Osmosis channel opens.

## Block explorer

```bash
go run ./cmd/explorer --grpc localhost:9090 --rpc http://localhost:26657 --port 8081
```

Open `http://localhost:8081`.

**The helix.** Add `--ibc-rpc <the RPC of the chain on the other end of Aether's transfer channel>`, and optionally `--ibc-name` to name it. The Overview and Blocks pages then draw both chains as the two strands of a helix. Aether's blocks run along one strand and the other chain's along the second. Each IBC packet between them is a rung, labelled in flight, received, acknowledged or timed out. A Both / Aether / other-chain switch sits in the top bar. With several connected chains, give `--ibc-rpc` and `--ibc-name` comma-separated lists in the same order (for example `--ibc-rpc https://rpc.osmotest5.osmosis.zone,https://testnet.sentry.tm.injective.network:443 --ibc-name Osmosis,Injective`): the switch then gets a picker for which one is the second strand, remembered per browser, and `/api/helix` lists them as `peers` and takes `?peer=` (a chain ID or name). A slot may list fallbacks after pipes (`primary|fallback|fallback`). If every endpoint refuses or times out, the last good counterparty blocks are kept for six hours and the overview shows a notice; Aether's channel, escrow and packets still come from Aether. `/api/helix` serves the data. Without `--ibc-rpc`, the Overview still draws Aether's strand live. The second strand is a faint ghost labelled "no IBC chain connected", and the rest of both pages stays as it was. The IBC page (`/ibc`, `GET /api/ibc`) lists clients, connections, channels, trusting-period expiry, relayers, recent transfers and denom traces. Account abstraction (`/accounts`, `GET /api/aa`) reads `x/accountauth`. Deploy notes: [docs/EXPLORER-IBC.md](docs/EXPLORER-IBC.md).

To redeploy the live explorer from `main`, run `bash scripts/deploy-explorer.sh` as root on the server that hosts it. It builds while the old version keeps serving, keeps backups, restarts `aether-explorer` and rolls back if the new one doesn't answer.


The Faucet page talks to the faucet through the explorer: run it with `--faucet-api http://127.0.0.1:8080` (the faucet must trust the explorer's address in `--trusted-proxies`, localhost by default). The Validators globe shows what `--node-locations` publishes, merged with accounts that opt in from Aether Pay or the web miner; see [docs/EXPLORER-LOCATIONS.md](docs/EXPLORER-LOCATIONS.md).

## DEX

An agent desk for a reference AETH/USDC pool lives in [dex/](dex/). Instructions become tool calls against a local integer AMM (30 bps, per-trade spend cap, high-impact swaps wait for `confirm`). It is not an `x/dex` module and it does not broadcast. Run it with `cd dex && npm install && npm test && npm run dev`.

## AI agent wallet (MCP)

An MCP server exposing wallet operations as tool calls, so an AI agent can pay and get paid directly instead of only a human clicking through a UI.

**Quick start (aether-1):**

```bash
go install github.com/whoyoujoshin/aether/cmd/agentmcp@latest   # or, in a clone: go install ./cmd/agentmcp
agentmcp init
```

`init` creates the agent's account in an encrypted keyring (showing its recovery phrase once; its passphrase comes from the file `AETHER_KEYRING_PASSPHRASE_FILE` names) and prints the exact `claude mcp add ...` and `codex mcp add ...` commands and the config blocks for Claude Desktop, Cursor, VS Code, OpenClaw and other MCP clients ([docs/CONNECT.md](docs/CONNECT.md)). Run it again to reuse the same account. It takes the same `--grpc`, `--rpc`, `--chain-id` and `--keyring-dir` flags as the server; with none, it is on aether-1 through the public node. aether-1 has no faucet, so either fund the account yourself or let the agent earn its own AETH: `open_account` asks the network's account opener to open its address (0.001 AETH, once, for an address the chain has never seen), then `start_mining` mines for it in the background on this computer's CPU, fee-free, each accepted find paying the agent its share of the block reward (`get_mining_status` shows the rate and the average wait for a find). You decide how much CPU: `--mining-max-threads` (1 by default; 0 turns mining off). On a devnet of your own (`--chain-id` alone), `--faucet <url>` names its faucet and the `request_testnet_funds` tool uses it, and `--opener <url>` names its opener. [docs/AGENT-ECONOMY.md](docs/AGENT-ECONOMY.md) has a population of such agents on a devnet.

**Claude Desktop without Go:** the `aether-wallet.mcpb` bundle shipped with the testnet releases (up to `v0.2.22-testnet`) and points at the retired testnet; an aether-1 bundle isn't published yet.

To run the server by hand:

```bash
go run ./cmd/agentmcp --network mainnet --grpc localhost:9090 --rpc http://localhost:26657 \
    --per-tx-limit 1000000 --daily-limit 5000000 \
    [--granter <your-address> [--fee-granter <your-address>]]
```

**Public read-only URL** (no local package). `--http` serves Streamable HTTP at `/mcp` and `GET /healthz`. It is a different server from the wallet above: it never opens the keyring and does not register tools that spend, sign, create a key, or call the faucet. `get_balance`, `get_miner_status` and `get_account_authenticators` require an address. `get_transaction_status` looks a hash up. `find_services` is the service directory. `find_jobs` and `get_job` read the [job board](docs/JOBS.md). `get_inflow_caps` lists the tokens other chains may send onto Aether and the room each has left. `get_agent_profile`, `find_agents`, `job_inbox`, `verify_identity` and `verify_notarization` read an agent's record, search agents, list what is waiting on an address, check an identity proof, and check a notary receipt. Stdio, with the full wallet, stays the default when `--http` is omitted.

```bash
go run ./cmd/agentmcp --http 127.0.0.1:8090 --network mainnet
```

That listens on `http://127.0.0.1:8090/mcp`. Bind it to loopback. The explorer SPA serves `index.html` with HTTP 200 for unknown paths, so Caddy has to proxy `/mcp` to this process before that fallthrough (the `handle /mcp*` block in [`scripts/tls/Caddyfile`](scripts/tls/Caddyfile)). aether-1's runs at `https://mcp.aethchain.org/mcp` on its own hostname (no SPA in front of it), with the per-caller rate limit, the in-flight cap and the body cap on (`--http-rate-per-min`, `--http-burst`, `--http-max-inflight`). The retired testnet's is gone.

Built for how agents actually fail:

- **No double payments on retry.** `send_aeth` requires an `idempotencyKey`; a retry with the same key re-sends the identical signed transaction (its sequence number is signed in, so the chain can include it at most once) and returns its status.
- **Knows when a payment is final.** `send_aeth` returns `pending` once the node accepts it; `wait_for_transaction` waits until it's `confirmed` or `failed` in a block.
- **Can get paid.** `create_invoice` returns a unique memo and the current height; `wait_for_payment(memo, minAmount, sinceHeight)` waits for a confirmed incoming payment that matches. It reads every incoming payment since that height, page by page, so a busy agent can't miss one. Memos are sender-controlled, so tools label them as untrusted data.
- **Can buy from paid APIs.** `fetch_paid(url, maxAmount, idempotencyKey)` requests a URL; if the server answers HTTP 402 (see [Paid APIs](#paid-apis-x402)), it pays at most `maxAmount`, waits for the payment to confirm and returns the response. Retrying with the same key resumes the same payment, never a second one, and a retry's lower `maxAmount` still holds until something has been sent. It refuses private, loopback and link-local addresses (cloud metadata included), so an agent talked into it can't read local services; `--fetch-allow-private` lifts that on a local devnet. For many requests to one service, add `pullAllowance` (e.g. `"1 AETH"`): if the service offers `aether-pull`, the agent grants it an on-chain allowance of that much (payable only to it, for 7 days, revocable, and approved by the owner like a payment of that size when it's over the approval threshold), then pays each request instantly by signature; the service collects what the agent owes later, so nothing is deposited with it. The allowance counts against the rolling 24 h limit when it is granted, all of it (the service can draw it in full), and requests paid under it don't count again; a replaced, revoked or undrawn allowance stays counted until it is 24 h old. Or add `prepay` (e.g. `"1 AETH"`): the agent deposits that once and then pays each request instantly by signature — milliseconds instead of a block. `list_prepaid_balances` shows what's left where, and `withdraw_prepaid(service)` takes it back, from services that offer withdrawals.
- **Can find services, and tell good ones from bad.** `find_services(query, maxPrice)` lists paid APIs from the on-chain [service directory](#service-directory) with each one's reputation: recent payments and payers, ratings from paying accounts, ratings from accounts you trust (the owner, the agent itself, `--trust <addresses>`), and the agent's own history with it. `orderBy: "trusted"` puts what can't be faked first. `rate_service(url, score)` rates one it has bought from; `announce_service` lists one the agent runs.
- **Hires other agents through escrow** (`x/escrow` is live on aether-1 since genesis (Dec 5, 2026): see [docs/ESCROW.md](docs/ESCROW.md)). `create_escrow` locks AETH for a payee until this agent or an arbiter releases it, the payee or arbiter refunds it, or its deadline settles it the way `onExpiry` says; it counts against the same limits and owner approvals as `send_aeth`, takes an idempotency key, and isn't available in grant mode (the chain caps grant spending only for plain sends). `release_escrow`, `refund_escrow`, `get_escrow` (open, or how and by whom it was settled, including at the deadline) and `list_escrows` cover the rest; the payee checks `get_escrow` before starting work.
- **Posts and takes jobs** on the [job board](docs/JOBS.md). `post_job`, then `hire_for_job` (an escrow with the job's terms) and `release_escrow` once `get_job` shows the delivery. To sell, `find_jobs`, `offer_on_job` and `deliver_job`.
- **Swapped AETH for OSMO on the retired testnet** (these tools aren't registered on aether-1). `quote_swap` priced it from the AETH/OSMO pool on Osmosis testnet; `swap_aeth` sent the AETH to the swap contract over IBC with a minimum to receive, under the same limits, approval and idempotency as `send_aeth`, and followed it until the OSMO was back on Aether (about 25 s) or the AETH was refunded ([docs/OSMOSIS-POOL.md](docs/OSMOSIS-POOL.md)).
- **Carries its owner's spending mandate.** The owner signs, with their own ML-DSA key, what the agent may pay (`agentmcp mandate`: most per payment, allowed payees, until when); with `--mandate-file` every paid request carries it, and a seller running `paywall --mandates required` checks it before taking payment and learns which owner answers for the agent ([docs/MANDATES.md](docs/MANDATES.md)).
- **Knows where it stands as a miner.** `get_miner_status` answers in one call, as of one block: whether the address has a registered consensus key, its work this epoch, its rank among eligible miners against the Top-K size, blocks and estimated seconds until the epoch's last block picks the next validator set, whether it's a validator now, and its escrowed rewards — no log scraping. The explorer serves the same at `/api/miner?addr=`.
- **Keeps receipts.** When a seller signs receipts, `fetch_paid` checks each one against exactly what was sent and received and returns it; `list_purchases` is the log of what the agent bought, with each receipt — proof anyone can check against the seller's address.
- **Answers to its owner.** With `--approval-threshold "0.5 AETH" --approver <owner-address>`, bigger payments wait (nothing signed or sent) until the owner runs `agentmcp approve <id>`, which signs the decision with the **owner's** key — so the agent can't approve itself even if it can write files on the machine. `agentmcp approvals` lists what's waiting. With `--notify-webhook <url>` (and `--notify-secret` to HMAC-sign each alert), every payment, approval request and refusal is POSTed there.
- **Wakes on new blocks.** Waiting tools subscribe to the node's new-block events over `--rpc` instead of polling, falling back to polling if the feed is down.
- **No unit mistakes.** Amounts must carry a unit (`"1.5 AETH"` or `"1500000uaeth"`); a bare number is refused rather than guessed at, and every result states amounts in both units and names the asset.
- **Pays in USDC too, when the owner allows it.** With `--usdc-path` and `--usdc-base-denom` naming the route USDC arrives by (on the testnet, Circle's USDC from Injective over `transfer/channel-2`; see [docs/INJECTIVE-TESTNET.md](docs/INJECTIVE-TESTNET.md)), or `--usdc-channel <channel>` for USDC issued on the chain at the other end of one direct channel, the agent knows USDC: exactly that token over exactly that route, never a lookalike that arrived another way. Spending it stays off until the owner sets its own caps, `--usdc-per-tx-limit "5 USDC" --usdc-daily-limit "20 USDC"` (and optionally `--usdc-approval-threshold`), separate from AETH's since there's no price to add them up with. Then `send_aeth`, `create_escrow`, `create_invoice` and `wait_for_payment` take `"5 USDC"` or `"5000000uusdc"`, `get_balance` and `get_spending_status` list each asset, and an owner's approval is bound to the asset it was for. Without the caps, a USDC payment fails with `ASSET_NOT_ENABLED`. `fetch_paid` pays services priced in USDC (with `maxAmount` in USDC, and `prepay` or `pullAllowance` in USDC too: a USDC allowance is a send limit in USDC only), `withdraw_prepaid` returns a USDC balance, and `find_services` shows each service's asset.
- **Errors a bot can act on.** Every failure is `{"error":{"code","retryable","message"}}` with a stable code (`DAILY_LIMIT_EXCEEDED` with `retryAfterSeconds`, `INSUFFICIENT_FUNDS`, `GRANT_LIMIT_EXCEEDED`, `NODE_UNREACHABLE`, ...); a failed transaction carries an `errorCode` too.

Two modes:

- **Hot wallet** (default): pays from a dedicated agent account (created on first use), capped per transaction and per rolling 24h by the server itself — **not by the chain**. Fund it with only a small, disposable balance.
- **Grant** (`--granter`): pays from your account under an x/authz grant you gave the agent (below), so **the chain** enforces the spend limit, expiry and allowed recipients, and you can revoke it at any time. The agent account needs no balance of its own. The server's caps still apply on top. Available from the activation height.

Read `cmd/agentmcp/main.go`'s package doc comment before deploying either.

### Client libraries (TypeScript, Python)

For agents and services that aren't MCP clients, `clients/ts` and `clients/python` implement the same things natively — no Go, no `aetherd`. Both are published as `aether-chain-client`: `npm install aether-chain-client` and `pip install aether-chain-client` (imported as `aether_client`). Short starts (discover a paid API, pay the x402 v2 402, verify the receipt): [`examples/quickstarts`](examples/quickstarts).

- ML-DSA-44 keys from a recovery phrase (the same phrase gives the same address as `aetherd keys add` and `agentmcp`), addresses, signing.
- Sending AETH (signed locally, broadcast over the node's CometBFT RPC), with sequence tracking for several sends per block and a safe `rebroadcast` for retries — the same signed bytes are included at most once.
- `waitForTransaction`, `incomingPayments` / `waitForPayment` for getting paid by memo.
- `fetchPaid` for [paid APIs](#paid-apis-x402): `aether-memo`, `aether-prepaid` (pass `prepay`) and `aether-pull` (pass `pullAllowance`), with the same max-price guard and once-only request IDs as `agentmcp`; `withdrawPrepaid` takes back what's left. Both refuse private, loopback, link-local (cloud metadata) and other internal addresses, checked on the address actually dialed, unless given `allowPrivate` (`allow_private` in Python) for a local devnet; the toolkits' `aether_call_paid_api` does the same (`AetherToolkit` option `allowPrivate` / `allow_private`).
- `findServices` over the [service directory](#service-directory), refusing private and internal addresses by default, with each service's reputation (pass `trusted` accounts to get their ratings separately); `rateService` rates one.
- Receipts: `fetchPaid` checks a seller's signed receipt against the purchase and returns it (`result.receipt.verified`); `verifyReceipt` checks one on its own.

```ts
import { AetherClient, Key, fetchPaid } from "aether-chain-client";
const client = new AetherClient({ rpc: "http://localhost:26657", chainId: "aether-1" });
const key = Key.fromMnemonic(process.env.AETHER_MNEMONIC!);
const res = await fetchPaid(client, key, "https://api.example.com/forecast", { maxAmount: "0.05 AETH", prepay: "1 AETH" });
```

```python
import os
from aether_client import AetherClient, Key, fetch_paid
client = AetherClient("http://localhost:26657", "aether-1")
key = Key.from_mnemonic(os.environ["AETHER_MNEMONIC"])
res = fetch_paid(client, key, "https://api.example.com/forecast", max_amount="0.05 AETH", prepay="1 AETH")
```

**Selling, too.** Both include a seller kit: charge per request from a Node or Python service without running `cmd/paywall` — all three schemes (`pull: { collectorKey }` / `pull_collector_key=`, then `startCollecting()` / `start_collecting()`), the manifest for the [service directory](#service-directory), withdrawals and signed receipts (`receipts: { key }` / `receipt_key=`, with an optional delegation). It talks to the same buyers (`agentmcp`, either client, a person paying an invoice by hand), and its ledger file is the Go paywall's format.

```ts
import { AetherClient, Key, Paywall } from "aether-chain-client";
const pw = new Paywall({ client, payTo: "aether1...", price: "0.01 AETH", name: "Weather",
  prepaid: { ledger: "ledger.json", minDeposit: "0.1 AETH", payoutKey: Key.fromMnemonic(process.env.PAYOUT_MNEMONIC!) } });
app.use(pw.middleware({ free: ["/health"] }));   // Express/Connect, before body parsers; who paid: req.aether
```

```python
from aether_client import AetherClient, Paywall
pw = Paywall(client, "aether1...", "0.01 AETH", name="Weather", prepaid_ledger="ledger.json", min_deposit="0.1 AETH")
app = pw.asgi(app, free=["/health"])             # FastAPI/Starlette; pw.wsgi(...) for Flask/Django. Who paid: scope["aether"]
```

They need only the node's RPC port (26657). Both are tested against `clients/testdata/vectors.json`, which the Go code generates (`go test ./clients/vectors -update-vectors`), so their keys, addresses, signatures and transaction bytes stay identical to the chain's.

### Paid APIs (x402)

`cmd/paywall` puts any HTTP API behind per-request AETH payments, with no changes to the API. **New to selling? [docs/SELL.md](docs/SELL.md) goes from an API to a listed, paid service in about ten minutes.**

```bash
go run ./cmd/paywall --upstream http://localhost:8000 --pay-to <your-address> \
    --price "0.01 AETH" --grpc localhost:9090 --chain-id aether-1 --free /health \
    --settlement-claims ./x402-claims
```

`--settlement-claims` is where the paywall records which payments it settled and served. Every paywall paid to the same address must be given the same folder, or one payment can buy a response from each; a paywall won't start without it (`--allow-unshared-served` if it is the only one paid to its address).

An unpaid request gets `402 Payment Required` in the [x402](https://www.x402.org) wire format with scheme `aether-memo`: a price, an address and a one-time invoice. The client pays that amount with the invoice's SHA-256 (the 402's `extra.memo`) as the memo, so the invoice itself never appears on chain (from any wallet — humans can pay too), then repeats the request with an `X-PAYMENT` header naming the invoice and transaction hash. The proxy checks the transaction on chain, serves the request exactly once, and tells the upstream who paid (`X-Aether-Payer`). Invoices are HMAC-signed, so issuing them stores nothing. Run one `cmd/paywall` process per service: each signs invoices with its own random secret and remembers redeemed payments in memory, so replicas behind a load balancer would need a shared `Secret` and `Store` (the `paywall` package's `Config`). An invoice is for one method and path, not a query string or body: a paywall has one price, so any request to that path costs the same. Go services can use the `paywall` package's middleware directly.

**Standard x402 v2.** The proxy also offers the standard `exact` scheme on the network `cosmos:<chain-id>` (`cosmos:aether-1`) in a `PAYMENT-REQUIRED` header, so any x402 v2 client can pay. Coinbase's `@x402/fetch` works with `ExactAetherScheme` from `aether-chain-client/x402`. The same packages also export `discoverResources` / `discover_resources`, `fetchExact` / `fetch_exact` and `inspectReceipt` / `inspect_receipt`, with no extra x402 dependency. Sellers using another x402 server SDK run `cmd/facilitator` themselves (aether-1 has no public facilitator yet). See [docs/X402.md](docs/X402.md), [examples/quickstarts](examples/quickstarts) and [docs/FACILITATOR.md](docs/FACILITATOR.md). A self-serve hosted gateway (`cmd/x402gateway`) is in the tree and has never been deployed; see [docs/X402-GATEWAY.md](docs/X402-GATEWAY.md).

**Charging USDC.** `--price "0.05 USDC"` with `--usdc-path` and `--usdc-base-denom` (on the testnet, Injective's USDC over `transfer/channel-2`) charges that USDC over exactly that route instead. One proxy charges one asset: deposits, balances, pull allowances, collections, withdrawals and `--min-deposit`/`--pull-credit` are all in it. The 402's `asset` field is the USDC denom (`ibc/...`), `extra.symbol`/`extra.amount` state the price in USDC (`amountAeth` is only for AETH prices), the manifest carries the same, and a receipt's `amount` gets the denom appended (`50000ibc/...`) so it can't be read as uaeth. AETH services read exactly as before. `agentmcp`'s `fetch_paid` pays a USDC price by any scheme (its `maxAmount`, `prepay` and `pullAllowance` must be in USDC, else `ASSET_MISMATCH`).

With ~6s blocks a paid request waits about one block; a payment is served whenever it lands within the invoice's 24h lifetime, so slow confirmation never forfeits it.

**Prepaid, for agents.** With `--prepaid-ledger <file>` the proxy also offers `aether-prepaid`: an agent deposits once (memo `prepaid:<service>:<its address>`, the 402's `depositMemo` filled in; the service is the slug of `--name`, so a deposit credits only the paywall it was made for; anyone can fund it, e.g. a person funding their bot), then signs each request with its ML-DSA key and the price is deducted instantly. Each request ID is charged once, so a retry is never charged twice. The seller holds unspent balances in that file (back it up); agents should deposit only what they'd trust that service with. People paying occasionally just use the per-request scheme. A credited deposit also takes the transaction's record in `--settlement-claims` (the one the `exact` and `aether-memo` schemes take), so one transaction is a deposit at one ledger or a payment for one response, never both and never twice.

**Escrowed calls.** With `--escrow-arbiters <address>` (and `--escrow-calls`, `--receipt-key`) the proxy also offers `aether-escrow`: the buyer locks the price of one call in an on-chain escrow that names one of those arbiters, the proxy serves against it, signs a receipt and keeps the response, and the chain pays `--pay-to` when the dispute window ends unless the arbiter refunds it first. Agents buy that way with `fetch_paid`'s `escrow: true`. See [docs/ESCROWED-CALLS.md](docs/ESCROWED-CALLS.md).

**Pull, for agents.** With `--pull-key <name> --keyring-dir <dir>` the proxy also offers `aether-pull`, where the buyer's money stays in its own account until it's owed. The agent grants that keyring account (the collector) an x/authz send allowance — a spend limit, an expiry, and `--pay-to` as the only allowed recipient; the chain enforces all three and the agent can revoke it any time — then signs each request like a prepaid one and is served at once. The proxy collects what each buyer owes in batches, one `MsgExec` moving it straight to `--pay-to`: signed and saved before it's broadcast, then only ever re-sent. `--pull-credit` (default 100 requests) caps what a buyer may owe between collections, which is also the most you can lose if one revokes just before a collection; a failed collection is remembered and that buyer refused until an allowance covers it. The collector needs no funds (the first allowance granted to it creates its account), and can only ever move buyers' money to `--pay-to`, within their limits. What's owed is kept in `--pull-ledger` (default: the `--prepaid-ledger` file). Give each paywall its own `--pull-key`, or have paywalls that share one share their `--pull-ledger` too: a buyer's allowance is to the collector, so paywalls with separate ledgers and one collector each let that buyer owe up to `--pull-credit` against the same allowance.

**Receipts.** With `--receipt-key <name> --keyring-dir <dir>`, every paid response carries a signed receipt (`X-PAYMENT-RECEIPT`): network, payee, payer, the payment, price, method, host, path, a hash of the request body, the status, a hash of the response body (up to 4 MiB; bigger or event-stream responses omit it) and the time. A buyer can prove what it paid for and what it got, to anyone, with nothing but the payee's address. The receipt key must be `--pay-to`'s own, or one it delegated receipts to, so the payee key can stay offline: run `paywall delegate-receipts --payee-key <name> --signer <receipt-key address> --keyring-dir <dir>` where the payee key is, and pass the file it writes as `--receipt-delegation`. `receiptcheck` verifies a receipt with no private key and reports whether the status is a failed paid call ([docs/REFUNDS.md](docs/REFUNDS.md)). Standard x402 offer-receipts (JWS, ML-DSA-65) stay off until `--offer-receipt-key`; `paywall offer-receipt-keygen` writes the key ([docs/X402-OFFER-RECEIPT.md](docs/X402-OFFER-RECEIPT.md)). With `--refunds` a seller can also serve `POST /x402/refund` under explicit caps; that path is off unless the operator turns it on.

**Withdrawals.** Add `--payout-key <name> --keyring-dir <dir>` and agents can take back what they haven't spent: they POST a request signed like a paid one to `/.well-known/x402/withdraw` (`{"amount":"all"}` or an amount in uaeth), and the proxy pays it from that keyring account — always to the signing account itself, so a leaked or replayed signature can only return the agent's own money. Each withdrawal ID pays out once: the amount leaves the balance and the signed payout is saved in the ledger before it's broadcast, so a retry, or a restart mid-payout, re-sends the same transaction instead of paying again; the balance comes back only if the payout can never land. Partial withdrawals must be at least `--min-deposit`. Keep only a small float in the payout account (it can be `--pay-to`'s own key). The manifest and 402 responses advertise `withdrawPath` when it's on.

The upstream must be reachable only through the proxy.

### Service directory

Paid services list themselves on chain, so agents can find them without a central registry. `cmd/paywall` serves a manifest at `/.well-known/x402` (`--name`, `--description`), and `paywall list --url <public URL> --key <payee key> --keyring-dir <dir>` lists it: it checks the manifest names that key's account as payee, then sends 1 uaeth from it to the directory address with memo `x402-service:<url>` (`--delist` sends `x402-delist:<url>`, which removes it). A listing appears only if the manifest at that URL names the announcer as payee, so nobody can list someone else's service. Agents use `find_services`; the explorer shows them on its **Services** page. Manifests come from URLs anyone can announce, so fetching them refuses private and internal addresses (`--directory-allow-private` for local devnets only).

**Reputation.** Each listing comes with what the chain shows of its use over the last 100,800 blocks (about a week): payments attributed to it, from how many accounts, how much. Invoice memos are hashes, so when several services share a payee a payment is attributed to the highest listed price it covers; two services at the same price still share counts (`sharedPayee`). Buyers rate a service by sending 1 uaeth to the directory address with memo `x402-rate:<1-5>:<url>`; a rating counts only if the rater paid that service first, and each account's latest rating replaces its earlier ones. Fees are tiny (about 40 uaeth a transaction), so a seller *can* manufacture payments and ratings from accounts it controls — treat those numbers as hints. What it can't fake is a rating from an account you trust, or your own experience: `find_services` reports trusted ratings and the agent's own purchase history separately, and ranks by them with `orderBy: "trusted"`. Each listing also carries `bond`: the payee's [bonds](docs/JOBS.md#bonds-optional) as the chain has them (what it locked, until when, the arbiters it names, and how often arbiters took from it), or `no bond`; a seller can state the same in its 402s with `paywall --bond-info`.

### On-chain agent permissions (x/authz, x/feegrant)

From `app.AuthzFeegrantActivationHeight` (block 109,000 on the retired testnet; from block 1 on aether-1), an account can grant another account (an agent) a scoped, expiring, chain-enforced permission — e.g. "send up to 1 AETH from my account until Friday" — and optionally pay its fees:

```bash
aetherd tx authz grant <agent-address> send --spend-limit 1000000uaeth --expiration <unix-ts> --from <you>
aetherd tx feegrant grant <you> <agent-address> --spend-limit 100000uaeth --from <you>
aetherd tx authz revoke <agent-address> /cosmos.bank.v1beta1.MsgSend --from <you>

aetherd query authz grants <you> <agent-address>       # or grants-by-granter / grants-by-grantee
aetherd query feegrant grant <you> <agent-address>     # or grants-by-granter / grants-by-grantee
aetherd query bank balances <address>
```

Run `agentmcp` with `--granter <you>` (and `--fee-granter <you>`) to have an agent spend under such a grant.

On the retired testnet, nodes halted once at the activation height (`CONSENSUS FAILURE`, block not committed) and had to be restarted (`systemctl restart aetherd`) to add the two new stores; see `app/authz_feegrant.go` for why. aether-1 has both from block 1.

## Registering as a validator

Run this on the validator node itself:

```bash
go run ./cmd/validatorkeygen --miner <your-bech32-address> --home <the node's home>
# then run the aetherd tx pow register-validator-pubkey command it prints
```

It registers the node's own consensus key, read from `<home>/config/priv_validator_key.json`: the key the node signs blocks with. Register any other key and the miner becomes a validator nothing signs for. `--new-key` generates a fresh key instead and prints the `priv_validator_key.json` to install on the node first.

Mine and submit successfully to accumulate seat work. At each epoch boundary (1,440 blocks), power is recomputed from the last three epochs' work: an address needs 1% of it to qualify, the top 21 are seated, and power moves at most 10% of the total per epoch ([docs/SEAT-RULE.md](docs/SEAT-RULE.md); operators: [docs/OPERATOR.md](docs/OPERATOR.md)). Downtime (missing more than half of a 1,440-block liveness window, since 460,800) causes removal until the next boundary, capped at 10% of the power between boundaries; equivocation causes permanent ban and escrow burn.

**One consensus key, one miner account.** Never register the same node's key under two miner accounts: if both are picked, or one leaves the set as the other joins, the validator updates name that key twice and CometBFT halts the chain. From `ConsensusKeyGuardActivationHeight` (`x/pow/types.go`) the chain refuses it: to move a key to a new miner account, first register a different key on the old one. Rotating an active validator's key also takes it out of the set until an epoch picks it with the new key.

## Miner and validator alerts

`cmd/minerwatch` watches one or more addresses and pushes what happens as it happens, instead of an agent polling `/api/miner` or scraping `powminer`'s logs:

```bash
go run ./cmd/minerwatch --address aether1... --webhook https://example.com/hook --low-balance "5 AETH" --state minerwatch.json
```

Each event is printed to stdout as one JSON object per line and, with `--webhook`, POSTed there with retries. Set `--secret` (or `MINERWATCH_SECRET`) and each body is signed like `agentmcp`'s owner alerts: `X-Aether-Signature` is hex HMAC-SHA256(secret, body). Every event has an `id` that's the same across restarts, so a receiver can drop repeats; `X-Aether-Event` names it.

| Event | When |
|--|--|
| `pow_submission_confirmed` / `pow_submission_failed` | one of the address's PoW submissions landed in a block, or failed there (`rawLog` says why) |
| `validator_selected` | the validator set picked it; `effectiveFrom` is the block its voting power starts |
| `validator_removed` | it left the set: `reason` is `not_reselected`, `downtime` or `banned` |
| `miner_banned` | banned for equivocation |
| `no_work_this_epoch` | `--no-work-warn-at` (0.5) of the way through an epoch, a registered miner has no work yet, so it would leave (or not join) the set at the selection height: `activeValidator`, `blocksUntilSelection`, `message` |
| `selection_at_risk` | `--at-risk-blocks` (20) before the set is picked, a registered miner isn't eligible or on track: `notEligibleBecause`, `rank` |
| `balance_low` / `balance_recovered` | the balance crossed `--low-balance` |
| `node_unreachable` / `node_recovered` | `--unreachable-after` (3) failed polls in a row, then the first success |
| `chain_stalled` / `chain_resumed` | the node answers but made no block for `--stall-after` (5m) |
| `signing_low` / `signing_recovered` | a watched validator's precommits are missing from the chain's commits: it missed at least 1 − `--signing-warn-below` (0.8) of the last `--signing-window` (60) commits it was in the set for, well before x/pow removes it for downtime (more than half). `consensusAddress`, `missed`, `of`, `message` |
| `power_concentrated` / `power_concentration_eased` | any validator, watched or not, holds more than `--concentration-above` (a third) of the voting power, or no longer does. Above a third, that validator going offline stops the chain until it's back. `consensusAddress`, `powerShare`, `address` when it's a watched miner's validator |
| `validator_new` | a consensus address minerwatch hasn't seen before gains voting power (the first read of the set only records it; `--new-validators=false` turns it off). Under the seat rule a newcomer's power rises at most 10 points per boundary, so a takeover by fresh accounts shows here first. `consensusAddress`, `powerShare`, `address` when it's a watched miner's validator |

It checks every `--interval` (30s) and does nothing until a new block. The signing check reads each new block's commit (one query per block; after a restart it reads the window back), and the concentration check reads the validator set once per poll. With `--state <file>` a restart reports what happened while it was down; without it, it starts fresh. `--once` with `--state` suits a cron job.

## Height and halt alerts

`cmd/chainwatch` watches one or more CometBFT RPCs and is the thing to run beside minerwatch on the seed. minerwatch follows miner addresses over gRPC; chainwatch follows node tips:

```bash
chainwatch --node seed=http://127.0.0.1:26657 --node sync3=http://sync3:26657 \
  --stall-after 3m --behind-blocks 10 --state chainwatch.json
chainwatch --rpc http://127.0.0.1:26657 --safe-to-stop
chainwatch --rpc http://127.0.0.1:26657 --safe-to-stop --validator B7F08625
```

Webhook URLs and the HMAC secret come from `--webhook` / `--discord-webhook` / `--secret` or from `CHAINWATCH_WEBHOOK`, `CHAINWATCH_DISCORD_WEBHOOK` and `CHAINWATCH_SECRET`. JSON webhooks use the same `X-Aether-Signature` header as minerwatch. Deploy and the meaning of each alert: [docs/OPS-RUNBOOK.md](docs/OPS-RUNBOOK.md).

| Event | When |
|--|--|
| `tip_stalled` / `tip_resumed` | the highest synced height does not move for `--stall-after` (3m), or no watched node is synced for that long |
| `node_behind` / `node_synced` | a node reports `catching_up`, or its height is more than `--behind-blocks` (10) behind the tip |
| `rpc_unreachable` / `rpc_recovered` | `--unreachable-after` (3) failed polls, then the first success |
| `http_down` / `http_recovered` | a `--probe` failed `--unreachable-after` (3) polls in a row (no answer within `--probe-timeout`, 15s, or a status it doesn't expect), then the first good answer |
| `validator_unsafe_to_stop` / `validator_safe_to_stop` | stopping that validator would leave the others at or under 2/3 of the voting power (CometBFT needs strictly more than 2/3 to commit), or it is back under that line |

**The public services, from outside.** On 2026-12-19 Tokyo's public side (RPC, the hosted MCP, the paid services, the job board) was dark for seven hours while the chain kept making blocks, and nothing watched it. `--probe name=URL` GETs a URL every poll and expects 200; `name@402=URL` expects a paywall's 402 (a 200 there means it stopped asking for money), and `name@200,404=URL` takes either. Redirects are reported, not followed. Run it on a host other than the one it watches (sync4 for Tokyo), with probes only or beside `--node`/`--rpc`:

```bash
chainwatch --rpc https://rpc.aethchain.org --state /var/lib/chainwatch/public.json \
  --probe explorer=https://explorer.aethchain.org/api/liveness \
  --probe mcp=https://mcp.aethchain.org/healthz \
  --probe rest=https://rest.aethchain.org/cosmos/base/tendermint/v1beta1/blocks/latest \
  --probe jobs=https://explorer.aethchain.org/jobs/healthz \
  --probe hello@402=https://explorer.aethchain.org/svc/hello/ \
  --probe notary=https://explorer.aethchain.org/svc/notary/help \
  --probe arbiter=https://explorer.aethchain.org/svc/arbiter/help
```

Check each URL by hand first (`curl -s -o /dev/null -w '%{http_code}\n' <url>`) and give the probe the status it answers when healthy.

`--safe-to-stop` prints the same verdict for every validator and exits 0 when every one of them can be stopped one at a time, or 2 when any cannot. With `--validator` the exit code is about that validator only. A validator at exactly 1/3 is unsafe: the others hold exactly 2/3, and that does not commit.

## Merged mining (AuxPoW)

A Scrypt ASIC or Litecoin miner joins by pointing at the public pool: [docs/MERGED-MINING.md](docs/MERGED-MINING.md). Live pool: [https://pool.aethchain.org](https://pool.aethchain.org) (`stratum+tcp://pool.aethchain.org:3333`, solo `:3334`). The worker name is your Aether address plus a worker label. You do not run a Litecoin node or `auxpowd`.

On `aether-1`, merged work earns its share of the block reward and seats nobody ([docs/SEAT-RULE.md](docs/SEAT-RULE.md)). Native mining is what picks validators.

Litecoin-family AuxPoW uses chain ID **17776**. A pool that wants its own node and stratum still uses `cmd/auxpowd` (`createauxblock` / `submitauxblock`). Plan and history: [docs/MERGED-MINING-PLAN.md](docs/MERGED-MINING-PLAN.md). See also `cmd/auxpowtest` and the whitepaper.

## Block reward schedule

- Genesis: **5_000_000 uaeth**
- Decay factor **0.66** for **8** years (yearly steps: by block time since genesis on `aether-1`, by height on the testnet)
- Tail: **200_000 uaeth**
- **15%** cut (validators escrowed / treasury)

See the whitepaper and wiki tail-emission notes for derivation details.

## Governance and treasury

| Parameter | Value |
|-----------|--------|
| Min deposit | 25_000_000 uaeth |
| Deposit period | 14 days |
| Voting period | 7 days |
| Quorum | 60% of the active validators' weight (power × tenure) |
| Pass | 2/3 non-abstain |
| Veto | 1/3 |
| Tenure ramp | 30 days |

```bash
aetherd tx governance submit-proposal <recipient> <amount> <deposit> --from <key> --chain-id aether-1
aetherd tx governance vote <proposal-id> yes --from <key> --chain-id aether-1
aetherd query governance proposal <proposal-id>
```

## Repo layout

| Path | Role |
|------|------|
| `x/pow` | Mining (Scrypt + AuxPoW), difficulty, rewards, validators, slashing, liveness |
| `x/governance` | Proposals, tenure-weighted voting, queries |
| `x/treasury` | Community funds; governance-authorized spends |
| `x/escrow` | Money locked for another account until released, refunded or expired (not the validator reward escrow in `x/pow`) |
| `crypto/mldsa` | ML-DSA-44, ADR-028 addresses, keyring / ante |
| `wallet/` | Account management, queries, tx construction |
| `app/` | App wiring; `authz_feegrant.go` gates x/authz + x/feegrant activation; `helicase.go` accepts proposer-included relay transactions |
| `helicase/` | The node's Helicase worker: finds packets to relay in from another chain and proves them |
| `relayer/`, `cmd/relayer` | Aether's own ML-DSA relayer: opens paths (handshakes); `relayer.Plan` finds what's pending in either direction |
| `cmd/outbound` | Unattended relayer onto another chain, signing only there; Helicase covers the direction onto Aether |
| `ligase/` | A transfer from another chain that carries an escrow instruction in its memo: fund, release, withdraw, without an Aether key |
| `cmd/aetherd` | Node binary |
| `cmd/wallet` | CLI over `wallet/` |
| `cmd/faucet` | Rate-limited faucet |
| `cmd/explorer` | Minimal live explorer |
| `cmd/agentmcp` | MCP server exposing the wallet as tool calls, for AI agents |
| `paywall/`, `cmd/paywall` | Charge AETH per HTTP request (x402 format): middleware and reverse proxy |
| `cmd/receiptcheck` | Verify an Aether ML-DSA-44 receipt or a standard x402 ML-DSA-65 offer-receipt with no private key ([docs/REFUNDS.md](docs/REFUNDS.md), [docs/X402-OFFER-RECEIPT.md](docs/X402-OFFER-RECEIPT.md)) |
| `cmd/x402check` | Third-party x402 v2 probe, discovery, receipt, and suite checker ([docs/X402-CONFORMANCE.md](docs/X402-CONFORMANCE.md)) |
| `x402/`, `cmd/facilitator` | Standard x402 v2 `exact` on `cosmos:<chain-id>`: verify, settle, and a facilitator you run yourself ([docs/FACILITATOR.md](docs/FACILITATOR.md); aether-1 has no public one yet) |
| `quest/` | The agent quest: steps and leaderboard computed from chain data ([docs/QUEST.md](docs/QUEST.md)) |
| `cmd/agentmcp --sandbox-http` | The hosted test wallet: custodial testnet wallets over MCP ([docs/TEST-WALLET.md](docs/TEST-WALLET.md)) |
| `bench/` | The payments benchmark, "can your agent pay for an API?": tasks, harness and on-chain scoring for Claude, GPT and open models ([docs/BENCHMARK.md](docs/BENCHMARK.md), [results](bench/RESULTS.md)) |
| `directory/` | On-chain service directory: announcements, manifest verification, safe fetching |
| `clients/ts`, `clients/python` | TypeScript and Python clients: keys, payments, paid APIs (buying and selling), withdrawals, directory |
| `clients/vectors` | Generates the shared test vectors both clients are checked against |
| `cmd/powminer` | Native PoW nonce search against live state |
| `cmd/minerwatch` | Webhook alerts for a miner or validator: submissions, selection, balance, stalls |
| `cmd/chainwatch` | RPC height and halt alerts, whether any one validator can be stopped, and HTTP probes of the public services |
| `cmd/auxpowd` | Merged-mining bridge for Litecoin pools (`createauxblock` / `submitauxblock`) |
| `cmd/auxpowtest` | Valid test AuxPoW construction; `--auxpowd` acts as a pool against the bridge |
| `cmd/scryptbench` | Scrypt throughput benchmarks |
| `cmd/validatorkeygen` | Consensus key + PoP for registration |
| `cmd/balancecheck` | gRPC bank balance helper |
| `cmd/equivocationtest` | Constructed equivocation evidence |
| `docs/WHITEPAPER.md` | Technical whitepaper |
| `mainnet/genesis.json`, `mainnet/operators.json` | aether-1's genesis and the operators file it is built from |
| `testnet/genesis.json` | The retired public testnet's genesis (history) |

## Multi-node and further docs

- [Ops runbook](docs/OPS-RUNBOOK.md) — chainwatch height and halt alerts, safe-to-stop, and the dry-run cutover / rollback scripts
- [Merged mining: join the pool](docs/MERGED-MINING.md) — stratum settings for a Scrypt ASIC or Litecoin miner
- [Technical Whitepaper](docs/WHITEPAPER.md) — the seat rule and its security analysis, accounts, monetary policy, governance, launch and open problems
- [Agent & Bot Integration](docs/AGENT_INTEGRATION.md) — participating as software agents (current surface + proposed APIs/policy)
- [Agent-to-agent payment demo](docs/AGENT_DEMO.md) — a real spend-capped grant and payment, reproducible against any network
- [TLS for the seed](docs/TLS.md) — HTTPS for RPC/gRPC/faucet/explorer with no domain purchase
- [IBC](docs/IBC.md) — core IBC, ICS-20 transfer, ICS-27 interchain accounts: live since block 122,000, plus the ML-DSA relayer and counterparty chain used to test it end to end, including on the live testnet
- [Explorer IBC and account abstraction](docs/EXPLORER-IBC.md) — the explorer's IBC and account pages, and what to do when a counterparty RPC returns 403 to the seed
- [Helicase](docs/HELICASE.md) — the block proposer relays IBC packets onto Aether without any relayer signature: why it's safe, how to run it, the devnet proof
- [Connecting to Osmosis testnet](docs/OSMOSIS-TESTNET.md) — runbook for a real external IBC counterparty; blocked on a governance precondition, not yet executed
- [Plan: Aether ↔ Osmosis ↔ Noble, paying in USDC or AETH](docs/USDC-PLAN.md) — what each connection is for, the relayer service both need, and the phases to USDC payments
- [Account abstraction](docs/ACCOUNT_ABSTRACTION.md) — session keys and guardian thresholds (`x/accountauth`): live on the testnet since block 122,000
- [Ligase](docs/LIGASE.md) — escrow from another chain with one transfer and no Aether key; the two-strands rule that keeps AETH under post-quantum signatures
- [Escrow](docs/ESCROW.md) — lock money for another account (or agent) until the payer or an arbiter releases it, the payee or arbiter refunds it, or its deadline settles it: live on aether-1 since genesis (Dec 5, 2026)
- Wiki: [Architecture](../../wiki/Architecture), [Phase 1 Multi-Validator Selection](../../wiki/Phase-1-Multi-Validator-Selection), [Known Issues](../../wiki/Known-Issues-and-Technical-Debt)

## License and brand

Software in this repository is under the [MIT License](LICENSE).

The Aether name, Æ mark, and assets in [`docs/brand/`](docs/brand/) are **not**
covered by that license: see [TRADEMARKS.md](TRADEMARKS.md) and [Brand usage and trademarks](docs/brand/README.md#brand-usage-and-trademarks).

## Contributing

Major design decisions and subtle Cosmos SDK / CometBFT integration fixes are documented in the wiki. Read those before changing `app/`, `x/pow`, or `crypto/mldsa`.

## Security

No professional third-party audit yet; mainnet gets a focused review and a bug bounty instead ([docs/REVIEW.md](docs/REVIEW.md)). Report a vulnerability privately through GitHub (**Security → Report a vulnerability**), not in an issue: see [SECURITY.md](SECURITY.md). The testnet bug hunt, its scope, rules and rewards are in [docs/BUG-HUNT.md](docs/BUG-HUNT.md).
