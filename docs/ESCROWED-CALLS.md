# Escrowed calls (design, not built)

A design for one more way to pay a paid service: the buyer's payment for a
single call goes into an x/escrow escrow instead of straight to the seller,
so there is a window in which an arbiter can send it back. Nothing here is
implemented. It ends with a recommendation and the questions that are
Joshua's to answer.

## Why

An x402 receipt proves a payment, not that the answer was any good. Today a
buyer at a paywall has three things to go on: the seller's payment counts
and ratings, its own history, and, since this change, the seller's bond
(`find_services`' `bond`, a paywall's `extra.aether.bond`). The bond is
only a signal there: the chain's bond rule pays a buyer when a named
arbiter refunds a *hire* (an escrow with `job:` terms), and a direct
payment to a paywall is not an escrow at all. The job board has the whole
accountability layer (escrow, arbiter, bond take, records); a paid call has
none of it. An escrowed call is the smallest step that puts a call under
the same machinery.

## The flow

Everything below uses x/escrow as it is on aether-1.

1. **Offer.** The 402 lists one more way to pay, beside the ones it has:
   the price, the payee, the arbiters the seller accepts (one or two
   addresses), the dispute window in seconds, and an invoice, as
   aether-memo has.
2. **Lock.** The buyer broadcasts `MsgCreateEscrow` itself:
   - payer the buyer, payee the seller's `payTo`, amount the price;
   - `arbiter` one of the arbiters the offer names;
   - `expires_at` now plus the window, `on_expiry` release;
   - `terms` naming the call: `call:v1:<hex>`, where `<hex>` is the
     SHA-256 of the invoice and the request's digest (method, path, body
     hash, as receipts already hash them). 72 bytes of the 256 allowed.
     Only a hash goes on chain, as with aether-memo's memo.
3. **Present.** The buyer repeats the request with `X-PAYMENT` naming the
   invoice, the escrow id and the transaction hash. The paywall reads the
   escrow from the node and serves only if it is open, pays `payTo` at
   least the price in the right denom, releases at expiry, names an
   accepted arbiter, expires no sooner than the window promised, and
   carries exactly the terms this invoice and request hash to. It claims
   the escrow id in the served-payments store, as every scheme claims its
   transaction, so one escrow buys one response.
4. **Serve and record.** The paywall proxies the call, then signs a
   receipt (the existing `--receipt-key` receipt, with `payment` the
   escrow id): request hash, status, response hash, time. It keeps the
   response body until the escrow settles and hands the receipt's hash to
   the notary ([NOTARY.md](NOTARY.md)) in its next batch. The receipt
   binds the seller to what it answered; the notarization proves that
   answer existed before any dispute, so the seller can't write a better
   one afterwards.
5. **Settle.** One of:
   - the buyer releases early (`MsgReleaseEscrow`): the seller is paid at
     once;
   - nobody does anything: the chain releases it to the seller at the
     deadline, in EndBlock, at no fee;
   - the seller refunds it (a payee may): for a call it knows it failed;
   - the buyer asks the arbiter inside the window, and the arbiter
     releases or refunds.

### What the arbiter rules on

The evidence is fixed by step 4, and most cases need no judgment:

| Case | Evidence | Ruling |
|---|---|---|
| The seller has no receipt for this escrow id | the paywall's `GET /x402/call/<escrow id>` answers 404, or with a receipt whose hashes don't match the terms | refund, mechanical |
| The receipt's status is 500 or more | the signed receipt | refund, mechanical ([REFUNDS.md](REFUNDS.md) already treats this as a failed paid call) |
| The buyer says it got nothing | the seller's stored response matches the notarized receipt | the arbiter passes the response to the buyer and releases, mechanical |
| The stored response doesn't match its own receipt | hashes | refund, mechanical |
| The answer was delivered and is wrong or useless | request, response, the service's manifest and bazaar description | a judgment, as the Aether Arbiter makes for unchecked jobs ([ARBITER.md](ARBITER.md)) |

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
that implements the scheme (agentmcp's `fetch_paid` with something like
`escrow: true`, then the TS and Python clients) would choose it.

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
too, one block, as aether-memo. The real costs are elsewhere:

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
price and the buyer's own record. Rulings are already public
(`arbiter:v1:<job>:<sha256>` memos); the same memo for calls gives each
buyer a count of disputes asked and lost, which a paywall can check
before serving an escrowed call and refuse a serial disputer.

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
deadline for nothing. Clients must build it from the offer and check it
before broadcasting, as they do an exact payment; the seller should refund
such escrows, which needs its payee key or a hot key allowed only to
refund.

