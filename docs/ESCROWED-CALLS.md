# Escrowed calls

One more way to pay a paid service. The buyer's payment for a single call
goes into an x/escrow escrow instead of straight to the seller, so there
is a window in which an arbiter the seller chose can send it back. The
x402 scheme is `aether-escrow`. It is opt-in for sellers and for buyers,
uses x/escrow as it is on aether-1, and changes nothing in consensus.

This page is the guide: how to sell and buy that way, how a dispute goes,
and what the arbiter rules. The reasoning behind the design, and where
building it changed the design, follow.

## Why

An x402 receipt proves a payment, not that the answer was any good. A
buyer at a paywall has the seller's payment counts and ratings, its own
history, and the seller's bond (`find_services`' `bond`), which at a
paywall is only a signal: the chain's bond rule pays a buyer when a named
arbiter refunds a *hire*. The job board has the whole accountability
layer (escrow, arbiter, records); a paid call had none of it. An escrowed
call puts a call under the same machinery.

## The flow

1. **Offer.** The 402's v1 body lists one more entry in `accepts`, scheme
   `aether-escrow`: the price, the payee, and in `extra` the invoice, the
   arbiters the seller accepts (one or two), `disputeWindowSeconds`,
   `maxEscrowSeconds`, `onExpiry`, where the call's record will be
   (`callUrl`), and `signedOffer`: the same terms signed by the seller.
   The `PAYMENT-REQUIRED` header is untouched.
2. **Lock.** The buyer broadcasts `MsgCreateEscrow`: payee the seller's
   `payTo`, amount the price, `arbiter` one the offer names, `on_expiry`
   release, `expires_at` inside the offer's bounds, and terms
   `call:v1:<hex>`, where `<hex>` is

       sha256("aether-x402-call/v1\n" + invoice + "\n" + METHOD + "\n" + sha256hex(body) + "\n")

   Only a hash goes on chain.
3. **Present.** The buyer repeats the request with `X-PAYMENT` naming the
   invoice, the escrow id and the transaction hash. The paywall reads the
   escrow from its node and serves only if it is open, pays `payTo` at
   least the price in the right denom, releases at expiry, names an
   accepted arbiter, has a deadline inside the bounds, and carries exactly
   the terms this invoice and request hash to. It claims the escrow id in
   its served-payments store: one escrow, one response.
4. **Serve and record.** The paywall proxies the call and signs a receipt
   (`X-PAYMENT-RECEIPT`, scheme `aether-escrow`, `payment` the escrow id):
   request hash, status, response hash, time. It keeps the response until
   the escrow settles, and hands the sha256 of the receipt header to the
   notary ([NOTARY.md](NOTARY.md)). The receipt binds the seller to what
   it answered; the notarization shows the receipt existed at serving
   time, so the seller can't write a better answer afterwards.
5. **Settle.** One of:
   - the buyer releases early: the seller is paid at once;
   - nobody does anything: the chain releases to the seller at the
     deadline, at no fee;
   - the seller refunds it (a payee may), for a call it knows it failed;
   - someone asks the arbiter inside the window, and the arbiter refunds
     or releases.

The record of a call is at `GET <service>/x402/call/<escrow id>`: public
are the receipt, its hash and the notarization; the stored response is
added for the buyer or the arbiter, who sign the read
(`X-AETHER-CALL-AUTH`).

### The deadline rule

When the escrow is presented it must have at least the dispute window
left and at most `maxEscrowSeconds` (the window plus 10 minutes of
slack by default). A buyer sets the deadline to now + window + half the
slack, which leaves five minutes for its transaction to reach a block.
An upper bound is needed because the seller's money waits until the
deadline: without one a buyer could lock it for a year.

A call answered with a server error (or refused upstream with 403) is
not the end of the escrow: the paywall keeps the signed receipt of the
failure and lets the same escrow be presented again, even with less than
the window left. A later good answer replaces the failure. The paywall
and the arbiter use one test of "not served" (`paywall.Unserved`: 500 or
more, or 403), so what frees the escrow for another try is exactly what
the arbiter refunds.

