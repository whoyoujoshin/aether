# aether-1 ↔ Injective, and USDC on Aether (plan)

> **Status: plan, 2026-12-15. Nothing here has run, and opening it isn't
> decided.** `docs/MAINNET.md` already names Injective-issued USDC as
> Aether's one USDC path, capped at 5,000 USDC chain-wide. Gitty's
> research (2026-12-15) compared a direct channel with listing Osmosis's
> USDC.inj over the existing `channel-0`, and recommends the direct
> channel; this plan follows that. Injective lets anyone open a channel
> (step 0). The testnet ran the same path from
> DardenPC ([INJECTIVE-TESTNET.md](INJECTIVE-TESTNET.md), history), and
> the Osmosis path on aether-1 ([OSMOSIS-MAINNET.md](OSMOSIS-MAINNET.md))
> is the model for every step.

## Why a direct channel, not Osmosis's USDC.inj

Listing `transfer/channel-122/erc20:0xa00C…235a` on Aether's `channel-0`
would need no new channel, but:

- **Two USDCs.** An IBC token's identity is its path. USDC that came via
  Osmosis (`ibc/CF67C4CC…50BBFB` on Aether) can't be swapped one for one
  with USDC that came straight from Injective. Once people hold the
  Osmosis one, it's hard to retire.
- **An extra chain to trust.** Osmosis's light client of Injective would
  stand behind every USDC on Aether, as well as Injective itself.
- **The plan says one path.** `MAINNET.md` decided Injective.

It would only make sense as a stopgap, and a stopgap here is hard to
undo. The direct channel is the one to open.

## What it costs and what it risks

