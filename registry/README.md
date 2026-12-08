# Listing Aether: the chain registry and Osmosis

Drafts of what Aether submits to the registries that wallets, explorers
and Osmosis read. Nothing here is submitted yet. Each step is a pull
request to someone else's repository, opened by Joshua from his own fork;
each draft is checked against that repository's schema first (below).

| Step | Where | What | Waits on |
|---|---|---|---|
| 1 | [satoshilabs/slips](https://github.com/satoshilabs/slips) `slip-0173.md` | register the bech32 prefix `aether` for Aether mainnet ([draft](pr/01-slip-0173.md)); **opened 2026-12-08 as [satoshilabs/slips#2118](https://github.com/satoshilabs/slips/pull/2118)** | nothing |
| 2 | [cosmos/chain-registry](https://github.com/cosmos/chain-registry) `chain.schema.json` | add `mldsa44` to `key_algos` ([draft](pr/02-chain-registry-schema.md)); **opened 2026-12-08 as [cosmos/chain-registry#8192](https://github.com/cosmos/chain-registry/pull/8192)** | nothing |
| 3 | cosmos/chain-registry | `aether/` (`chain.json`, `assetlist.json`, `images/`) | step 2 merged; step 1 opened; the recipient guard live on aether-1 |
| 4 | cosmos/chain-registry | `_IBC/aether-osmosis.json` | the channel open and tested ([OSMOSIS-MAINNET.md](../docs/OSMOSIS-MAINNET.md)) |
| 5 | [osmosis-labs/assetlists](https://github.com/osmosis-labs/assetlists) `osmosis-1/osmosis.zone_assets.json` | AETH as an Osmosis asset, `osmosis_verified: false` | step 4 merged |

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
sending chain. Step 3 waits until it is live on aether-1.

## The drafts

- `chain-registry/aether/chain.json`: `aether-1`, bech32 `aether`,
  `key_algos` `mldsa44`, fee token `uaeth` (minimum 0.0001 per gas, the
  chain's; average 0.0002, high 0.0005), `v1.0.4` with the release
  archives' sha256, CometBFT 0.38.26, SDK 0.50.14, ibc-go 8.8.0, the
  genesis URL, the public RPC and gRPC. No REST endpoint: the public
  nodes don't serve one yet, and Keplr-style wallets need it, which is
  one more reason they can't use Aether directly. No `peers`: Tokyo's
  node ID goes in before submitting (London, the validator, is never
  listed). No `staking`: seats are mined, there's no staking token.
- `chain-registry/aether/assetlist.json`: AETH, `uaeth` with 6 decimals.
- `chain-registry/aether/images/`: the Æ mark (PNG 1024×1024, SVG with
  the editor's metadata stripped).
- `chain-registry/_IBC/aether-osmosis.json.template`: the path's IDs on
  both sides, filled in from the handshake.
- `osmosis-assetlists/osmosis.zone_assets.entry.json.template`: the
  entry for Osmosis's zone file, with Osmosis's channel to Aether.

Checked 2026-12-07 with Python `jsonschema` against the registries'
schemas at `master`: `assetlist.json` valid; `chain.json` valid once
`mldsa44` is allowed (the only error on the stock schema); the IBC file
valid with its placeholders filled. Re-check against the current schema
before each PR, and update `codebase` to the release current then.

## After the listing

- The AETH ticker: no other asset on Osmosis's list has the symbol AETH
  (checked 2026-12-07); on the wider registry, a symbol needn't be
  unique, the `chain_name` and `base` are what identify it.
- Osmosis shows an unverified asset only with "show unverified assets"
  on, and lists it as verified after its own checks (a later PR setting
  `osmosis_verified`).
- How people move AETH between the two chains: [BRING-AETH-HOME.md](../docs/BRING-AETH-HOME.md).
