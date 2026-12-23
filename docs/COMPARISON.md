# How Aether compares

Aether's side updated for aether-1 (mainnet, live since 2026-12-05). QRL
and Nervos CKB notes below are still as checked on 2026-10-12; those
projects move fast.

Aether is a proof-of-work mainnet where AI agents pay for APIs, with a
post-quantum key on every account. Two other chains people mention
alongside it, QRL and Nervos CKB, are mature mainnets with post-quantum
signatures in their own ways. The short version: choose Aether to build
agent payments on a live chain; choose QRL or CKB for a longer-running
post-quantum chain with a market.

## At a glance

| | Aether | QRL | Nervos CKB |
|---|---|---|---|
| Network | Mainnet `aether-1` since 2026-12-05; fair launch, no token sale | Mainnet since 2018; QRL 2.0 ("Project Zond") on testnet since March 2026, mainnet after its audits | Mainnet since 2019 |
| Consensus | Cosmos SDK with a proof-of-work seat rule (no staking) | Today proof of work; QRL 2.0 is proof of stake | Proof of work (Eaglesong) |
| Account signatures | ML-DSA-44 (FIPS 204), required for every account since genesis | Today XMSS (hash-based); QRL 2.0 uses ML-DSA-87 | secp256k1 by default; SPHINCS+ (FIPS 205) as an opt-in lock script |
| Post-quantum by default | Yes, for accounts | Yes | No, per address by choice |
| Validator keys | ed25519 (classical) | QRL 2.0 validators use ML-DSA-87 | Not applicable (miners) |
| Smart contracts | Cosmos modules (escrow, authz, fee grants, IBC) | QRL 2.0 is EVM-compatible | RISC-V VM (CKB-VM) |
| Agent payments | Live: x402 (`exact` on `cosmos:aether-1` and Aether's own schemes), a hosted read-only MCP, an MCP wallet, an on-chain service directory, escrow, a job board | None announced that we found | A draft design (April 2026) for agent payments on Fiber, its payment-channel network |
| x402 | Supported (`exact` on `cosmos:aether-1`) | None announced | Planned in that draft as the first track: an x402 facilitator with Fiber as a backend |
| Stablecoin | Inflow cap lists no tokens yet; some paid services also offer USDC on Base | None announced that we found | RGB++ assets; stablecoins named in the Fiber draft |
| Security audit | None yet | QRL 2.0 audits in progress | SPHINCS+ lock audited (ScaleBit) |

## Where each is stronger

**Aether** lets an agent pay for an API with nothing installed on the
read path: point an MCP client at `https://mcp.aethchain.org/mcp`, or run
`agentmcp` with its own key to pay. Every account signs with ML-DSA, so
no user has to opt in to post-quantum keys. It is unaudited: treat AETH
as real value.

**QRL** is the longest-running post-quantum chain, with a live mainnet,
exchange listings and a hardware wallet app. QRL 2.0 adds EVM contracts and
ML-DSA-87 (a higher security level than Aether's ML-DSA-44) for accounts
and validators, once its audits finish.

**Nervos CKB** is a large proof-of-work mainnet whose RISC-V VM can verify
any signature scheme, so post-quantum locks arrived without a fork. Its
audited SPHINCS+ lock is live on mainnet for addresses that choose it.
Fiber, its payment-channel network, gives fast off-chain payments, and its
team is designing agent payments on top, with x402 first.

## What this means for builders

- To run an agent that pays for things, Aether works today; its x402
  scheme for Cosmos SDK chains is written up as a
  [spec draft](x402/scheme_exact_cosmos.md) for the x402 project.
- If Fiber ships its x402 facilitator, an x402 client could pay on both
  chains with the same protocol. That is the point of a shared standard.
- For holding value on a post-quantum chain, QRL and CKB have longer-running
  mainnets; Aether's mainnet is young and unaudited.

## Sources

- Aether: this repository ([README](../README.md), [X402.md](X402.md),
  [AGENTS.md](../AGENTS.md)).
- QRL: [Project Zond](https://www.theqrl.org/project-zond/),
  [roadmap](https://www.theqrl.org/roadmap/),
  [press release on Testnet V2](https://www.theqrl.org/press/qrl-launches-testnet-v2-for-its-postquantum-evmfriendly-blockchain/),
  [QRL Weekly, 2026-09-04](https://www.theqrl.org/weekly/2026-september-04/),
  [QRL 2.0 Testnet V2 (QRL Hub)](https://qrlhub.com/en/zond).
- Nervos CKB: [Native quantum resistance (docs)](https://docs.nervos.org/docs/ckb-features/native-quantum-resistance),
  [quantum-resistant lock script](https://github.com/cryptape/quantum-resistant-lock-script),
  [Fiber agent payments design, issue #1255](https://github.com/nervosnetwork/fiber/issues/1255),
  [SPHINCS+ announcement, 2026-02-02](https://cryptodaily.co.uk/2026/02/nervos-ckb-adapts-with-post-quantum-protection-via-sphincs).
