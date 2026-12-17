# Listing Aether: the chain registry and Osmosis

Drafts of what Aether submits to the registries that wallets, explorers
and Osmosis read. Steps 1 to 3 are merged. Each step is a pull
request to someone else's repository, opened by Joshua from his own fork;
each draft is checked against that repository's schema first (below).

| Step | Where | What | Waits on |
|---|---|---|---|
| 1 | [satoshilabs/slips](https://github.com/satoshilabs/slips) `slip-0173.md` | register the bech32 prefix `aether` for Aether mainnet ([draft](pr/01-slip-0173.md)); **merged as [satoshilabs/slips#2118](https://github.com/satoshilabs/slips/pull/2118)** | done |
| 2 | [cosmos/chain-registry](https://github.com/cosmos/chain-registry) `chain.schema.json` | add `mldsa44` to `key_algos` ([draft](pr/02-chain-registry-schema.md)); **merged as [cosmos/chain-registry#8192](https://github.com/cosmos/chain-registry/pull/8192)** (2026-12-09) | done |
| 3 | cosmos/chain-registry | `aether/` (`chain.json`, `assetlist.json`, `images/`) and `_IBC/aether-osmosis.json` in one PR ([draft](pr/03-chain-registry-aether.md)); **merged as [cosmos/chain-registry#8198](https://github.com/cosmos/chain-registry/pull/8198)** (2026-12-14, `e9e9013`) | done |
| 4 | [osmosis-labs/assetlists](https://github.com/osmosis-labs/assetlists) `osmosis-1/osmosis.zone_assets.json` and `osmosis.zone_chains.json` | AETH as an Osmosis asset (`osmosis_verified: false`, deposits through Aether Pay), and Aether's chain stub ([draft](pr/04-osmosis-assetlist.md); passes Osmosis's own validation and generator, 2026-12-14) | opened 2026-12-14 as osmosis-labs/assetlists#3944 (from `whoyoujoshin/assetlists` branch `add-aether`; head `c17b163` after the review: `external_transfers_only`, REST); **merged 2026-12-16** by JohnnyWyles |

## Why step 2 comes first: key_algos

Every Aether account signs with ML-DSA-44 (`crypto/mldsa`, key type
`mldsa44`), and the chain refuses any other key (`app/post_quantum.go`).
The registry's `key_algos` only knows `secp256k1`, `ethsecp256k1`,
`ed25519`, `sr25519` and `bn254`, and a wallet that finds a chain with
no `key_algos` assumes `secp256k1`. A listing without `mldsa44` could
lead Keplr, Leap or a dashboard to offer a "add Aether" button that
derives a secp256k1 key and shows an `aether1…` address. Funds sent to
that address can never move: the chain will never accept a secp256k1
signature for it.

So `chain.json` says `"key_algos": ["mldsa44"]`, which wallets that
don't support it should read as "can't sign here", and step 2 adds the
value to the schema. The schema PR is small: one enum value, with
NIST FIPS 204 and this chain as the reason. If it's refused, list
nothing until a safe way is agreed with the registry's maintainers.

Sending *to* an `aether1…` address is safe from any wallet: it's an
ordinary IBC transfer signed on the sending chain.

`key_algos` only helps wallets that read it, so the chain refuses too:
the recipient guard ([UPGRADE-RECIPIENT-GUARD.md](../docs/UPGRADE-RECIPIENT-GUARD.md))
refuses any credit to a 20-byte address no Aether key can sign for. An
IBC transfer to one gets an error acknowledgement and is refunded on the
sending chain. It is live on aether-1 since 63,360.

## The drafts

- `chain-registry/aether/chain.json`: `aether-1`, bech32 `aether`,
  `key_algos` `mldsa44`, fee token `uaeth` (minimum 0.0001 per gas, the
  chain's; average 0.0002, high 0.0005), `slip44` 118 (required by the
  registry; Aether derives no HD keys), `v1.0.7` with the release
  archives' sha256, CometBFT 0.38.26, SDK 0.50.14, ibc-go 8.8.0, the
  genesis URL, the public RPC, REST (`https://rest.aethchain.org`, since
  2026-12-15: Tokyo's public RPC node on `v1.0.19`, transaction searches
  refused) and gRPC. The upstream entry (#8198) had no `apis.rest`;
  cosmos/chain-registry#8215 added it (merged 2026-12-17 by CryptoAssassin1 as
  `9c668ce`). One peer, Tokyo's main node
  (`efdb9767…86c8@104.105.139.18:26656`; London, the validator, is never
  listed). No `staking`: seats are mined, there's no staking token.
- `chain-registry/aether/assetlist.json`: AETH, `uaeth` with 6 decimals.
- `chain-registry/aether/images/`: the Æ mark (PNG 1024×1024, SVG with
  the editor's metadata stripped).
- `chain-registry/_IBC/aether-osmosis.json`: the path's IDs on both
  sides, from the 2026-12-08 handshake.
- `osmosis-assetlists/osmosis.zone_chains.entry.json`: Aether's stub in
  `osmosis-1/osmosis.zone_chains.json`, as Osmosis's `add_chain_stubs.mjs` makes it.
- `osmosis-assetlists/osmosis.zone_assets.entry.json`: the entry for
  Osmosis's zone file, with Osmosis's channel to Aether (`channel-111112`)
  and an `external_interface` transfer method (no Cosmos wallet can sign
  for Aether, so deposits go through Aether Pay).

Checked 2026-12-07 with Python `jsonschema` against the registries'
schemas at `master`: `assetlist.json` valid; `chain.json` valid once
`mldsa44` is allowed (the only error on the stock schema); the IBC file
valid with its placeholders filled. Re-checked 2026-12-09 at `995591f`
(after #8192): all three valid against the stock schemas, and the
registry's `validate_data.mjs NO_API` reports nothing for Aether (only
master's own two CoinGecko lookups). Update `codebase` to the release
current when each PR is opened.

## After the listing

- The AETH ticker: no other asset on Osmosis's list has the symbol AETH
  (checked 2026-12-07); on the wider registry, a symbol needn't be
  unique, the `chain_name` and `base` are what identify it.
- Osmosis shows an unverified asset only with "show unverified assets"
  on, and lists it as verified after its own checks (a later PR setting
  `osmosis_verified`).
- How people move AETH between the two chains: [BRING-AETH-HOME.md](../docs/BRING-AETH-HOME.md).
