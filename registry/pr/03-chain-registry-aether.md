# PR 3: list Aether in the chain registry (with its Osmosis path)

To [cosmos/chain-registry](https://github.com/cosmos/chain-registry), from
Joshua's fork. Its prerequisites are all met: PR 2 merged
([cosmos/chain-registry#8192](https://github.com/cosmos/chain-registry/pull/8192),
2026-12-09), PR 1 merged ([satoshilabs/slips#2118](https://github.com/satoshilabs/slips/pull/2118)),
and the recipient guard live on aether-1 since 63,360. The Osmosis
channel is open and tested, so the IBC file (the old step 4) goes in the
same PR: it names `aether`, so it can only validate alongside it.
Drafted 2026-12-09 against `master` at `995591f`.

## Files

| In the registry | From this repo |
|---|---|
| `aether/chain.json` | `registry/chain-registry/aether/chain.json` |
| `aether/assetlist.json` | `registry/chain-registry/aether/assetlist.json` |
| `aether/images/aether.png` | `registry/chain-registry/aether/images/aether.png` |
| `aether/images/aether.svg` | `registry/chain-registry/aether/images/aether.svg` |
| `_IBC/aether-osmosis.json` | `registry/chain-registry/_IBC/aether-osmosis.json` |

## Checked

- All three JSON files are valid against the registry's schemas at
  `995591f` (Python `jsonschema`, draft-07), `chain.json` with `mldsa44`.
- The registry's own data check (`.github/workflows/utility/validate_data.mjs NO_API`,
  what its "Validate Data" job runs) gives exactly the same output with
  and without these files. Master itself reports two CoinGecko IDs of
  other chains (irisnet, tatcoin) that a local run can't look up.
- `slip44` is 118. The registry requires one for every live Cosmos
  chain (`checkSlip44`). Aether derives no HD keys: a mnemonic makes one
  ML-DSA-44 key and any derivation path is refused
  (`crypto/mldsa/algo.go`). 118 is the Cosmos default the SDK keyring
  assumes. A wallet that ignored `key_algos` and derived a secp256k1 key
  at m/44'/118' would get a 20-byte address the chain refuses to credit.
- AETH on Osmosis, `ibc/62C9E4AC40315320C5A0FA458DD40855F0980CA8D11B03BC790C6260FBD88E87`,
  is the sha256 of `transfer/channel-111112/uaeth` (checked).
- `codebase` is `v1.0.7` (compatible `v1.0.6`, `v1.0.7`: the same
  `aetherd`), with the release tarballs' sha256 from its `SHA256SUMS`.

## Before opening: Tokyo's node ID (Gitty)

`chain.json` lists no peers yet, so someone starting a node from the
registry has nothing to dial. Tokyo's main node is the one to list (it
is the public peer; London is never listed). Gitty runs, on Tokyo:

```
sudo -u aether /opt/aether/bin/aetherd comet show-node-id --home /var/lib/aether/.aether
```

and sends the 40-hex-character ID. Claude adds it to `chain.json`:

```json
  "peers": {
    "persistent_peers": [
      {
        "id": "<node id>",
        "address": "104.105.139.18:26656",
        "provider": "Aether"
      }
    ]
  },
```

The PR can also go without it, and the peer added in a later PR.

## How to open it (GitHub website)

1. Update your fork of `cosmos/chain-registry` to `master` ("Sync fork").
2. In the fork, "Add file" → "Upload files", and drag in the `aether`
   folder from this repo's `registry/chain-registry/` (all four files,
   keeping the `aether/` and `aether/images/` folders).
3. Commit message: `aether: add Aether mainnet (aether-1)`. Choose
   "Create a new branch".
4. On that branch, go into `_IBC`, "Add file" → "Upload files", drag in
   `registry/chain-registry/_IBC/aether-osmosis.json`. Commit message:
   `_IBC: add aether-osmosis`, committed to the same branch.
5. Open the pull request against `master`.

Both commits come out Verified when made on the website.

## Pull request

**Title:** `Add Aether (aether-1) and its Osmosis channel`

**Body:**

> Adds Aether mainnet (`aether-1`, live since 2026-12-05,
> https://github.com/whoyoujoshin/aether) and its IBC path to Osmosis.
>
> - `aether/chain.json`, `aether/assetlist.json`, `aether/images/`
> - `_IBC/aether-osmosis.json`: Aether `07-tendermint-0` / `connection-0` /
>   `channel-0` ↔ Osmosis `07-tendermint-3780` / `connection-11111` /
>   `channel-111112`, opened 2026-12-08 and relayed both ways
>
> **Keys.** Aether accounts sign only with ML-DSA-44 (NIST FIPS 204), so
> `key_algos` is `["mldsa44"]` (added to the schema in #8192). A wallet
> that only signs secp256k1 can't sign for Aether accounts; it can still
> send to `aether1…` addresses over IBC. Aether derives no HD keys (one
> key per mnemonic), so `slip44` 118 is there because the registry
> requires a value, not because any wallet should derive there. The chain
> also refuses to credit a 20-byte address, the kind a secp256k1 wallet
> would make.
>
> **Staking.** There is none: validator seats are earned by native
> proof-of-work mining, so `chain.json` has no `staking` block.
>
> **Endpoints.** Public RPC and gRPC (`rpc.aethchain.org`,
> `grpc.aethchain.org:443`); no REST yet. Bech32 prefix `aether` is
> registered in SLIP-0173 (satoshilabs/slips#2118).

## After it merges

PR 4 is the Osmosis zone entry, to
[osmosis-labs/assetlists](https://github.com/osmosis-labs/assetlists):
`registry/osmosis-assetlists/osmosis.zone_assets.entry.json`, filled in
with `channel-111112`. It waits for this one merged, and is best opened
once the AETH/USDC pool exists, so Osmosis has a pool to show.
