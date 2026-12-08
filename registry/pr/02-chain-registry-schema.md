# PR 2: add `mldsa44` to the chain registry's `key_algos`

To [cosmos/chain-registry](https://github.com/cosmos/chain-registry), from
Joshua's fork. Waits on nothing; PR 3 (the `aether/` listing) waits on it.
Drafted 2026-12-08 against `chain.schema.json` at `master`.

## The change

```diff
     "key_algos": {
       "type": "array",
       "items": {
         "type": "string",
-        "enum": [ "secp256k1", "ethsecp256k1", "ed25519", "sr25519", "bn254" ],
+        "enum": [ "secp256k1", "ethsecp256k1", "ed25519", "sr25519", "bn254", "mldsa44" ],
         "uniqueItems": true
       }
     },
```

Checked with Python `jsonschema`: `registry/chain-registry/aether/chain.json`
fails the stock schema on exactly this (`'mldsa44' is not one of [...]`)
and passes the changed one with no errors.

## How to open it (GitHub website)

1. Fork `cosmos/chain-registry` (once).
2. In the fork, open `chain.schema.json` at the root, click the pencil,
   add `, "mldsa44"` after `"bn254"` on the `key_algos` enum line.
3. Commit message: `chain.schema.json: add mldsa44 to key_algos`
4. "Create a new branch", then open the pull request against `master`.

## Pull request

**Title:** `chain.schema.json: add mldsa44 to key_algos`

**Body:**

> Adds `mldsa44` (ML-DSA-44, NIST FIPS 204) to the `key_algos` enum.
>
> **Why.** Aether (`aether-1`, live since 2026-12-05,
> https://github.com/whoyoujoshin/aether) is a Cosmos SDK chain whose
> accounts sign only with ML-DSA-44; its ante handler refuses every other
> key type. An account's address is a 32-byte hash of its ML-DSA-44 public
> key (`aether1…` with a 32-byte data part).
>
> Without a `key_algos` value it can declare, a listing would leave
> wallets to assume `secp256k1`. A wallet doing that would show a 20-byte
> `aether1…` address that no Aether key can ever sign for, and funds sent
> there could never move. (Aether also refuses such credits on chain from
> block 63,360, but a wallet should not offer the address at all.) With
> `"key_algos": ["mldsa44"]`, a wallet that doesn't support the algorithm
> can see that it can't sign for this chain.
>
> **Scope.** One enum value; no existing listing changes. Aether's own
> listing (`aether/chain.json`, `assetlist.json`) follows in a separate PR
> once this is merged.
>
> **References**
> - FIPS 204, Module-Lattice-Based Digital Signature Standard:
>   https://csrc.nist.gov/pubs/fips/204/final
> - Aether's key type: `crypto/mldsa` in the repository above
>   (type URL `/aether.crypto.v1.PubKey`, key type string `mldsa44`)

If a maintainer prefers a different spelling (for example `ml-dsa-44`),
accept theirs and change `registry/chain-registry/aether/chain.json` to
match before PR 3.
