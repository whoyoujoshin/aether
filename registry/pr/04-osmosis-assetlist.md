# PR 4: list AETH on Osmosis Zone (unverified)

**Where:** [osmosis-labs/assetlists](https://github.com/osmosis-labs/assetlists),
from Joshua's fork.

**History:**
- Drafted 2026-12-12.
- Re-checked 2026-12-14 against `main` at `8f95751`, whose chain-registry
  submodule is `e9e9013`, the merge of PR 3.
- Opened 2026-12-14 as osmosis-labs/assetlists#3944; review (JohnnyWyles)
  asked for `external_transfers_only`, a public REST and an update from
  main, all done by `c17b163`. **Merged 2026-12-16.** AETH is listed
  unverified, so Osmosis Zone shows it only with unverified assets on.

**Prerequisite met:** the chain, asset and IBC path are in the chain
registry ([cosmos/chain-registry#8198](https://github.com/cosmos/chain-registry/pull/8198),
merged 2026-12-14).

## Why a PR at all

The assetlists README says assets with IBC to Osmosis are added
automatically every day. In the code that does it
(`.github/workflows/utility/generate_assetlist.mjs`,
`getAssetsFromChainRegistry`), the loop over chains only checks each
chain's network type, then does nothing. Only Osmosis's own native assets
are added automatically. The 14:30 UTC run on 2026-12-14 had #8198 and
didn't add AETH, so a PR is still how an asset gets in.

## The change: two files, an entry at the bottom of each

**1. `osmosis-1/osmosis.zone_assets.json`:** the AETH entry
([`osmosis.zone_assets.entry.json`](../osmosis-assetlists/osmosis.zone_assets.entry.json)).

**2. `osmosis-1/osmosis.zone_chains.json`:** Aether's chain stub
([`osmosis.zone_chains.entry.json`](../osmosis-assetlists/osmosis.zone_chains.entry.json)).
This is exactly what Osmosis's own `add_chain_stubs.mjs` writes for it.

The stub is needed because their PR check (`validate_zone_files.mjs`)
refuses an asset whose chain has no entry in `zone_chains.json`: "Asset:
uaeth's Chain: aether does not exist in zone_chains.json". Their daily job
would add the stub later, but a PR with only the asset fails its own check.

`rest` is `https://rest.aethchain.org`: Tokyo's public RPC node serves
REST since 2026-12-15 (`v1.0.19`; `aetherd` before it answered 501 on
every REST path), with CORS open and transaction searches refused by
Caddy. The PR first had it empty; the reviewer asked for one.

**Commit message:** `Add Aether $AETH (unverified)`.

## How Joshua opens it (GitHub's web editor)

1. Fork [osmosis-labs/assetlists](https://github.com/osmosis-labs/assetlists),
   or sync your existing fork with `main`.
2. **In your fork, open `osmosis-1/osmosis.zone_assets.json` and edit it**
   (the pencil icon). The file is long: jump to its very end. It ends:
   ```
         "_comment": "Hydro Staked ATOM $hATOM"
       }
     ]
   }
   ```
   (If another entry has been added since, the last `}` before `]` belongs
   to it: put the comma there instead.) Replace the last `    }` before
   `  ]` with this, comma and all:
   ```
       },
       {
         "chain_name": "aether",
         "base_denom": "uaeth",
         "path": "transfer/channel-111112/uaeth",
         "osmosis_verified": false,
         "transfer_methods": [
           {
             "name": "Aether Pay",
             "type": "external_interface",
             "deposit_url": "https://github.com/whoyoujoshin/aether/blob/main/docs/BRING-AETH-HOME.md#aether--osmosis",
             "withdraw_url": "https://github.com/whoyoujoshin/aether/blob/main/docs/BRING-AETH-HOME.md#osmosis--aether"
           }
         ],
         "_comment": "Aether $AETH"
       }
   ```
   Commit to a new branch, e.g. `add-aether`, with the message above.
3. **On that same branch, open `osmosis-1/osmosis.zone_chains.json`.** It ends:
   ```
         "explorer_tx_url": "https://kripton.live/explorer/#/tx/${txHash}"
       }
     ]
   }
   ```
   Replace the last `    }` before `  ]` with:
   ```
       },
       {
         "chain_name": "aether",
         "rpc": "https://rpc.aethchain.org",
         "rest": "https://rest.aethchain.org",
         "explorer_tx_url": "https://explorer.aethchain.org/tx/${txHash}"
       }
   ```
   Commit to the same branch.
4. **Open the pull request** to `osmosis-labs/assetlists` `main`:
   - Title: `Add Aether $AETH (unverified)`.
   - Body: the description below. It follows their template's sections,
     with the "Adding Chains" and "Upgrading Asset to Verified" sections
     left out.

## Checked (2026-12-14)

With both entries added to `main` at `8f95751`:
- **`node validate_zone_files.mjs`**, their PR check: passes. Without the
  chain stub it fails, as above. Unmodified upstream passes too.
- **`ajv validate --spec=draft7`** of both files against `zone_assets.schema.json`
  and `zone_chains.schema.json`, as their `validate_zone_files.yml` runs it:
  both valid.
- **`node generate_assetlist.mjs`**, their generator, produces the frontend
  asset:
  - **identity:** `AETH`, name "Aether", 6 decimals, the chain registry's PNG
    and SVG logos;
  - **denom:** `coinMinimalDenom`
    `ibc/62C9E4AC40315320C5A0FA458DD40855F0980CA8D11B03BC790C6260FBD88E87`,
    which is the sha256 of `transfer/channel-111112/uaeth`;
  - **transfer methods:** "Aether Pay" (`external_interface`, with the two
    links) and their automatic "Osmosis IBC Transfer" (`channel-111112` ↔
    Aether `channel-0`).

## The automatic IBC transfer method

Their generator adds "Osmosis IBC Transfer" for every asset whose chain is
`live`, and nothing in the entry turns it off. Through it:
- **A withdraw to Aether** would use the address a Keplr or Leap wallet
  makes for Aether. That's a 20-byte secp256k1 address. Aether's recipient
  guard (live since block 63,360) refuses to credit 20-byte non-module
  addresses, so the transfer gets an error acknowledgement and the AETH is
  **refunded on Osmosis**. Nothing is lost, but the transfer doesn't happen.
- **A deposit from Aether** can't be signed by those wallets at all.

The PR description says so. BRING-AETH-HOME.md tells people to withdraw
with Aether Pay's Sell, or to an `aether1…` address they paste.

## Review (2026-12-15, JohnnyWyles, Osmosis collaborator)

- **AETH was already in the generated list:** the daily auto-update
  (#3943) added it from the chain registry, with only the generated
  "Osmosis IBC Transfer" method. So the section "Why a PR at all" above was
  wrong about AETH: it doesn't apply once a chain is in the registry.
- **#3945 (merged) adds `external_transfers_only`** to zone assets: the
  generator then leaves the IBC method out, and the asset's
  `external_interface` methods are its only path, with no IBC-down
  warning. Added to the Aether entry; Osmosis's generator then lists only
  "Aether Pay" for AETH (checked at their `052ade0`). Pushed as `11ee7b6`
  on the fork's `add-aether`, after a merge of their main (`ca3f405`; a
  rebase needed a force-push, which was blocked).
- **A public REST endpoint for the chain stub:** no other chain in
  `osmosis.zone_chains.json` has an empty `rest`, and the app reads
  balances on the counterparty chain through it. Done: `v1.0.19` fixed
  `aetherd`'s empty REST routes, Gitty put it on Tokyo's public RPC node
  behind `rest.aethchain.org` (2026-12-15), and the stub names it
  (`c17b163` on the fork's `add-aether`). The chain registry's
  `apis.rest` follows in its own PR.

## What the maintainers may raise

1. **"At least one integrated wallet supports the origin chain."** None
   does, and none should until a wallet supports ML-DSA-44: a wallet that
   "adds" Aether makes secp256k1 keys whose addresses the chain refuses to
   credit (the recipient guard; `key_algos: ["mldsa44"]` in the registry).
   Deposits go through Aether Pay; withdrawals are an ordinary Osmosis IBC
   transfer to an `aether1…` address. If that's disqualifying, ask whether
   the listing can stand with the external transfer method, and accept
   their answer.
2. **Identity.** Unverified listings need a submitting account with public
   contribution history. Joshua's account opened the registry PRs (all
   merged: satoshilabs/slips#2118, cosmos/chain-registry#8192 and #8198)
   and maintains this repository.
3. **Verified status is not asked for.** It needs at least $1,000 of each
   asset in a pool, ±2% depth of $50, and a $50 order quoting at least $49.
   Pool 3737 is far smaller (17.27 USDC.inj beside 1,167.9 AETH on
   2026-12-13), so `osmosis_verified` stays `false`.

## PR description

> ## Description
>
> Adding token: AETH from chain Aether (`aether-1`), unverified, and
> Aether's chain stub.
>
> - **Chain, asset and IBC path:** cosmos/chain-registry#8198, merged
>   2026-12-14 (`aether/`, `_IBC/aether-osmosis.json`).
> - **Channel:** Osmosis `channel-111112` ↔ Aether `channel-0`, open since
>   2026-12-08 and relayed both ways.
> - **Pool:** 3737 (AETH / USDC.inj, balancer 1:1, 0.3%).
> - **`zone_chains.json` stub:** the PR check refuses an asset whose chain
>   has none. It is what `add_chain_stubs.mjs` writes, with Aether's
>   public REST (`https://rest.aethchain.org`).
>
> Aether accounts sign with ML-DSA-44 (post-quantum; `key_algos:
> ["mldsa44"]`, added to the registry schema in cosmos/chain-registry#8192),
> which Keplr and Leap don't support. So:
> - **Deposits** go through Aether's own wallet, Aether Pay. The entry's
>   `transfer_methods` links to the instructions.
> - **Withdrawals** are an ordinary IBC transfer from Osmosis to an
>   `aether1…` address.
> - **The generated "Osmosis IBC Transfer" method** would withdraw to the
>   20-byte address a Keplr or Leap wallet makes for Aether. The chain
>   refuses to credit those, so such a transfer is acknowledged with an
>   error and refunded on Osmosis: no funds are lost.
>
> Checked locally against `main` at `8f95751`: `validate_zone_files.mjs`
> passes, both files are valid under `ajv --spec=draft7`, and
> `generate_assetlist.mjs` produces AETH (`ibc/62C9E4…BD88E87`) with both
> transfer methods.
>
> ## Checklist
>
> ### Adding Assets
> - [x] Asset is registered to the Cosmos Chain Registry.
> - [x] Add asset to bottom of `osmosis-1/osmosis.zone_assets.json`.
>    - [x] `chain_name` and `base_denom` are provided and use values exactly as defined at the Chain Registry.
>    - [x] `path` is provided, and the IBC channel referenced is registered at the Chain Registry.
>    - [x] `osmosis_verified` is set to `false`
>    - [x] Optional: `transfer_methods`.
> - [x] I am aware that upgrading an asset to 'Verified' status requires an additional PR to this repo.