- **Keys and fees.** An eth_secp256k1 key on Injective with about 1 INJ
  (thousands of relays at Injective's gas price), and a new Aether
  relayer key with about 1 AETH.
- **Liveness.** Injective's client of Aether trusts for about 43 hours
  (two thirds of Aether's ~64 h unbonding period). `cmd/outbound`
  refreshes it hourly; if it stays down past that, the client expires
  and reopening needs Injective governance or a new channel. Aether's
  client of Injective trusts for 14 days (Injective unbonds in 21).
- **History.** No public Injective RPC keeps full history. The longest
  Gitty found is Lavender.Five's, about 98 days, which is plenty to
  recover from an outage (the testnet's lesson: a pruned sentry couldn't
  serve the validator set Aether's client needed after a week down).
- **Who guards the USDC.** Injective's light client of Aether trusts
  Aether's validators. A party with more than 2/3 of Aether's power could
  prove made-up transfers home and unlock USDC from the channel's escrow
  on Injective. The inflow cap bounds that: USDC on Aether, and so the
  escrow, never exceeds the cap (5,000 USDC) plus what's in flight.
  That's why the cap exists, and why it's chain-wide.

## Who does what

| | Where | Key |
|---|---|---|
| Open the path (`cmd/relayer`, once) | Tokyo | Aether: a new `relayer-inj` key with ~1 AETH. Injective: a new eth_secp256k1 key with ~1 INJ |
| Relay onto Injective (`cmd/outbound`) | Tokyo, a second service | the same Injective key |
| Relay onto Aether (`cmd/inbound`) | Tokyo, a second service | the new `relayer-inj` Aether key, never the Osmosis inbound's key (two services signing from one account collide on sequence numbers) |
| Helicase for Injective (optional) | London, at its next planned restart (`[helicase]` takes comma lists) | none |
| Watch both clients (`cmd/ibcwatch`) | Tokyo | none |
| List USDC in the inflow cap | a governance proposal, voted by the validators | any proposer, 25 AETH deposit |

## Step by step

### 0. Endpoints and rules (Gitty)

- Injective mainnet (`injective-1`): an RPC that indexes transactions
  and keeps months of history (Lavender.Five's, ~98 days), a gRPC
  endpoint, and the current minimum gas price (the testnet's was
  `160000000inj`; read it live).
- **Channel-opening rules: open to anyone** (Gitty, 2026-12-15).
  Injective's IBC params allow `07-tendermint` clients (two public
  endpoints agree), its transfer module has sending and receiving on,
  and its v1.21.0 (Cosmos SDK 0.50) puts no extra gate on opening
  channels; it has 515 channels and new ones keep opening. No Injective
  governance or allowlist is needed.
- Check from Tokyo that each endpoint answers an exact `tx_search`, as
  Helicase and `outbound` make (range searches time out on public nodes).

### 1. Keys (Gitty, Joshua)

- **Aether:** a new `relayer-inj` key in its own encrypted `file`
  keyring on Tokyo ([SERVICE-KEYS.md](SERVICE-KEYS.md)), funded with 1
  AETH from the founder.
- **Injective:** a new eth_secp256k1 key (coin type 60), made on Tokyo
  in an encrypted `file` keyring, as the testnet's was
  ([INJECTIVE-TESTNET.md](INJECTIVE-TESTNET.md) step 3). Joshua sends it
  about 1 INJ. Check the address with `relayer -show-addresses
  -cparty-bech32-prefix inj` before funding.

### 2. Open the path (Gitty, Tokyo)

`cmd/relayer` from a prebuild (`v1.0.6` or later, with the passphrase-file
flags), against Tokyo's main node:

```bash
aether-relayer \
  -aether-rpc http://127.0.0.1:26657 -aether-grpc 127.0.0.1:9090 \
  -aether-chain-id aether-1 \
  -aether-key relayer-inj -aether-home <relayer-inj keyring home> \
  -aether-gas-prices 0.0001uaeth \
  -cparty-rpc <Injective RPC> -cparty-grpc <Injective gRPC> \
  -cparty-chain-id injective-1 -cparty-bech32-prefix inj \
  -cparty-key relayer -cparty-home <Injective keyring home> \
  -cparty-gas-prices <live minimum>inj \
  -aether-keyring-passphrase-file <file> \
  -cparty-keyring-passphrase-file <file> \
  -keyring-backend file 2>&1 | tee ~/injective-mainnet-handshake.log
```

It ends with `round trip complete`. Record both clients, the connection
and both channel IDs. If it fails partway, send Claude the log before
running it again: a second run opens a second set.

### 3. Relay onto Injective (Gitty, Tokyo)

A second `cmd/outbound` unit (its own name and health port), `--client-id
<Injective's client of Aether>`, `--refresh-after 1h`, the Injective key.

### 4. Relay onto Aether (Gitty, Tokyo)

A second `cmd/inbound` unit ([INBOUND.md](INBOUND.md)): `--cparty-chain-id
injective-1 --cparty-bech32-prefix inj --client-id <Aether's client of
Injective>`, its own `--listen` port, the `relayer-inj` key. Helicase on
London can follow Injective too, at a planned restart; inbound alone is
enough.

### 5. Watch (Gitty, Tokyo)

Add both new clients to ibcwatch: under 24 h left on Injective's client
of Aether is the alert that matters.

### 6. Check end to end (Gitty)

- AETH out to an `inj1…` address and back, relayed only by the new
  services.
- A small USDC send from Injective to an `aether1…` address. **It is
  refused** until governance lists it (an error ack, refunded on
  Injective): that checks the inflow cap's refusal on the new channel.

### 7. List USDC (governance)

Once the channel has run cleanly for a while:

```bash
aetherd tx inflowcap draft-update-params usdc.json \
  --set channel-<a>,erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a,5000000000 \
  --counterparty-chain-id channel-<a>=injective-1
aetherd tx governance submit-param-change-proposal usdc.json 25000000uaeth --from <key> ...
```

`draft-update-params` checks the channel is an open transfer channel
whose client follows `injective-1`, and writes the proposal file (the
command's own help still shows `channel-0` as its example, which is
Osmosis's on aether-1: the check would refuse it). It's a
7-day vote: quorum is 60% of the active set's weight, so it can't pass
without the largest validators voting. Raise it in #aether-signers
first.

### 8. After the listing

- **A client release:** `wallet.MainnetNetwork.USDC.Path =
  "transfer/channel-<a>"`, so agentmcp, the TS/Python clients, Aether Pay
  and the explorer know USDC on Aether by default (today `--usdc-path`
  gives it by hand).
- **Gas in USDC (optional, per node):** operators who want it add
  `0.0005ibc/<USDC hash>` to `minimum-gas-prices` (decided 2026-11-03).
  Fees in USDC already reach the treasury (`app/fees.go`).
- **Registry:** `_IBC/aether-injective.json` in the chain registry.
- **Docs:** a "Moving USDC" page beside
  [BRING-AETH-HOME.md](BRING-AETH-HOME.md).

## What it changes elsewhere

Nothing already built needs undoing. In order of what it touches:

- **Already built for it:** the inflow cap (`x/inflowcap`, with the
  in-flight records and the settlement backstop), `draft-update-params`,
  fees to the treasury in any denom, treasury spends in any denom,
  `wallet.InjectiveMainnetUSDCBaseDenom` and `MainnetUSDC(channel)`, and
  USDC escrows, job-board amounts and USDC paywalls in agentmcp and the
  clients. All of it ran on the testnet over `channel-2`.
- **Osmosis and pool 3737:** unchanged. USDC.inj on Osmosis stays a
  different token from USDC on Aether, and Aether still refuses it on
  `channel-0`. Moving USDC from Osmosis to Aether means sending it back
  to Injective first (two transfers; Aether has no packet forwarding).
  Aether Pay's Buy and Sell keep working through Osmosis as they are.
- **Aether Pay:** shows USDC on Aether once the client release names the
  path. Its Osmosis USDC line stays.
- **London:** no change needed (inbound on Tokyo relays). Adding
  Helicase for Injective is optional, at a planned restart.
- **Spread lock:** lifted 2026-12-13, so the listing is allowed.
- **USDC from Base** (what merktop asked about) still needs bridging to
  Injective first: Aether has no route to Base or Ethereum.
