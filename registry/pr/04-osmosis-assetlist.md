# PR 4: list AETH on Osmosis Zone (unverified)

To [osmosis-labs/assetlists](https://github.com/osmosis-labs/assetlists),
from Joshua's fork. Drafted 2026-12-12 against `main` at `a0408b5`.

**Waits on PR 3** ([cosmos/chain-registry#8198](https://github.com/cosmos/chain-registry/pull/8198)):
Osmosis's first prerequisite is that the asset, its chain and the IBC
connection are in the chain registry.

## The change

One entry appended to the `assets` array of
`osmosis-1/osmosis.zone_assets.json`
([`registry/osmosis-assetlists/osmosis.zone_assets.entry.json`](../osmosis-assetlists/osmosis.zone_assets.entry.json)):

```json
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

Commit message: `Add Aether $AETH (unverified)`.

## Checked

- The whole zone file with the entry appended is valid against the
  repository's `zone_assets.schema.json` (Python `jsonschema`, draft-07):
  no errors. No `aether` entry exists yet.
- `path` is Osmosis's side of the open channel (`channel-111112`,
  counterparty Aether `channel-0`, opened 2026-12-08); AETH on Osmosis is
  `ibc/62C9E4AC40315320C5A0FA458DD40855F0980CA8D11B03BC790C6260FBD88E87`,
  the sha256 of that path.

## Why `transfer_methods`

Osmosis Zone's deposit and withdraw buttons sign on the origin chain
through a Cosmos wallet (Keplr, Leap). No such wallet can sign for
Aether: every Aether account is ML-DSA-44. `transfer_methods` with an
`external_interface` is what Osmosis uses "whenever basic IBC transfer
cannot carry out an interchain transfer"; it sends users to
[BRING-AETH-HOME.md](../../docs/BRING-AETH-HOME.md), which covers
Aether Pay (deposit) and an Osmosis wallet or `osmosisd` (withdraw).

## What the maintainers may raise

Say these in the PR description rather than wait to be asked:

1. **"At least one integrated wallet supports the origin chain."** None
   does, and none should until a wallet supports ML-DSA-44: a wallet that
   "adds" Aether would make secp256k1 keys whose addresses the chain
   refuses to credit (the recipient guard; `key_algos: ["mldsa44"]` in the
   registry). Deposits go through Aether Pay; withdrawals are an ordinary
   Osmosis IBC transfer that any Osmosis wallet signs. If that's
   disqualifying, ask whether the listing can stand with the external
   transfer method, and accept their answer.
2. **Identity.** Unverified listings need a submitting account with
   public contribution history. Joshua's account opened the registry PRs
   and maintains this repository.
3. **Verified status is not asked for.** It needs at least $1,000 of
   each asset in a pool and ±2% depth of $50; pool 3737 holds 100
   USDC.inj and 200 AETH (2026-12-10), so `osmosis_verified` stays
   `false`.

## PR description (draft)

> Adds Aether ($AETH, `aether-1`) as an unverified asset.
>
> - Chain, asset and IBC path: cosmos/chain-registry#8198 (`aether/`,
>   `_IBC/aether-osmosis.json`).
> - Channel: Osmosis `channel-111112` ↔ Aether `channel-0`, open since
>   2026-12-08, relayed both ways.
> - Pool: 3737 (AETH / USDC.inj, balancer 1:1, 0.3%).
> - Aether accounts sign with ML-DSA-44 (post-quantum), which Keplr and
>   Leap don't support, so deposits go through Aether's own wallet; the
>   entry's `transfer_methods` points to the instructions. Withdrawals are
>   an ordinary IBC transfer from Osmosis.
