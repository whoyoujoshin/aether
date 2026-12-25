# x402 conformance checker

`x402check` is a third-party checker for Aether's x402 v2 `exact` scheme,
discovery listings, and paid-response receipts. Outside sellers, auditors,
and CI can run it against any live or local seller, facilitator, gateway,
or catalog. It is not a node and it makes no consensus change.

`receiptcheck` still verifies one receipt. `x402check` adds the HTTP
checks around that receipt: the 402, the catalog, and an end-to-end suite.

## Safety

- `suite` with no target, or with `--self-test`, runs entirely in-process.
  It starts a mock seller, facilitator, and discovery catalog, pays that
  mock with an ephemeral key, and never talks to a live chain.
- A loopback URL (`127.0.0.1`, `localhost`, `::1`) can be probed without
  `--live`.
- Any other host needs `--live`. That flag is read-only unless
  `--broadcast` is also set.
- `--broadcast` signs and settles payments. It needs `--grpc`,
  `--keyring-dir`, and `--from`. The suite never broadcasts because a URL
  was supplied.

Do not point `--broadcast` at aether-1 unless you mean to spend real AETH.

## Commands

```bash
go run ./cmd/x402check probe http://127.0.0.1:8400/hello
go run ./cmd/x402check discovery http://127.0.0.1:8080
go run ./cmd/x402check receipt receipt.json
go run ./cmd/x402check suite --self-test
```

Default output is a pass/fail table. `--json` prints a machine-readable
report. Exit 0 means every check passed or was skipped. Exit 1 means a
check failed. Exit 2 is a usage or I/O error.

### `probe <url>`

GETs the seller and checks:

- HTTP 402
- `PAYMENT-REQUIRED` present and decoding as base64 JSON
- `x402Version` 2
- an `exact` offer on `--network` (default `cosmos:aether-1`, CAIP-2)
- `amount`, `asset`, `payTo`, `maxTimeoutSeconds`
- optional `extra.feeGranter` with `extra.maxFee` and `extra.maxGas`
- optional `offer-receipt` extension: each offer JWS verifies, matches
  `accepts[acceptIndex]`, and is unexpired when `validUntil` is set

### `discovery <base-url>`

GETs `/discovery/resources` and checks:

- `x402Version` 2, `items`, and `pagination` (`limit`, `offset`, `total`)
- each item's `resource`, `type` `http`, `x402Version` 2, and `accepts`
- `limit=1` and, when the catalog has more than one item, `offset=1`
- `limit=0` and `limit=101` refused with HTTP 400
- `network` and `payTo` filters keep only matching `accepts`

### `receipt <file-or-header>`

Verifies offline, with no private key:

- Aether ML-DSA-44 `X-PAYMENT-RECEIPT` (JSON or header): signature,
  canonical fields, HTTP status
- standard x402 ML-DSA-65 JWS offer-receipts (artifact, compact JWS,
  402 body, or settlement header): signature, required payload fields,
  `issuedAt` not in the future, offer `validUntil` if present

`--pubkey` is an ML-DSA-65 key (base64, base64url, or AKP JWK file) when
the JWS header has no `jwk`. `--authorization` and `--pay-to` check the
Aether binding of that key. `--grpc` reads the payee's stored key.
`--max-age` bounds an x402 receipt's `issuedAt`.

### `suite`

`--self-test` (the default) checks the mock for:

- happy-path `exact` settlement
- replay / double-spend rejection (seller redeem-once, facilitator claim)
- wrong payee, underpayment, and bad signature
- sponsored-fee cap (`fee` above `extra.maxFee`)
- Aether ML-DSA-44 and x402 ML-DSA-65 receipts

Against a target:

```bash
# read-only
go run ./cmd/x402check suite --live \
  --url https://seller.example/paid \
  --facilitator https://facilitator.example \
  --discovery https://catalog.example

# pay, only when you mean to
go run ./cmd/x402check suite --live --broadcast \
  --url https://seller.example/paid \
  --facilitator https://facilitator.example \
  --grpc grpc.example:443 --chain-id aether-1 \
  --keyring-dir /path/to/keyring --from payer
```

Without `--broadcast`, settlement checks are skipped and the suite stays
read-only.

## CI

```bash
go test -race ./x402/conformance/... ./cmd/x402check/...
go run ./cmd/x402check suite --self-test --json
```

A failed self-test is a failed build: the mock is the reference seller
this checker expects.
