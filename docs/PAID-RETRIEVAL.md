# Pay once, read again

A seller can keep each paid response for 24 hours and give it again to
the buyer that paid for it, and to nobody else. It is for the reply that
was lost on the way: the payment is spent, the seller won't serve it
twice, and without this the buyer has paid for nothing.

Built 2026-12-29. Off unless a seller turns it on. Not a consensus
change; `aetherd` doesn't change. Go, TypeScript and Python buyers
collect a kept response the same way.

## Turning it on

```bash
paywall ... --receipt-key <name> --keyring-dir <dir> \
  --paid-responses /var/lib/paywall/paid \
  --paid-responses-key /etc/paywall/paid.key
```

`--paid-responses` is the directory; `--paid-responses-key` is the file
holding the key it is encrypted under (made, mode 0600, if it isn't
there). Keep the key outside the directory and off its backups: whoever
holds both reads every kept response. Paywalls paid to the same address
may share one directory and key. `--paid-responses-max-mb` bounds what
the kept responses take on disk (1024 MiB unless set); past it a paid
response is served and not kept.

Each 402 offer (`extra.retrievePath`, and `extra.retrieveUrl` when the
paywall knows its `--public-url`) and the manifest say that the service
keeps responses and where.

## What is kept

A response that was served for a payment (any status the buyer was
charged for; not a 5xx or a 403, which leave the payment good) is
sealed with AES-256-GCM into one file, `<purchase id>.paid`:

- the body, its content type and status, the `X-PAYMENT-RECEIPT` it went
  out with, and who paid, all inside the ciphertext;
- the expiry, in the clear, so expired files are found and deleted
  without the key;
- the purchase ID and the expiry bound in as associated data, so a file
  copied under another ID, or given a later expiry, doesn't open.

The response goes out with `X-AETHER-PURCHASE: <purchase id>`. The ID is
the hex SHA-256 of `aether-x402-purchase/v1`, the network, the payee,
the scheme, the payer and the payment (the transaction hash, the request
ID, or the escrow id), a line each: a buyer can compute it from what it
paid, without ever having seen the reply. A transaction hash is taken as
the paywall reads it, trimmed and with a to z in upper case, so a buyer
that holds the hash in lower case names the same purchase (Go
`paywall.PurchasePayment`; the TypeScript and Python clients do the
same).

After 24 hours the entry is deleted: by a sweep every 10 minutes, and on
any read that finds it expired.

Not kept: a response over 4 MiB or a stream; a payment made on another
network (USDC on Base: its payer has no Aether key to sign a read with).

## Reading it again

```
GET /x402/paid/<purchase id>
X-AETHER-PAID-AUTH: <base64 JSON {account, pubKey, timestamp, signature}>
```

The signature is the buyer's ML-DSA-44 key over
`aether-x402-paid-read/v1`, the network, the payee, the purchase ID, the
account and the timestamp, a line each. The paywall answers 200 with the
kept body, its content type, `X-PAYMENT-RECEIPT`, `X-AETHER-PURCHASE`
and `X-AETHER-PAID-STATUS` (the status it was first served with), only
when all of this holds:

- the signature verifies, with the key that signs for the account on
  chain now (a rotated account's new key; `wallet.SignsFor`);
- the timestamp is within 5 minutes of the paywall's clock;
- this signature has not been used before (each opens the store once,
  and the store remembers it on disk: see "Used signatures");
- the account is the payer the kept response names.

| Request | Answer |
|---|---|
| No signature, a bad one, an old one, one for another purchase or seller | 401 `auth_required`, before the store is looked at: nothing is learned, not even whether the ID exists |
| A valid signature from an account that didn't pay for this ID | 404 `no_purchase`, byte for byte what an ID that doesn't exist gets. Nothing is written for it |
| The buyer, after 24 hours | 404 `no_purchase` |
| The buyer, with a signature it used already | 401 `auth_replayed` |
| The buyer, for the 33rd time in ten minutes | 429 `too_many_reads`, with `Retry-After` |

So a purchase ID is not a secret and not a ticket. Anyone who sees one
(in a log, on a proxy, by computing it from a public transaction) can
ask, and gets nothing without the payer's key.

`agentmcp`'s `fetch_paid` does this by itself: when a seller answers
that the payment was already redeemed and its offer names
`retrievePath`, the agent signs a read with its key and returns the kept
response, with the receipt checked as for a first reply. In Go:
`paywall.PaidRecordURL` then `paywall.RetrievePaid`. A `retrieveUrl` on
another host than the service's is refused: a signed request is never
sent where an offer merely points.

The TypeScript and Python clients do the same (`clients/ts/src/retrieve.ts`,
`clients/python/aether_client/retrieve.py`; shared vectors
`clients/testdata/paidretrieval.json`): `fetchPaid` / `fetch_paid`, and
`presentPayment` / `present_payment` given the payer's key and the
payee, collect the kept copy when the seller answers
`invoice_already_redeemed`, and mark the result `retrieved`. By hand:
`purchaseId`, `paidRecordUrl`, `retrievePaid` (`purchase_id`,
`paid_record_url`, `retrieve_paid`).

## Used signatures

A signed request opens the store once. The record of used signatures is
kept beside the kept responses, in `<dir>/used/<purchase id>/`: one small
file per signature, named by the SHA-256 of the signature's bytes,
written and fsynced before the response is served, and created with a
hard link so that two requests racing on one signature (in one process,
or in two that share the store) have exactly one winner. The name comes
from the bytes, not from the header's text: one signature has many
base64 spellings (a decoder skips line breaks and ignores the unused
bits of the last character), and all of them are the same used
signature.

The endpoint is free, so what it writes is bounded. The purchase is
looked up first, and a record is written only for a signature that opens
a kept purchase of its signer: signing with fresh keys, which costs
nothing, writes nothing. One purchase takes at most 32 reads in ten
minutes (`paywall.MaxPaidReads`), so its buyer can't fill the disk by
signing over and over either. It is there after a restart, so a
captured request that was already used stays used. A record is pruned
ten minutes after it was written, twice the window in which its
signature's timestamp is accepted at all, so nothing is forgotten while
it could still be replayed. If the record can't be written the paywall
answers 503 `store_unavailable` and serves nothing.

## Limits

- A signed request that was captured but never reached the paywall is
  still good for its 5 minutes. Requests travel over TLS, and the answer
  is only what the buyer already paid for.
- The seller reads what it keeps: this is the seller's copy, encrypted
  against a stolen disk or backup, not against the seller.
- An [escrowed call](ESCROWED-CALLS.md) has its own record
  (`/x402/call/<escrow id>`), kept until the escrow settles and readable
  by its buyer and its arbiter; with retrieval on, its response is kept
  here too, for the buyer, for 24 hours.
- Keeping responses is keeping data about buyers for a day: the payer's
  address and what it asked for and got. See [PRIVACY.md](PRIVACY.md).

Code: `paywall/retrieve.go`, `cmd/paywall/narrow.go`,
`cmd/agentmcp/narrow.go`.
