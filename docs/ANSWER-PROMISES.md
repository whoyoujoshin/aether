# Answer promises

A seller can state, in the offers it already signs, three plain things
about a paid answer, and its paywall then refuses to charge for an
answer that breaks them:

- it is **not empty**;
- it is JSON holding **these fields**;
- it is **fresh**: one of its fields is a time, no older than a bound.

Built 2026-12-29. Off unless a seller turns it on. Not a consensus
change; `aetherd` doesn't change. Go only so far (see "Limits").

A promise says nothing about whether the answer is *right*. That stays
with the buyer's judgment and, for an [escrowed call](ESCROWED-CALLS.md),
the arbiter's.

## Turning it on

```bash
paywall ... --receipt-key <name> --keyring-dir <dir> \
  --promise-nonempty \
  --promise-fields price,quote.pair \
  --promise-fresh asOf=60s
```

| Flag | Promise |
|---|---|
| `--promise-nonempty` | the answer has a body, and it isn't JSON `null`, `""`, `{}` or `[]` |
| `--promise-fields a,b.c` | the answer is a JSON object in which each field is present and not null; a dot steps into an object |
| `--promise-fresh field=age` | `field` holds the time the answer's data is from (RFC 3339, or unix seconds or milliseconds), and it is no older than `age` (whole seconds) when the answer is given. A time more than 5 minutes in the future is not fresh either |

Any one of the three is a promise. It needs a signing key:
`--receipt-key` or `--offer-receipt-key`. A promise only covers answers:
a response that isn't 2xx is a failure, with its own rules.

## Where the promise is signed

No new signature. The promise rides in the two offers a paywall signs
already:

- **The standard x402 offer** (`--offer-receipt-key`,
  [X402-OFFER-RECEIPT.md](X402-OFFER-RECEIPT.md)): each JWS offer's
  payload gains `answer`, e.g.
  `{"nonEmpty":true,"fields":["price"],"freshness":{"field":"asOf","maxAgeSeconds":60}}`.
- **The escrow offer** (`extra.signedOffer` of an `aether-escrow` offer,
  signed with `--receipt-key`): it gains `answer`, and its signed message
  one more line, `answer:<hash>`, the hex SHA-256 of
  `aether-x402-answer-promise/v1`, then `nonEmpty`, the fields joined by
  commas, the freshness field and its bound, a line each.

An offer with no promise signs exactly the bytes it did before.

The 402 also names the promise in the clear (`extra.answer` on every
offer) and the manifest does (`answer`), so a buyer can read it without
parsing a JWS. Those copies bind nobody: `paywall.OfferPromise` (Go)
returns the promise only if a signed offer carries the same one, and
refuses a 402 whose plain promise is weaker than, different from, or
missing from what was signed.

## What happens to a broken promise

1. **The seller's paywall doesn't serve it.** The upstream's answer is
   held, checked, and if it breaks the promise the buyer gets instead:

   ```
   HTTP 502
   {"error":"promise_broken","reason":"stale","field":"asOf","message":"..."}
   ```

   Reasons: `empty`, `not_json`, `missing_field`, `no_timestamp`,
   `stale`. The broken answer itself is not sent.
2. **The buyer doesn't pay for it.** A 502 is "not served" in every
   scheme: an `aether-memo` or `exact` payment may be presented again, a
   prepaid charge is put back, a pull charge is taken off, a Base USDC
   authorization is never settled, and an escrowed call's escrow may be
   presented again.
3. **One free retry.** Presenting the same payment again is the retry.
   `agentmcp`'s `fetch_paid` does it once by itself (after 2 s); if the
   second answer breaks the promise too it reports the 502 and says the
   payment is not used up: calling `fetch_paid` again later with the same
   `idempotencyKey` presents it again, without paying again.
4. **An escrowed call counts as unserved.** The receipt the paywall
   signs for it says 502, which the arbiter refunds as a server error
   (`server-error`), with no claim and no model, and which the seller's
   own `paywall refund-call` accepts.

A seller whose service answers against its promise *without* this
paywall's check (another implementation, or a promise changed between
the offer and the call) is still held to it for escrowed calls: given
the signed offer (`{"escrowId": ..., "offer": "<extra.signedOffer>"}`),
the Arbiter checks the response the seller's own record shows, under the
seller's own receipt, against the promise at the time the receipt was
signed, and refunds a broken one (`promise-broken`). The offer must be
the one for that call: its invoice is in the escrow's terms.

A buyer holding an answer can check it itself:
`promise.CheckAnswer(status, body, time.Now())`.

## What a promise costs the seller

- Every paid response is held whole before it is sent, so nothing is
  streamed, and a response over 4 MiB is answered 502
  (`response_not_escrowable`) instead.
- The upstream is asked without `Accept-Encoding`, so the check reads
  plain bytes.
- A stale or empty upstream now costs the seller the sale rather than
  the buyer the price. That is the point.

## Limits

- **Go only.** `paywall`, `agentmcp` and the Arbiter read promises. The
  TypeScript and Python clients don't yet: they ignore `answer` in a JWS
  offer, and they will fail the signature check of an *escrow* offer
  that carries a promise (its signed message has the extra line). Until
  they are updated, a seller that sells escrowed calls to those clients
  should leave promises off.
- The freshness clock is the seller's field against the paywall's clock;
  a seller that writes "now" into a stale answer keeps the letter of the
  promise. That is a bad answer, which is what escrowed calls and the
  Arbiter's judgment are for.
- The standard x402 offer's key is tied to the payee by the
  `X-OFFER-RECEIPT-KEY` authorization, which arrives with a paid
  response, not with the 402. A buyer that wants the tie before paying
  pins the key from an earlier purchase.

Code: `paywall/promise.go`, `paywall/receipt.go`, `arbiter/calls.go`,
`cmd/paywall/narrow.go`, `cmd/agentmcp/narrow.go`.
