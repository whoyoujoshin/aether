# Scheme: `upto` on `Cosmos`

> Cosmos binding of the x402 v2 `upto` scheme for `cosmos:<chain-id>`
> (Aether mainnet: `cosmos:aether-1`). A reference implementation runs on
> Aether: Go `x402/` + `paywall/` + `cmd/paywall`, TypeScript
> `aether-chain-client/x402` (`UptoAetherScheme`), Python
> `aether_client.x402` (`UptoAetherScheme`).
>
> This binding is **opt-in**. The `exact` scheme and Aether's
> `aether-memo` / `aether-prepaid` / `aether-pull` schemes keep their
> current offers, headers and defaults.

## Summary

`upto` lets a client authorize a **maximum spend** and pay for many
metered HTTP calls **off chain**, without waiting for a ~6 s block on
each call. The resource server verifies a signed voucher in process,
serves the request, and later collects the accrued amount on chain in
batches.

Cosmos SDK chains have no EIP-3009. This binding backs the cap with the
existing `x/authz` `SendAuthorization` (a capped, expiring allowance
another account can draw, limited to an allow list of recipients) and
settles with `MsgExec` of a `MsgSend` from the payer to `payTo`. No new
chain module, message or consensus rule is required.

It is the standard x402 v2 wire (`PAYMENT-REQUIRED`,
`PAYMENT-SIGNATURE`, `PAYMENT-RESPONSE`, `x402Version` 2, CAIP-2
`network`). Per-call charges are signed metering vouchers with a
monotonic nonce. Settlement of those vouchers is batched, so a paid
call returns in milliseconds after the first grant is on chain.

Official `upto` describes one authorization settled once after a single
request. Official `batch-settlement` describes many off-chain
commitments redeemed later. This Cosmos binding uses the `upto` scheme
name and the `upto` maximum-amount rule, and batches settlement so
metered agents are not blocked on block time. Each voucher is still
accepted at most once.

## Network

`network` is the CAIP-2 identifier `cosmos:<chain-id>`, e.g.
`cosmos:aether-1`.

## PaymentRequirements

A 402 `PAYMENT-REQUIRED` offer for this scheme:

| Field | Value |
|---|---|
| `scheme` | `"upto"` |
| `network` | `cosmos:<chain-id>` |
| `amount` | this request's price, in the asset's base units: the most this call may charge |
| `asset` | bank denom (`uaeth`, or `ibc/<hash>`) |
| `payTo` | bech32 account that receives settlement |
| `maxTimeoutSeconds` | how long a voucher for this offer stays valid (default 60) |
| `extra.maxAmount` | session cap, base units: cumulative accepted vouchers MUST NOT exceed this |
| `extra.grantee` | collector address the buyer grants the send allowance to |
| `extra.settlementWindowSeconds` | how often accrued vouchers are collected on chain (default 60) |
| `extra.symbol`, `extra.decimals` | display only |
| `extra.paymentFlow` | `"authorization"` |

```json
{
  "scheme": "upto",
  "network": "cosmos:aether-1",
  "amount": "10000",
  "asset": "uaeth",
  "payTo": "aether1e6r6g8mat6aqax9l29wwmrfhp52hjzrpwevqqq9tcj0lm8egdhjs9q44xl",
  "maxTimeoutSeconds": 60,
  "extra": {
    "symbol": "AETH",
    "decimals": 6,
    "maxAmount": "1000000",
    "grantee": "aether1collector...",
    "settlementWindowSeconds": 60,
    "paymentFlow": "authorization"
  }
}
```

At **verification**, `amount` is the maximum this call may charge. At
**voucher acceptance**, the charged amount MUST be `<=` that maximum and
`<=` `extra.maxAmount` minus what this payer has already spent under the
same cap. The `PAYMENT-RESPONSE` reports the actual `amount` charged.

## Protocol sequencing

1. The client requests the resource and receives HTTP 402 with a
   `PAYMENT-REQUIRED` header whose `accepts` includes this offer.
2. If the payer has no usable `SendAuthorization` for `extra.grantee`
   covering `extra.maxAmount`, limited to `payTo`, the client broadcasts
   `MsgGrant` and waits until that grant is on chain. This happens once
   per session (or when the remaining allowance is too low).
