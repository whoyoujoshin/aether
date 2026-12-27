# Refunds for failed paid calls

Aether's paywall keeps a payment when it does not serve the request, and
there are no automatic refunds (`paywall/protocol.go`). This page is the
seller policy for putting that right by hand: what counts as a failed
paid call, what evidence the buyer presents, how the seller refunds, and
how a buyer escalates if the seller does not.

Receipts are optional. A paywall signs ML-DSA-44 receipts only with
`--receipt-key`. Standard x402 ML-DSA-65 offer-receipts are a separate
option, `--offer-receipt-key` ([X402-OFFER-RECEIPT.md](X402-OFFER-RECEIPT.md)).
aether-1's own paid services hold no key, so they issue none today. A
seller who wants buyers to have this evidence turns receipts on
([SELL.md](SELL.md), [README](../README.md#paid-apis-x402)).

## What a receipt contains today

With receipts on, every paid response carries `X-PAYMENT-RECEIPT`:
base64 JSON signed by the payee's key, or by a key the payee delegated
receipts to. Anyone can check it with the payee's address and no private
key:

```bash
go run ./cmd/receiptcheck --json receipt.json
go run ./cmd/receiptcheck --grpc grpc.aethchain.org:443 receipt.json
```

The signed fields are network, payee, payer, scheme, payment (the
transaction hash, or the prepaid/pull request id), amount, method, host,
path, a hash of the request body, the HTTP status, a hash of the
response body (omitted if the body was over 4 MiB or streamed), and the
time.

**What a verified receipt can prove**

- The seller (or its delegated receipt key) signed that this payer paid
  this amount for this request, and that the paid response had this
  status.
- Status `>= 500` is evidence of a paid call that failed: the seller
  served a server error after taking the payment.

**What a receipt cannot prove today**

- That a memo payment was kept after its invoice expired. The paywall
  answers `invoice_expired` and issues no receipt, because it never
  served a paid response.
- That the payment is still unused. For `aether-memo` and x402 `exact`,
  a 5xx releases the invoice so the same payment can be presented again
  (`TestPaywall_ServerErrorLetsThePaymentBeReused`). A 5xx receipt is
  evidence the first attempt failed. The buyer may later have retried
  and received a 200 receipt for the same payment.
- That prepaid or pull still owes the buyer. Those schemes reverse the
  charge on a 5xx (`ledger.Refund` / `Unaccrue`). A 5xx receipt there
  is evidence of the failed response; the ledger should already show
  the charge gone.
- Anything about a Base USDC payment: those responses carry no Aether
  receipt, and a 4xx or 5xx is not settled.
- That the payment is on chain. Check the hash with
  `get_transaction_status` or `aetherd q tx`.

The smallest change that would let receipts prove a kept-after-expiry
payment, with no consensus or chain change: when the paywall refuses
`invoice_expired`, look the presented transaction up, and if it is a
confirmed payment of that invoice to the payee, sign a receipt for that
refusal with the existing format and status `402`. Today's verifier
would then treat that receipt as a signed statement of the kept payment.
This step does not make that change.

Without `--grpc`, `receiptcheck` accepts a key that hashes to the payee
address. After a key rotation, pass `--grpc` so a retired key is
refused (`docs/PQ-KEY-ROTATION.md`).

## What counts as a failed paid call

Recommended terms, for the owner to confirm:

| Case | Failed paid call? | What the buyer presents |
| --- | --- | --- |
| Paid response with status `>= 500`, and the buyer did not later get a successful retry of the same payment | yes | the 5xx receipt; for memo/exact, also that a retry is no longer possible or was not served |
| Paid response with status `>= 500`, then a successful retry of the same payment | no | the later 200 receipt shows the call was served |
| Status 4xx | no | the service answered |
| Memo payment confirmed after the invoice expired, request not served | yes | the transaction (payee, amount, memo = invoice SHA-256) and the `invoice_expired` refusal; a receipt cannot show this today |
| Prepaid or pull 5xx | already reversed by the paywall | the 5xx receipt, if the ledger did not restore the charge |

A 5xx on memo or exact is not itself a kept payment: the buyer should
retry while the invoice is live (24 hours by default). A refund is for
when that retry cannot succeed, or when the seller's published terms
refund 5xx without requiring a retry.

Recommended window: the buyer asks within 7 days of the receipt's `at`,
or of the payment's block time when there is no receipt. The seller
refunds the receipt's amount to the payer. The network fee stays spent.

## How the seller refunds

1. Run `receiptcheck` on the receipt. Refuse a receipt that does not
   verify, or whose `payTo` is not this seller.
2. Confirm the payment on chain, and that this payment has not already
   been refunded or successfully served on a retry.
3. Send the amount back to the receipt's `payer` as a normal bank send,
   memo `refund:` plus the first 16 hex digits of the report's
   `receiptId` (`receiptcheck` prints `refundMemo`).

```bash
aetherd tx bank send <payee-key> <payer> <amount> --memo refund:<16 hex> \
  --from <payee-key> --chain-id aether-1 --gas auto --gas-prices 0.0001uaeth
```

The refund is a separate payment. It does not reverse the original
transaction.

## If the seller does not refund

Escrow cannot pull a kept payment out of the seller's account. The buyer
asks the seller to lock the refund:

1. The seller creates an escrow paying the buyer, for the receipt
   amount, with an arbiter both sides accept, `on_expiry` refund (back
   to the seller if nobody settles), and terms `refund:<16 hex>` naming
   the receipt ([ESCROW.md](ESCROW.md)).
2. The buyer (or the arbiter) releases it to the buyer once the receipt
   checks out and the original payment is unused.
3. If the seller will not refund and will not open that escrow, the
   buyer keeps the verified receipt, rates the service (`x402-rate`),
   and can show the receipt to anyone. There is no chain rule that
   forces the send.

Job-board escrow and the hosted arbiter settle hired work, not paywall
calls. A refund escrow is a new escrow whose terms name the receipt.

## Checking a receipt

`cmd/receiptcheck` and `paywall.AssessReceipt` need no private key.
Exit status 0 means the signature verified; read `failedPaidCall` for
the finding. Tests cover a verified 5xx receipt, a verified 200
receipt, and a receipt whose status was changed after signing.
The same tool also verifies standard x402 ML-DSA-65 offer-receipts
([X402-OFFER-RECEIPT.md](X402-OFFER-RECEIPT.md)). Those receipts are
issued only on success and do not carry HTTP status, so a refund for a
failed call still uses the Aether ML-DSA-44 receipt.

## Automated receipt refunds (opt-in)

A seller can turn on `POST /x402/refund`. It is **off by default**.
A paywall or gateway started without `--refunds` does not serve that
path, still releases a memo or exact payment after a 5xx, and still
leaves prepaid and pull to reverse their own charges.

The endpoint takes a buyer-submitted signed receipt and fails closed
unless all of these hold:

- the seller's receipt signature verifies (or a live delegation);
- `payTo` is this seller and `network` is this chain;
- `status >= 500`;
- the receipt is inside `--refund-window` (7 days by default);
- the named memo or exact payment is on chain, paid this payee, from
  the receipt's payer, for at least the receipt amount;
- an exact payment, when a settlement-claim store is configured, has a
  settled claim;
- the receipt and the payment have not already been refunded;
- the amount is within `--refund-max` and the rolling `--refund-budget`;
- the payer is within `--refund-rate`.

Prepaid and pull receipts are refused: those schemes already reverse a
5xx. A refunded memo or exact payment is not served again.

The ledger is a JSON file rewritten atomically under an exclusive lock,
keyed by receipt id and payment. Concurrent requests and a restart
cannot pay the same receipt or payment twice. The signed payout is
saved before it is broadcast.

### Operator setup

Paywall:

```bash
paywall --upstream http://127.0.0.1:8000 --pay-to aether1... \
  --price "0.01 AETH" --grpc localhost:9090 --chain-id aether-1 \
  --settlement-claims /var/lib/paywall/claims \
  --receipt-key receipts --keyring-dir /var/lib/paywall/keyring \
  --refunds --refund-ledger /var/lib/paywall/refunds.json \
  --refund-max "0.05 AETH" --refund-budget "1 AETH" \
  --refund-mode dry-run
```

`--refund-mode` is `dry-run` (record only), `manual` (queue; pay with
`POST /x402/refund/approve` and `--refund-admin-token`), or `auto`
(pay from `--refund-payout-key`, which must be `--pay-to`). Caps are
required: the process refuses to start refunds without them.

The x402 gateway takes the same flags, plus `--refund-pay-to` (the
payee whose receipts it will refund) and, for receipts,
`--receipt-key` / `--receipt-pay-to`. Gateway refunds stay off unless
`--refunds` is set. Nothing in this page deploys either process.

### API

`POST /x402/refund`

```json
{"receipt": "<X-PAYMENT-RECEIPT header or the receipt JSON>"}
```

The body may also be the receipt JSON itself. A successful reply names
`status` (`paid`, `queued`, `simulated` or `reserved`), `receiptId`,
`refundMemo` (`refund:` plus 16 hex digits), and `txHash` when a send
was made. A refusal is `{ok:false, code, message}`: `bad_signature`,
`not_failed_paid_call`, `refund_window_expired`, `payee_mismatch`,
`already_refunded`, `amount_cap`, `budget_exhausted`, `rate_limited`,
`payment_unverified`, `scheme_not_refundable`.

`POST /x402/refund/approve` with `{"receiptId":"..."}` and the operator
bearer token pays a queued refund. A second approve does not pay again.

### Dispute bundle

When the seller will not refund, the buyer can attach a deterministic
evidence packet to a refund escrow (`terms` `refund:<16 hex>`) or
publish it:

```bash
receiptcheck dispute-bundle --denial refund.json receipt.json > bundle.json
receiptcheck verify-bundle bundle.json
```

The packet is `aether-x402-dispute/v1`: the receipt, the assessment,
an optional refund-denial reply, and `bundleId` (SHA-256 of the rest).
`verify-bundle` re-checks the receipt signature, the failed-call
finding, and the digest. Anyone can repeat that with no private key.