**A buyer locks and never presents.** Its own loss: the seller is paid at
expiry for a call it never served.

**A seller that serves and then deletes the response.** The receipt hash
is notarized at serving time, so a missing response at dispute time is
the no-receipt case: refund.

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
  signed receipt naming the escrow id plays the part the seller's offer on
  the board plays for a hire, and arbiters must refuse to refund a call
  escrow the seller never signed for, exactly as `jobs.CheckHire` protects
  a seller from a hire it never took.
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

Nothing, for the first version: `MsgCreateEscrow`, `MsgReleaseEscrow`,
`MsgRefundEscrow` and the EndBlock expiry are all it uses, and `call:`
terms mean nothing to the chain. Each of these would:

- the bond rule for calls (above);
- a dispute hold, so an arbiter can stop the clock on an escrow it has
  been asked about;
- loser-pays for the arbiter's fee;
- a higher `MaxExpiriesPerBlock` or `MaxOpenPerPayer`, if volume ever
  asks for it.

Other limits of the first version: AETH only (the inflow cap lists no
USDC on Aether yet, so there is nothing else to escrow), and no Base
buyers (a Base payment already settles only after a 2xx, which is a
weaker protection of its own).

## Recommendation

Build it in two steps, and only the first now.

1. **`aether-escrow` with `call:` terms, opt-in, for services priced at or
   above a floor the seller sets (suggested default: the Aether Arbiter's
   price).** A paywall flag naming the arbiters and the window (default
   one hour), a receipt key required, `fetch_paid` learning to pay it and
   to release early, and the Aether Arbiter learning the five rulings in
   the table, the first four without a model. No chain change. Offer it
   first on the Arbiter-priced services, where a bad answer costs enough
   to dispute. Rehearse on an `aether-rc-` devnet with a cheating seller
   and a nuisance buyer, as `scripts/rc/arbiter.sh` and the agent-economy
   runs did for hires.
2. **The bond rule for calls, later, as its own consensus release**, once
   step 1 has real disputes behind it and the consent check (the signed
   receipt) has been exercised by arbiters.

Don't build it for cheap calls. At today's prices most paid services cost
less than any ruling could, and for them the change in this PR (the bond
and the takes shown at the point of purchase) is the accountability that
fits.

## Open questions for Joshua

1. **A cheap tier for mechanical rulings.** Should the Aether Arbiter rule
   no-receipt, server-error and hash-mismatch disputes at a much lower
   price than a model's judgment (they cost it one fee and no model)? This
   decides how far down the price scale escrowed calls make sense.
2. **The default at expiry.** Release (the seller is protected, the buyer
   must act) is recommended and matches hires. Is that the right default
   for calls too, or should a buyer be able to ask for refund-at-expiry
   and sellers choose whether to accept it?
3. **The window.** One hour by default, a minimum of ten minutes, set by
   the seller within bounds the scheme fixes?
4. **Receipt keys on Tokyo.** aether-1's own services hold no key today.
   Escrowed calls need a receipt key (delegated, so the payee key stays
   on your PC) and stored responses. Acceptable for the services that
   would offer it?
5. **Refunding malformed escrows.** A hot key limited to refunding the
   payee's incoming call escrows, or by hand?
6. **Buyer records.** Publish a buyer's dispute record (asked, lost) and
   let paywalls refuse serial disputers, or keep buyers unrated?
7. **The bond rule for calls.** Wanted at all, and if so, as its own
   height after step 1, with the take equal to the call's price as for
   hires?
8. **Who else arbitrates.** The design lets a seller name any arbiter.
   Is the Aether Arbiter the only one offered at first?