3. For this call, and for every later call under the same cap, the
   client signs a voucher (below) with the next monotonic nonce and
   retries with `PAYMENT-SIGNATURE`. No chain round-trip is required.
4. The resource server verifies the voucher fail-closed (below),
   records it, and serves the request. Verification is a signature
   check plus a local ledger write.
5. The server answers with `PAYMENT-RESPONSE`: `success`, `payer`,
   `amount` charged, `network`, and `transaction` set to the voucher
   id (the commitment identifier). Funds have not moved yet.
6. Within `settlementWindowSeconds`, or sooner if the payer's accrued
   total reaches half the session cap, the server collects accrued
   amounts in a batch: one `MsgExec` per payer, moving the accrued
   total from the payer to `payTo` under the grant.

The buyer can revoke the grant at any time. The seller's unpaid
exposure is what has been served and not yet collected, bounded by
`extra.maxAmount`.

## PaymentPayload `payload` field

```json
{
  "x402Version": 2,
  "resource": { "url": "https://api.example.com/v1/meter" },
  "accepted": { "scheme": "upto", "network": "cosmos:aether-1", "amount": "10000", "asset": "uaeth", "payTo": "aether1...", "maxTimeoutSeconds": 60, "extra": { "maxAmount": "1000000" } },
  "payload": {
    "account": "aether1payer...",
    "pubKey": "<base64 ML-DSA-44 public key>",
    "amount": "10000",
    "maxAmount": "1000000",
    "nonce": 1,
    "validAfter": 1735084800,
    "deadline": 1735084860,
    "requestId": "9f3c...",
    "signature": "<base64 ML-DSA-44 signature>"
  }
}
```

- `account`: the payer.
- `pubKey`: the key that signs for `account` (the stored key after a
  rotation; otherwise the key whose address is `account`).
- `amount`: what this call charges, `<=` the offer's `amount`.
- `maxAmount`: the session cap; MUST equal `extra.maxAmount`.
- `nonce`: unsigned integer, strictly greater than every nonce already
  accepted from this `account` for this `payTo` and cap. The first
  voucher uses `1`.
- `validAfter`, `deadline`: Unix seconds. The voucher is invalid
  outside `[validAfter, deadline]`.
- `requestId`: 1–128 characters, unique per call. A retry of the same
  paid request reuses it and is refused as already redeemed.
- `signature`: ML-DSA-44 over `UptoSigningMessage`.

### Signing message

UTF-8, domain-separated so it cannot be mistaken for a transaction, an
`aether-prepaid` request or an `aether-pull` request:

```
aether-x402-upto/v1\n
<network>\n
<payTo>\n
<asset>\n
<amount>\n
<maxAmount>\n
<nonce>\n
<validAfter>\n
<deadline>\n
<requestId>\n
<host>\n
<method>\n
<path>\n
<hex SHA-256 of the request body>\n
```

`host`, `method` and `path` are the HTTP request the voucher pays for.
The body hash binds POST bodies. A voucher signed for one resource
cannot be presented for another.

The voucher id is the uppercase hex SHA-256 of the raw signature bytes.

## Verification (fail closed)

The verifier refuses the payment unless **all** of these hold. Any
decode error, missing field, or failed check is a refusal. There is no
fallback to `exact` or to an unsigned request.

1. `x402Version` is 2, `scheme` is `upto`, and `network` is this
   chain (`invalid_x402_version`, `unsupported_scheme`,
   `invalid_network`).
2. `paymentPayload.accepted` matches the server's requirements:
   `scheme`, `network`, `asset`, `payTo`, and `accepted.amount` equal
   to the offer's `amount` (`invalid_upto_cosmos_payload_accepted_mismatch`).
3. `payload` decodes; `account` is a bech32 address on this chain;
   `pubKey` is a 1312-byte ML-DSA-44 key; `signature` is base64
   (`invalid_payload`).
4. `pubKey` signs for `account` under the chain's rule (stored key if
   any, otherwise the key that hashes to the address)
   (`invalid_upto_cosmos_payload_signer`).