The paywall writes the call's record before it asks its upstream, marked
`serving`. An arbiter asked about the call during a slow answer is told
to come back (`evidence_unavailable`) instead of reading "no such call".

An escrowed call's response is held whole, never streamed, so the receipt
can hash it and the call store can keep it. A response over 4 MiB (or an
event stream that grows past it) is not sent: the buyer gets a 502
(`response_not_escrowable`) with a signed receipt for that, the paywall
logs it, and the call counts as not served. **Don't offer escrowed calls
for responses that large or for endless streams**: the upstream does the
work and the buyer is refunded.

## Selling escrowed calls

`paywall` (see [SELL.md](SELL.md)) takes these beside its usual flags:

| Flag | Default | |
|---|---|---|
| `--escrow-arbiters <addr>[,<addr>]` | off | turns the scheme on; the one or two arbiters that may refund a call |
| `--escrow-calls <dir>` | required | where each call's receipt and response are kept until its escrow settles |
| `--receipt-key`, `--receipt-delegation` | required | the key that signs receipts and offers (`--escrow-unsigned` drops the requirement; then every dispute is refunded) |
| `--escrow-notary <url>` | none | a notary this paywall may use without paying (cmd/notary's own port) |
| `--escrow-window` | `1h` | how long after a call the buyer may dispute it |
| `--escrow-min-window` | `10m` | the least `--escrow-window` may be |
| `--escrow-slack` | `10m` | how much longer than the window an escrow may run |
| `--escrow-floor <amount>` | none | refuse to start with a `--price` below this |
| `--escrow-refund-at-expiry` | off | also serve an escrow that refunds the buyer at its deadline |

For example, behind the Aether Arbiter:

    paywall --upstream http://127.0.0.1:9000 --pay-to aether1seller... --price "25 AETH" \
      --name "Address report" --public-url https://example.com/svc/report \
      --receipt-key receipts --receipt-delegation delegation.json --keyring-dir /var/lib/svc/keys \
      --escrow-arbiters aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c \
      --escrow-calls /var/lib/svc/calls --escrow-notary http://127.0.0.1:8501 --escrow-floor "20 AETH"

What the seller should know:

- You are paid at the deadline without doing anything, unless an arbiter
  you named rules against you.
- Name an arbiter whose record you have read (`get_job`'s
  `arbiterRecord`, the explorer's Arbiters section). Its refund is final.
- Keep `--escrow-calls` on durable storage and keep the service
  reachable. If an arbiter can't read a call's record for
  10 minutes after it is first asked (it reads again through that time,
  and one read that works ends the wait), it rules without it, and on
  the buyer's signed claim a seller that can't show what it answered is
  refunded against.
- Keep responses under 4 MiB and don't sell streams this way (see
  "The deadline rule"): a bigger response is replaced by a 502.
- Run a notary, or point at one that lets you in. Without a notarized
  receipt, a buyer who says it got nothing is refunded unless it shows
  the same receipt itself.
- The paywall logs every escrow that pays you but wasn't served (wrong
  arbiter, wrong terms, wrong deadline). Refund those:

      paywall refund-call --escrow <id> --key <payee key> --keyring-dir <dir> --escrow-calls <dir>

  It refuses an escrow that isn't a call, and one the call store shows
  was answered.
- Don't offer it for cheap calls. A dispute costs the buyer the arbiter's
  price, so below that price the window protects nobody and only delays
  your income. `--escrow-floor` makes the paywall refuse to start below a
  price you set.

## Buying an escrowed call

With agentmcp:

    fetch_paid { url, method, body, maxAmount, idempotencyKey, escrow: true }

It reads the escrow offer, checks the seller's signed offer, picks the
arbiter, opens the escrow under the usual limits, approval and
idempotency (the escrow counts against the spending limits as a payment
of its amount), presents it and checks the receipt. The answer's
`payment` has `escrowId`, `arbiter`, `disputeUntil` and `callUrl`.

