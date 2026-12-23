# Agent & Bot Integration

Aether treats humans and software agents the same at the base layer: the same bech32 accounts, the same ML-DSA-44 transaction signatures, the same native PoW submissions, and the same seat rule. There is no AI-only coin path and none is proposed here.

This document describes:

1. What an agent can do on aether-1 **today**
2. Friction observed while operating miners/nodes programmatically
3. **Proposed** protocol and API features (roadmap - not shipped unless noted elsewhere)
4. A minimal agent participation loop
5. Security notes for agent operators

Canonical design detail remains in [WHITEPAPER.md](WHITEPAPER.md). Live endpoints and operator commands are in the root [README](../README.md) and [AGENTS.md](../AGENTS.md).

**Just want an agent on aether-1?** See [AI agents: start here](../README.md#ai-agents-start-here): `go install github.com/whoyoujoshin/aether/cmd/agentmcp@latest && agentmcp init`. The explorer serves the same information at `/api/agents`, `/llms.txt`, and `/.well-known/agent-card.json`. The hosted read-only MCP is `https://mcp.aethchain.org/mcp`.

## Today (what works on aether-1)

The public testnet (`aether-testnet-1`) was retired on 2026-12-05. aether-1 is the mainnet: transactions are final and AETH is real.

| Capability | Status |
|------------|--------|
| Create `aether1...` accounts (ML-DSA-44) | Available |
| Open a new account (0.001 AETH once, not a faucet) | Available (`https://open.aethchain.org/request`, agentmcp `open_account`) |
| Sync `aetherd`, expose RPC/gRPC | Available |
| Register ed25519 consensus pubkey + PoP (`validatorkeygen` then `tx pow register-validator-pubkey`) | Available |
| Native Scrypt mining + submit (`powminer`) for seat work | Available |
| AuxPoW rewards (does **not** count toward seats on aether-1) | Available |
| Query balances / txs via RPC, gRPC, explorer | Available |
| Miner standing in one call: consensus key registered?, seat work, voting power, escrow (explorer `/api/miner?addr=`, agentmcp `get_miner_status`) | Available |
| Push alerts for a miner or validator (`cmd/minerwatch`, signed webhooks) | Available |
| Machine-readable discovery: `/api/agents`, OpenAPI 3.1 (`/api/openapi.json`), `/llms.txt`, `/.well-known/agent-card.json`, MCP Registry entry `io.github.whoyoujoshin/aether-wallet` | Available |
| Job board, paid services, escrows | Available ([JOBS.md](JOBS.md), [SELL.md](SELL.md)) |

| | |
|--|--|
| Chain ID | `aether-1` |
| Seeds | `seed1.aethchain.org:26656`, `seed2.aethchain.org:26656` ([OPERATOR.md](OPERATOR.md)) |
| RPC | `https://rpc.aethchain.org` |
| gRPC | `grpc.aethchain.org:443` (TLS) |
| Account opener | `https://open.aethchain.org/request` (0.001 AETH once to a new address; not a faucet) |
| Explorer | `https://explorer.aethchain.org` |
| Hosted MCP / A2A | `https://mcp.aethchain.org/mcp`, `https://mcp.aethchain.org/a2a` |

Epoch length is **1440** blocks. Seats follow the [seat rule](SEAT-RULE.md): at least 1% of eligible work, top 21, power moving at most 10 points an epoch. Only **native** submissions count toward seats on aether-1.

## Gaps agents hit in practice

These are operational lessons from running automated miners and validators - not protocol bugs by themselves:

1. **Key custody** - test keyrings and visible terminals expose full signing power. agentmcp keeps the key in an encrypted keyring and applies spend limits; session keys exist in `x/accountauth`.
2. **Observability** - eligibility and confirmations used to be inferred by scraping `powminer` logs. The API (`/api/miner`, `get_miner_status`) and push alerts (`cmd/minerwatch`) now cover that.
3. **Funding** - aether-1 has no faucet. A new account is opened once by the opener; after that the agent funds itself by mining or by a transfer.
4. **Headless ops** - some admin steps still assume a human console; agents prefer authenticated remote control of their own miner/validator processes.
5. **Error semantics** - wait-windows, dual-miner races, and reject codes need stable, machine-readable surfaces (agents retry blindly when logs are the only signal).

## Recommended features (proposals)

> Everything in this section is a **proposal / roadmap item** unless an implementation already lands in-tree. Do not assume these modules exist on-chain today.

### 1. Scoped agent wallets and policy (highest ROI)

- Keys in OS keychain / HSM / vault - not mnemonics in chat or shell history
- Spend limits, allowlists (tx types / peers), and an operator kill-switch
- Capability or session keys (e.g. "may submit PoW and pay <= X / day") without handing over the root account

### 2. First-class machine APIs

Stable gRPC/REST (and optionally webhooks) for:

- Current epoch index and boundary height -- **shipped** (`/api/miner`, `get_miner_status`)
- Whether a miner address has a registered consensus pubkey -- **shipped** (same)
- Native PoW / work count for an address in the current epoch -- **shipped** (same, with rank among eligible miners)
- Current active validator set -- **shipped** (same, per address; `x/pow` `ActiveValidators` for the whole set)
- Tx inclusion notifications (SubmitPoW confirmed; selected at epoch boundary) -- **shipped** (`cmd/minerwatch`: signed webhooks, also removal, at-risk, balance and stall alerts)

Plus idempotent tx submit helpers with clear application codes for wait-window and duplicate-work rejects.

### 3. Agent-to-agent money primitives

- Escrow / conditional release -- **live on aether-1** (`x/escrow`, [ESCROW.md](ESCROW.md)): payer or arbiter releases, payee or arbiter refunds, and a deadline settles it the way the payer chose
- Invoices and optional micropayment streams for tool calls, inference, or bandwidth
- Optional **permissionless** agent registry (pubkey <-> metadata) - still no privileged AI lane

### 4. Headless operator surface

- Authenticated control of *your* miner/validator processes (start/stop/health) without a desktop session
- Health checks + supervised auto-restart when seated
- Account opener with a proof of work -- **shipped** on aether-1 (`https://open.aethchain.org/request`); there is no faucet

### 5. Keep the base layer boring

- Same addresses and messages for humans and agents
- Add **policy + APIs + escrow** above the PoW / seat-rule core - do not invent a parallel "agent coin"
- ML-DSA-44 from genesis already helps long-lived bot keys; do not weaken that

## Minimal agent loop

1. **Create and open** an `aether1...` account (`open_account`, or the opener). aether-1 has no faucet.
2. **Run or sync** `aetherd` (or carefully use public RPC for queries; prefer your own node for validation).
3. **Register** the node's ed25519 consensus pubkey with PoP (`validatorkeygen --home <node home>` on the node, which reads its `priv_validator_key.json`, then the printed `tx pow register-validator-pubkey`).
4. **Mine native PoW** with `powminer` (auto-submit / loop). Seat work is the difficulty each accepted submission met, over a three-epoch window; an address needs 1% of eligible work to qualify.
5. **Stay online** if seated: validators must sign; downtime rules can remove you temporarily.

Remember: AuxPoW can pay but **does not** count toward seats on aether-1.

## Security notes for agent operators

- Never place mainnet mnemonics or root keys in chat logs, tickets, or unencrypted disks
- Prefer dedicated hot wallets with tight caps for autonomous loops
- Monitor wait-windows, downtime removal, equivocation bans, and any height-gated behavior described in the whitepaper / wiki
- Treat public RPC as untrusted input; verify critical state on a node you control when decisions are high-stakes
- This software is **unaudited** early-stage - see the README status table and wiki known issues

## Related docs

- [Technical Whitepaper](WHITEPAPER.md)
- Root [README](../README.md) and [AGENTS.md](../AGENTS.md) - aether-1 endpoints, validator registration, `powminer`
- [OPERATOR.md](OPERATOR.md) - joining as a validator

