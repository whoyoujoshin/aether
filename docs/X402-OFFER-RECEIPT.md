# x402 offer-receipts and Aether receipts

Aether issues two signed statements about a paid call. They are
independent. Existing ML-DSA-44 receipts stay the default. Standard
x402 offer-receipts (JWS, ML-DSA-65) are off until a seller turns them
on.

| | Aether receipt | x402 offer-receipt |
|---|---|---|
| Spec | this repo, `paywall/receipt.go` | [offer-receipt extension](https://github.com/x402-foundation/x402/blob/main/specs/extensions/extension-offer-and-receipt.md); ML-DSA-65 as in [x402 PR 4599](https://github.com/x402-foundation/x402/pull/4599) and RFC 9964 |
| Algorithm | ML-DSA-44 (FIPS 204), Aether account keys | ML-DSA-65 (FIPS 204), a separate seller key |
| When | every paid response, including 5xx, if `--receipt-key` is set | signed offers on every 402; signed receipts only on success (`status < 400`), if `--offer-receipt-key` is set |
| Wire | `X-PAYMENT-RECEIPT`: base64 JSON | `extensions["offer-receipt"]` on the 402 and on the settlement header |
| Signed bytes | `aether-x402-receipt/v1` plus newline-separated fields | JWS compact: JCS header, JCS payload (RFC 8785) |
| Who can check | anyone, from the payee address (the signing key hashes to it, or a delegation does) | anyone, from the JWS (`jwk` in the header, or `--pubkey`). Binding that key to the payee is a separate Aether authorization |

aether-1 account signatures stay ML-DSA-44. ML-DSA-65 is used only for
these off-chain artifacts. Nothing here is a consensus change.

## How a seller turns each on

ML-DSA-44 receipts (unchanged):

```bash
paywall ... --receipt-key <name> --keyring-dir <dir>
```

Standard ML-DSA-65 offer-receipts (off by default):

```bash
paywall offer-receipt-keygen --out offer-receipt.key
paywall ... --offer-receipt-key offer-receipt.key
```

`--offer-receipt-key` does not replace `--receipt-key`. A seller who
wants both sets both. If `--receipt-key` is also set, the paywall signs
an ML-DSA-44 authorization of the ML-DSA-65 key and puts it in
`X-AETHER-OFFER-RECEIPT-KEY`. That header is Aether's binding; it is
not part of the x402 artifact.

`--offer-receipt-kid` overrides the JWS `kid` (default: the key's
`did:jwk` identifier).

### Binding the key while the payee's key stays offline

A verifier accepts `X-AETHER-OFFER-RECEIPT-KEY` only when the payee's
own key signed it (`CheckAuthorization`). A receipt delegate's
signature doesn't count, so a paywall whose `--receipt-key` is a
delegate doesn't send one. A payee whose key never touches the server
signs the binding ahead of time instead:

```bash
# on the server, as the service's user or in a tmpfs
paywall offer-receipt-keygen --out offer-receipt.key   # also writes offer-receipt.key.pub
# where the payee's key is (the .pub file holds nothing secret)
paywall offer-receipt-authorize --payee-key <name> --keyring-dir <dir> \
  --keyring-backend <backend> --pubkey-file offer-receipt.key.pub --out binding.json
# back on the server
paywall ... --offer-receipt-key offer-receipt.key --offer-receipt-authorization binding.json
```

The binding lasts a year (`--valid-for`). The paywall checks it at
start against its key, kid and `--pay-to`, refuses one that doesn't
match or has expired, warns when under 30 days are left, and stops
sending it once it expires. A paywall that has both a pre-signed
binding and the payee's own `--receipt-key` sends the pre-signed one.

## Algorithm and key identifiers

**ML-DSA-44 (Aether receipts).** The receipt's `signer` field is the
standard-base64 1312-byte public key. `signature` is the
standard-base64 2420-byte signature over `ReceiptSigningMessage`. The
verifier checks that this key signs for `payTo` (`wallet.SignsFor`).
JWS `alg` is not used.

**ML-DSA-65 (x402 JWS).** Header `alg` is `ML-DSA-65`. Signing is pure
ML-DSA-65 with an empty context over the JWS signing input
(`header.payload`), deterministic, matching RFC 9964. The signature is
the 3309-byte encoding, base64url. The public key is 1952 bytes.

When Aether issues the JWS it includes an AKP JWK (RFC 9964):

```json
{ "kty": "AKP", "alg": "ML-DSA-65", "pub": "<base64url public key>" }
```

`priv` is never written. A verifier that also resolves `kid` must
reject a mismatch. A `jwk` proves possession of the signing key. It
does not prove the key may sign for `resourceUrl`.

Default `kid` is `did:jwk:<base64url JWK>#0`. The RFC 7638 thumbprint
of the AKP key is SHA-256 of the JCS object `{"alg","kty","pub"}`.

## Canonical encoding

**Aether ML-DSA-44.** Domain line `aether-x402-receipt/v1`, then one
field per line: network, payTo, payer, scheme, payment, amount, method,
host, path, requestHash, status, responseHash, at. A field that
contains a line break is refused.

**x402 JWS.** Header and payload are JCS: object keys sorted, no
whitespace, integers as JSON numbers. Optional payload fields that are
unused are omitted (`validUntil` on an offer, `transaction` on a
receipt). Aether sellers include `transaction` (the payment hash)
because Aether payments are already public on chain.

Offer payload (version 1): `version`, `resourceUrl`, `scheme`,
`network` (CAIP-2), `asset`, `payTo`, `amount`, optional `validUntil`.

Receipt payload (version 1): `version`, `network` (CAIP-2),
`resourceUrl`, `payer`, `issuedAt`, optional `transaction`.

Aether chain ID `aether-1` is written as `cosmos:aether-1` in these
payloads. Base USDC stays `eip155:8453`.

## Field mapping

| Aether receipt | x402 offer | x402 receipt |
|---|---|---|
| `network` (`aether-1`) | `network` (`cosmos:aether-1`) | `network` (`cosmos:aether-1`) |
| `payTo` | `payTo` | (not in the receipt; authorization or the settlement names the payee) |
| `payer` | | `payer` |
| `scheme` | `scheme` | |
| `amount` | `amount` | (omitted; look up `transaction` for the amount) |
| `payment` | | `transaction` |
| `host` + `path` | `resourceUrl` | `resourceUrl` |
| `at` | | `issuedAt` |
| `status`, `requestHash`, `responseHash`, `method` | | (Aether only: the x402 receipt is privacy-minimal and is issued only on success) |

An Aether 5xx receipt is evidence of a failed paid call
([REFUNDS.md](REFUNDS.md)). An x402 receipt is not issued for that
response.

## Verify offline

```bash
go run ./cmd/receiptcheck --json receipt.json
go run ./cmd/receiptcheck --json offer-receipt.json
go run ./cmd/receiptcheck --json --pubkey pub.jwk settlement.json
go run ./cmd/receiptcheck --authorization auth.json --pay-to aether1... receipt-or-settlement.json
```

`receiptcheck` accepts Aether receipt JSON or the `X-PAYMENT-RECEIPT`
header, an x402 artifact `{format,signature}`, a compact JWS, a 402
body, or a settlement header. `--json` prints `format`, `alg`, `kind`,
and the signed fields. Exit 0 means the signature verified.

`--pubkey` is an ML-DSA-65 public key (base64, base64url, or an AKP JWK
file). It is required when the JWS header has no `jwk` (the published
x402 Appendix A vector is like that). If both `--pubkey` and `jwk` are
present they must be the same key.

`--authorization` is the Aether binding (`X-AETHER-OFFER-RECEIPT-KEY`
JSON or header). With `--grpc`, the payee's stored key is read from
the chain.

Test vectors: `paywall/testdata/offer-receipt-vectors.json`. The
`specAppendixA` receipt is the x402 PR 4599 vector (seed `00..1f`,
deterministic ML-DSA-65). `go test ./paywall/ ./cmd/receiptcheck/`
checks it, Aether ML-DSA-44 receipts, and tampered JWS inputs (wrong
`alg`, truncated or flipped signature, swapped payload).

## What each artifact proves

A verified Aether receipt proves the payee (or its delegate) signed
who paid what for which request and which HTTP status came back.

A verified x402 offer proves a holder of the ML-DSA-65 key committed
to those payment terms. A verified x402 receipt proves that key signed
that this payer received a successful response for this resource at
this time. Neither x402 artifact, by itself, proves the key was
authorized to speak for the service: check the Aether authorization,
a DID document, or another source named in the offer-receipt spec
§4.5.1.