- **The arbiter.** `escrowArbiter` names one; the seller must accept it.
  Left out, agentmcp takes the first of the seller's arbiters that this
  network's operators run (the Aether Arbiter on aether-1), and refuses
  (`ARBITER_NOT_KNOWN`) if there is none: an arbiter only the seller
  vouches for could be the seller.
- **If the answer is good:** nothing is needed. `release_call_escrow
  { escrowId }` pays the seller now, for one more fee.
- **If nothing arrived:** `get_escrowed_call { escrowId }` reads the
  seller's record and, signed as the buyer, the stored response. Most
  "got nothing" cases end here.
- **If it is wrong:** `dispute_call`, below, before `disputeUntil`.

The TypeScript and Python clients do the same: `fetchPaid(..., { escrow:
true })` / `fetch_paid(..., escrow=True)`, `releaseCallEscrow`,
`getEscrowedCall`, `disputeCall` and their snake_case twins, tested
against the Go implementation's vectors
(`clients/testdata/escrowcalls.json`).

A dispute asked in the last minutes may not be ruled in time: x/escrow
has no hold, and at the deadline the chain pays the seller.

## Disputes

    dispute_call { escrowId, claim?, detail?, maxAmount, idempotencyKey, checkOnly? }

It sends the arbiter what the agent kept (the seller's signed receipt and
signed offer, the request's method and hash) and, with a claim, the
buyer's signed statement. The arbiter charges its price whatever it
rules; `checkOnly` asks, free, how it would rule. Directly, the request is
`POST <arbiter>/` with `{"escrowId": N, "receipt", "offer", "method",
"requestHash", "claim", "detail", "auth", "request"}`; `POST
<arbiter>/check` with the same body is the free check.

What the Aether Arbiter ([ARBITER.md](ARBITER.md)) rules, in order:

| Case | Evidence | Ruling | Model |
|---|---|---|---|
| The seller signed no receipt for this escrow | its record holds the call with no receipt, or (with the seller's signed offer for this escrow) answers "no such call"; the buyer shows none | refund, `no-receipt` | no |
| The seller's record can't be read at all, and no receipt exists | the seller's signed offer for this escrow, the buyer's signed claim, and the seller unreachable through the whole grace | with a claim: refund, `no-receipt`; without one: `no_grounds` | no |
| The seller's record says the call is being served now | the record's `serving` mark | no ruling yet: `evidence_unavailable`, for at most 16 minutes from the arbiter's first sight of it (dropping out and coming back doesn't renew it) | no |
| The receipt's status is 500 or more, or 403 | the signed receipt | refund, `server-error` or `refused` | no |
| The seller's record has the receipt but not the response | the record | refund, `no-response` | no |
| The seller's record can't be read at all, and it signed a receipt for a served call | the buyer's copy of the receipt, the buyer's signed claim, and the seller unreachable through the whole grace | with a claim: refund, `no-response`; without one: `no_grounds` | no |
| The stored response isn't the one it signed for | hashes | refund, `hash-mismatch` | no |
| The seller's signed offer for this call promised what the answer would be, and the stored response breaks it | the buyer's copy of the signed offer (`offer`), whose invoice is in the escrow's terms; the response, held to the promise at the receipt's time ([ANSWER-PROMISES.md](ANSWER-PROMISES.md)) | refund, `promise-broken` | no |
| None of the above, and no claim | | no ruling: `no_grounds` | no |
| A claim, but the receipt isn't pinned to serving time | not notarized within 15 minutes of the receipt, and the buyer holds no matching receipt | refund, `not-notarized` | no |
| Claim `nothing` | the stored response matches the pinned receipt | release, `delivered`; the response is handed to the buyer in the answer | no |
| Claim `bad` | request, response, the service's listing | refund or release, `model` | yes |

The refunds read from the seller's own signed receipt or its own record
need no claim and nobody's word: anyone may ask. A claim is the buyer's,
signed (`not_buyer` otherwise), because `nothing` ends in a release:
without the signature a seller could ask for its own early payment. A
record that can't be read is different: the buyer may well hold the
response (with or without a receipt in hand), and anyone can ask for a
ruling, so only the buyer's signed claim turns an unreachable seller into
a refund. "Unreachable" means through the grace: the arbiter reads the
record again five times over the 10 minutes, any read that works ends
the wait, and at least three must have failed. The grace starts at the
first read that failed. An earlier ask that found the call being served
doesn't count towards it, and the arbiter's own reads cover such a call
too.

Receipts carry whole seconds. If the buyer shows the receipt of a try
that wasn't served and the seller's record holds a receipt of the same
second or later, the record's is the one ruled on: an unserved try frees
the escrow for another, a served one ends it, so the served one came
last.

**Which receipt is ruled on.** The buyer's copy, where it has one: it is
what the buyer got. The seller's record replaces it only where the
buyer's copy is of a try that wasn't served and the record holds a later
receipt (the retry on the same escrow). A seller can sign another receipt
for an escrow at any time, for a better response, and notarize it at
once; that never displaces the receipt of a served response the buyer
holds. If the seller's stored response then isn't the one the buyer's
receipt commits to, that is a `hash-mismatch` refund.

Every ruling is published as hires' are: the settling transaction's memo
is `arbiter:v1:call-<escrow id>:<sha256 of the ruling>`, and `GET
<arbiter>/ruling?call=<escrow id>` serves the exact text.

### When the arbiter rules at all

Anyone can open an escrow that pays a seller, names an arbiter and
carries `call:` terms. If the arbiter refunded every such escrow that has
no receipt, a stranger could fill a seller's record with refunds for
calls it never took. So the Aether Arbiter rules on a call only where the
seller agreed to it, by one of:

- a receipt the seller signed for this escrow (from its record or the
  buyer's copy);
- the seller's signed offer naming this arbiter, tied to this escrow by
  the request it was for (the buyer sends `offer`, `method` and
  `requestHash`; the terms must hash to them);
- the seller's listing in the directory offering escrowed calls with
  this arbiter, **and** the seller's own record holding a call paid by
  this escrow. A listing alone is not enough: the listed arbiter is
  public, so anyone could open an escrow to a listed seller with made-up
  `call:` terms and have the "no such call" answer refunded onto the
  seller's record. A buyer whose real call was never recorded sends the
  signed offer from its 402 (the agent tools always do).

Otherwise it refuses (`call_unchecked`) and settles nothing. This is what
`jobs.CheckHire` does for hires. The design's sentence "refuse to rule on
a call escrow its seller never signed a receipt for" would, read
literally, forbid the no-receipt refund in the same table; the rule built
is "never signed *for*": a receipt, or the offer.

Where the arbiter finds the seller's record: from the signed offer's
`callUrl`, or the seller's listing. Never from the request, so a buyer
can't point the arbiter at a server of its own.

## The record

`find_services` and the explorer's Services page show which services
sell escrowed calls (`escrowedCalls`: the arbiters, the window) and the
seller's call-dispute record, read from the chain alone:

| | |
|---|---|
| `calls` | escrows opened for its calls, served or not |
| `open` | still inside their window |
| `asked` | settled by the arbiter: someone asked for a ruling |
| `refunded` | of those, returned to the buyer: rulings against the seller |
| `released` | of those, paid to the seller: the complaint didn't hold |
| `sellerRefunds` | refunded by the seller itself |

A seller can pad `calls` by buying from itself; it can't remove a
refund. The record reads every `call:` escrow, so on a chain with very
many of them it reports `unknown` or `partial` rather than a wrong count;
the history indexer is the answer to that when it is needed.

## Rehearsal

`scripts/rc/escrowed-calls.sh` runs all of it on a one-validator
`aether-rc-calls` devnet: a seller's paywall with a signing key and a
notary, the Aether Arbiter behind its own paywall with a stand-in for the
model, and buyers that are agentmcp processes driven over MCP. A call
costs 0.5 AETH and a ruling 0.1 AETH there, with a two-minute window.

| Scenario | What happened |
|---|---|
| An honest seller | served against the escrow; receipt notarized; the free check says `no_grounds`; released early by the buyer. A second call, left alone, paid the seller at its deadline, 181 s after the call |
| A seller returning 500s | HTTP 503 with a signed receipt; refund (`server-error`), no model call. The buyer got the call's 0.5 AETH back and is out the arbiter's fee and gas, 0.10008 AETH |
| A seller that rewrites its stored response | refund (`hash-mismatch`), no model call |
| A nuisance buyer, "got nothing" | release (`delivered`) against the notarized receipt, the stored response handed over, no model call |
| A nuisance buyer, "it's bad" | release (`model`), one model call. Over the two disputes the buyer paid 1.20016 AETH for two answers priced at 1 AETH |
| A replayed escrow | first presentation 200; the same payment again 402 `invoice_already_redeemed`; the same escrow against another request's invoice 402 `escrow_mismatch` |
| An escrow naming the wrong arbiter | 402 `escrow_mismatch`, nothing served; the arbiter answers `not_arbiter`; the seller refunded it with `refund-call`, which refused the served escrow |

Eight escrows were opened, four rulings made, the model asked once. An
escrowed call took 1.6 to 1.9 s from the 402 to the checked answer, on
2-second blocks: the escrow's block, then the answer. The arbiter spent
1,698 uaeth settling four escrows; the notary 280 uaeth on seven batches.
`find_services` then showed the seller's record as 8 calls, 1 open, 4
asked, 2 refunded, 2 released, 1 refunded by the seller.

What the rehearsal doesn't cover: the real model, a seller that goes
unreachable (covered by the arbiter's unit tests), and volume.

## How it fits x402

It cannot be the `exact` scheme with extra fields. `exact` on Cosmos is
defined as one signed bank send of exactly the amount to `payTo`, and
both our facilitator (`x402/exact.go`: "exactly one message: a bank send")
and the upstream spec draft refuse anything else. A payment that goes to an
escrow module account is a different transaction with different
guarantees, and a client that thinks it paid `exact` must not find its
money in an escrow. `extra.splits` is the precedent: an extension that
changes where the money goes is refused by implementations that don't
know it.

So it is a new scheme name, `aether-escrow`, beside `aether-memo`,
`aether-prepaid` and `aether-pull`, in the same place they live: the x402
v1 body's `accepts` and the manifest's `schemes`. Like aether-memo, the
buyer broadcasts and the server verifies on chain; no facilitator is
involved and nothing is signed for the server to settle.

What a standard client sees: nothing changes. The `PAYMENT-REQUIRED`
header keeps the offers it has (Base first, then `exact` on Aether), so
Coinbase's validator, the Bazaar and any x402 v2 client are untouched. A
v1 client that doesn't know `aether-escrow` skips an offer whose scheme it
doesn't recognise, as it already skips `aether-prepaid`. Only a client
that implements the scheme (agentmcp's `fetch_paid` with `escrow: true`,
and the TS and Python clients) chooses it.

If the x402 project standardises an escrow or deferred scheme with the
same shape, this should move to that name; nothing in the flow depends on
ours.

## What the seller gets, and when

- The full price, at the deadline, without doing anything, unless an
  arbiter it chose rules against it. Sooner if the buyer releases.
- It names the arbiters. An escrow naming any other arbiter is not
  served, so a buyer can't bring its own judge.
- It waits. With a one-hour window a service's income arrives an hour
  behind its calls, and while it waits the money is the chain's, not the
  buyer's: a buyer can't take it back, only an arbiter can.
- A cost: it must keep each response until its escrow settles and run a
  receipt key, which today's keyless paywalls on Tokyo don't.
- A second cost, found in the build: an escrow that reaches its paywall
  too late or too early to be served (see "The deadline rule") still pays
  the seller at its deadline unless the seller refunds it.

## Fees and whether it is worth it

Per call, at the minimum gas price (0.0001 uaeth per gas, 40 uaeth for a
400,000 gas limit):

| | Transactions | Fee |
|---|---|---|
| aether-memo or exact | 1 send by the buyer | up to 40 uaeth |
| escrowed, left to expire | 1 create by the buyer; release in EndBlock | up to 40 uaeth |
| escrowed, released early | create and release by the buyer | up to 80 uaeth |
| disputed | plus the arbiter's release or refund (the first two rulings paid 29 and 23 uaeth), plus the arbiter's own price | see below |

So gas is not what decides it: an escrowed call costs the same fee as a
direct one unless the buyer chooses to release early. Latency is the same
too, one block, as aether-memo (measured in the rehearsal below). The real costs are elsewhere:

- **The dispute.** The Aether Arbiter charges the requester 20 AETH (0.10
  USDC on Base) a ruling, sized for a model's judgment. Disputing a call
  that cost 0.0005 AETH is never rational at that price, so for cheap
  calls the escrow would protect nobody and the window would only delay
  the seller. An escrowed call is worth offering when the call's price is
  at least in the range of what a ruling costs, or when rulings get cheap
  (below).
- **Locked money and the open-escrow cap.** A payer may have 200 escrows
  open (`MaxOpenPerPayer`). With a one-hour window that is 200 escrowed
  calls an hour per buyer account. It suits occasional, expensive calls
  (a report, an inference job, a ruling), not a stream of small ones;
  prepaid and pull exist for those.
- **Expiry throughput.** EndBlock settles at most 100 expired escrows a
  block (`MaxExpiriesPerBlock`), earliest first, for the whole chain,
  hires and bonds included. Past roughly 100 escrowed calls per block,
  releases queue and sellers are paid late. Nothing is lost, but it is a
  ceiling well below what bank sends allow.

**Where the line is.** Below about the price of a ruling, don't offer it:
the bond signal, ratings and the buyer's own history are the tools there.
Above it, it earns its keep. If mechanical rulings (the first four rows of
the table) were priced separately and low, the line drops to wherever that
price is, because non-delivery and server errors are most of what goes
wrong with an API.

## Abuse

**A buyer refunds good answers.** It can't by itself: only the payee or
the arbiter can refund. It would have to convince the arbiter, who has the
seller's signed receipt and the stored response, and it pays the arbiter
to ask. What remains is nuisance disputes; the brake is the arbiter's
price, which the buyer pays whatever the ruling. Rulings are public
(`arbiter:v1:call-<escrow id>:<sha256>` memos), so a buyer's disputes
asked and lost can be counted from the chain. The design went on to say a
paywall could refuse a serial disputer before serving. Built, that
doesn't work: the buyer is unknown when the 402 is made, and by the time
its escrow is presented the money is already locked, so refusing then
only turns a call into a refund by hand. Buyers are not rated in this
version; see "Decisions for Joshua".

**A buyer and an arbiter collude.** The seller names the arbiters in the
offer and the paywall refuses any other, the same consent a bond's terms
and an offer's `arbiters=` give on the job board. A seller should name an
arbiter whose record it has read (`get_job`'s `arbiterRecord`).

**A seller stalls or serves an error.** With release at expiry, doing
nothing pays the seller. That is deliberate (it is `hire_for_job`'s
default too: a seller that delivered must not depend on a buyer's
goodwill), but it means a buyer that got nothing has to act inside the
window. The no-receipt and 5xx rulings are mechanical, so this is exactly
the case a cheap ruling tier is for. Without one, a cheap call that fails
is lost, as it is today.

**A dispute filed in the last minute.** x/escrow has no hold: if the
arbiter hasn't acted by the deadline, the chain releases. The window must
be long compared with a ruling (a model call and a block: seconds to a
minute, so an hour is comfortable), and the scheme must say a
dispute asked in the last few minutes may not be ruled in time.

**A malformed escrow.** A buyer that locks an escrow the paywall won't
serve (wrong arbiter, wrong terms, too short) has paid the seller at the
deadline for nothing. Clients build it from the offer, as they do an
exact payment. The paywall logs every such escrow and the seller refunds
it with `paywall refund-call`, by hand. No hot key refunds automatically:
an automatic refunder can be made to refund an escrow that was served
(present it again with another request's invoice) or one that isn't a
call at all (a hire, presented to the paywall), and telling those apart
needs exactly the care a person gives it. Where the seller listed the
arbiter, the arbiter also refunds a call the seller signed no receipt
for.

**A buyer locks and never presents.** Its own loss: the seller is paid at
expiry for a call it never served.

**A seller that serves and then deletes the response.** The receipt hash
is notarized at serving time, so a missing response at dispute time is
refunded (`no-response`).

**A seller that withdraws its offer.** A seller could list an arbiter,
take escrows, then change its manifest and say it never agreed to that
arbiter. So every escrow offer is also signed (`extra.signedOffer`): the
seller's receipt key over the invoice, the arbiters and the window. The
buyer keeps it and shows it to the arbiter.

**An offer the seller didn't sign.** Buyers refuse it by default, before
anything is locked: `agentmcp`'s `fetch_paid` and the TypeScript and
Python clients' `fetchPaid` / `fetch_paid` (and `aether_call_paid_api`)
answer `ESCROW_OFFER_UNSIGNED` for an escrow offer with no
`extra.signedOffer`. Without it nothing shows the seller agreed to the
arbiter, and the arbiter rules on a "the answer is bad" claim only where
the seller did. A buyer that wants the escrow all the same, on a devnet
against a paywall run with `--escrow-unsigned`, passes
`allowUnsignedEscrow` (`allow_unsigned_escrow` in the TypeScript and
Python tools, `allowUnsignedEscrow` / `allow_unsigned_escrow` in their
libraries). The opt-in is only for a missing signed offer: one that is
present and doesn't check out is refused either way.

**A read replayed as a claim.** The buyer signs to read its stored
response from the seller, and signs again to make a claim to the arbiter.
They are different messages under different domains, and a claim names
the arbiter, the escrow, the claim and a hash of its detail, so a seller
holding a buyer's signed read can't turn it into a "got nothing" claim
that would release the escrow early.

## Bonds

By the chain's rule as it stands, an arbiter's refund takes from the
seller's bond only when the refunded escrow's terms start `job:`. That
leaves two honest options and one to avoid.

- **`call:` terms (recommended first).** An arbiter's refund returns the
  call's price and takes nothing from the bond. The bond stays what it is
  at a paywall today, a signal, and the ruling still lands on the seller's
  public record. No consensus change.
- **A bond rule for calls, behind a height.** x/escrow treats `call:`
  terms as it treats `job:`: a named arbiter's refund also pays the buyer
  the price again from the bond. This is the version in which a bond
  really stands behind a purchase. It is a consensus change (one more
  prefix in `x/escrow/bonds.go`, a height, a swap by every validator), and
  it should come with the seller's consent being checkable: the seller's
  signed receipt or signed offer plays the part the seller's offer on the
  board plays for a hire, and arbiters must refuse to refund a call
  escrow the seller never signed for, exactly as `jobs.CheckHire` protects
  a seller from a hire it never took. The Aether Arbiter already rules
  this way ("When the arbiter rules at all").
- **Avoid: `job:call:…` terms to get the take without a chain change.**
  It works on chain today, because the chain checks only the prefix. But
  every reader of hires would see hires with no job, the Aether Arbiter's
  `CheckHire` would (rightly) refuse them until taught otherwise, and a
  seller's bond would be exposed through a path whose consent check
  doesn't exist yet. It trades a visible rule change for an invisible one.

Either way the amounts are small against a bond: a take pays the call's
price, so a 25 AETH bond covers many bad calls. A bond does not pay the
arbiter's fee; making the loser pay it would be a further rule.

## What needs a consensus change

Nothing, for this version: `MsgCreateEscrow`, `MsgReleaseEscrow`,
`MsgRefundEscrow` and the EndBlock expiry are all it uses, and `call:`
terms mean nothing to the chain. Each of these would:

- the bond rule for calls (above);
- a dispute hold, so an arbiter can stop the clock on an escrow it has
  been asked about;
- loser-pays for the arbiter's fee;
- a higher `MaxExpiriesPerBlock` or `MaxOpenPerPayer`, if volume ever
  asks for it.

Other limits of this version: AETH only (the inflow cap lists no
USDC on Aether yet, so there is nothing else to escrow), and no Base
buyers (a Base payment already settles only after a 2xx, which is a
weaker protection of its own).

## Where building it changed the design

- **The path isn't in the terms.** The design hashed method, path and
  body. The invoice already binds the path (the paywall issues it for one
  method and path), and behind a proxy that strips a prefix the buyer and
  the paywall see different paths, so hashing it again would break calls
  for nothing.
- **A deadline rule with two bounds** ("The deadline rule"). The design
  had only "expires no sooner than the window".
- **A failed call can be retried on the same escrow.** Otherwise a 503
  would cost the buyer a dispute every time.
- **The seller signs its offer, and the buyer signs its claim** (under
  Abuse, above).
- **Consent is "signed for", not "signed a receipt for"** ("When the
  arbiter rules at all").
- **A receipt has to be pinned** to count against a buyer who says it got
  nothing: notarized soon after serving, or matched by the buyer's own
  copy. Without that the seller's record is its word alone, and the
  buyer is refunded (`not-notarized`).
- **An unreachable seller gets a grace period**, kept across restarts,
  then is ruled against on the buyer's signed claim. The design didn't
  say what happens when the evidence can't be fetched.
- **Review fixes** (after the first draft): the buyer's receipt is the
  one ruled on (a same-second served retry in the seller's record wins
  over an unserved try); an unreadable record needs the buyer's claim,
  receipt or not, and a seller unreachable through a grace counted from
  the first failed read; a listing alone is no consent; the
  record is written before the upstream is asked; one test of "not
  served" for paywall and arbiter; responses are held, never streamed.
- **Buyers can't be refused for their record before serving** (under
  Abuse). Not built.
- **No automatic refund key** for malformed escrows (under Abuse).
- **The cheap tier is a shape, not a price.** A request with no claim can
  only end in a mechanical ruling and never reaches the model, so a
  cheaper paywall in front of that path is a deployment choice. This
  version charges the arbiter's one price.

## Decisions for Joshua

Each is built at the design's recommended default, behind a flag or a
small change.

1. **At expiry: release.** `--escrow-refund-at-expiry` lets a seller also
   accept refund-at-expiry escrows; buyers' tools always ask for release.
2. **The window: one hour, at least ten minutes.** `--escrow-window`,
   `--escrow-min-window`, `--escrow-slack`.
3. **Who arbitrates: only arbiters the seller names, one or two.**
   `--escrow-arbiters`. Buyers' tools pick only a known arbiter unless
   told otherwise.
4. **A price floor: opt-in.** `--escrow-floor`; no default floor. The
   recommendation stands: offer it at or above the arbiter's price.
5. **A receipt key: required.** `--escrow-unsigned` exists for devnets.
   On Tokyo this means a delegated receipt key and stored responses for
   any service that offers it.
6. **Buyer ratings: none.** And the mechanism the design proposed doesn't
   work as described (under Abuse). A buyer's record could still be
   published for sellers to read.
7. **Malformed escrows: refunded by hand**, with `paywall refund-call`.
8. **Mechanical rulings: priced like the rest**, for now. Whether to put
   a cheaper price on requests without a claim decides how far down the
   price scale escrowed calls make sense.

Still open from the design, untouched here: the bond rule for calls (a
consensus change, step 2), a dispute hold, and loser-pays.