5. `amount` and `maxAmount` are positive integers; `amount` `<=` the
   offer's `amount`; `maxAmount` equals `extra.maxAmount`;
   `amount` `<=` `maxAmount` (`invalid_upto_cosmos_payload_amount`).
6. `validAfter` `<=` now `<=` `deadline`, and `deadline - validAfter`
   is at most `maxTimeoutSeconds` plus a small clock skew (5 minutes)
   (`invalid_upto_cosmos_payload_expired`).
7. `nonce` is an integer `>= 1` and strictly greater than the last
   nonce accepted from this account for this payee
   (`invalid_upto_cosmos_payload_nonce`). A replay of an accepted
   nonce, or a lower nonce, is refused.
8. `requestId` is 1–128 characters and has not already been accepted
   (`invalid_upto_cosmos_payload_replay`).
9. The signature verifies over `UptoSigningMessage` for this HTTP
   request (`invalid_upto_cosmos_payload_signature`).
10. Cumulative accepted amount for this account under this cap, plus
    this `amount`, is `<=` `maxAmount`
    (`invalid_upto_cosmos_payload_cap`).
11. The payer's on-chain `SendAuthorization` to `extra.grantee` exists,
    is unexpired, allows `payTo`, and its remaining spend limit covers
    what the payer already owes plus this `amount`
    (`invalid_upto_cosmos_payload_grant`). A missing grant, a lookup
    error, or a limit that cannot be read is a refusal.

Checks 7, 8 and 10 are applied in one atomic ledger update so two
concurrent requests cannot both pass the cap or reuse a nonce.

A 5xx from the resource reverses the charge and forgets the
`requestId`, so the client may retry. The nonce stays consumed: the
retry uses a new nonce.

## Settlement

Accepting a voucher does not broadcast a transaction. The
`PAYMENT-RESPONSE` `transaction` field is the voucher id.

The settler keeps a durable voucher ledger:

- **atomic**: of two concurrent accepts of the same nonce or
  `requestId`, exactly one succeeds;
- **durable**: an accept is stored before the request is served, and
  survives a restart;
- **cap-enforcing**: spent never exceeds `maxAmount`.

The batch flusher, on `settlementWindowSeconds`:

1. Lists accounts with an accrued balance.
2. Opens a collection for the accrued total.
3. Signs `MsgExec` → `MsgSend` from the payer to `payTo`, memo
   `x402-upto:<collectionId>`.
4. Saves the signed bytes **before** broadcast, then submits.
5. On inclusion with code 0, marks the collection settled.
6. On a permanent failure (revoked grant, empty account), marks the
   amount unpaid and refuses further vouchers from that payer until a
   grant covering the unpaid amount is present.

A collection is only ever re-sent, never signed twice for the same
open collection. Restart resumes pending collections from the ledger.

`exact` settlement (one `MsgSend` per request, claim store, wait for
the block) is unchanged.

## Client

A client that pays `upto`:

1. Selects the `upto` offer on `cosmos:<chain-id>`.
2. Ensures the grant (once).
3. Signs a voucher per request with nonce `last + 1`.
4. Sends `PAYMENT-SIGNATURE`.
5. Treats HTTP 200 plus a successful `PAYMENT-RESPONSE` as paid.

`UptoAetherScheme` in the TypeScript and Python clients implements
`createPaymentPayload` for `@x402/core` / `@x402/fetch` and the Python
`x402` client. Consecutive calls under one cap do not wait for a block.

## Relation to other schemes

| Scheme | Per call | On chain |
|---|---|---|
| `exact` | one signed `MsgSend` of the price | settled before the response |
| `aether-memo` | client broadcasts, memo is the invoice hash | waits for the block |
| `aether-prepaid` | signed request against a deposit the seller holds | deposit once |
| `aether-pull` | signed request against a grant (x402 v1 headers) | batched `MsgExec` |
| **`upto` (this spec)** | signed voucher, x402 v2 headers, monotonic nonce, session `maxAmount` | batched `MsgExec` |

`aether-pull` remains available on its v1 headers. `upto` is the
standard v2 offer of the same on-chain primitive, with the voucher
format and verification rules in this document.
