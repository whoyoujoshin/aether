# Verified receipts

A verified receipt is a claim about Aether that you check yourself: "this
payment was made", "this hash was notarized", "this hire was released", "this
seller has a bond". You need one trusted header and any node, honest or not.
The node supplies data; the [light client](LIGHT-CLIENT.md) checks it against
what the validators signed.

It is in the TypeScript and Python clients (`aether-chain-client`), as
methods of `LightClient`. Nothing on the chain changed for it.

```ts
import { LightClient } from "aether-chain-client";

const light = await LightClient.create({ trust: { height: 300000, hash: "…" } }); // from a source you trust
const paid = await light.verifyPayment(txHash, { to: me, amount: 500n, memo: invoiceHash });
```

```python
from aether_client import LightClient

light = LightClient(trust_height=300000, trust_hash="…")   # from a source you trust
paid = light.verify_payment(tx_hash, to=me, amount=500, memo=invoice_hash)
```

## What you can check

| Call (TypeScript / Python) | What it proves |
| --- | --- |
| `verifyTx` / `verify_tx` | The transaction is in a block, at which height and time, and whether it succeeded. |
| `verifyPayment` / `verify_payment` | A successful transaction sent at least an amount to an address, with a memo and a sender if you name them. |
| `verifyNotarization` / `verify_notarization` | A [notary](NOTARY.md) receipt's hash is in the tree whose root a successful transaction by that notary anchored, at that height. |
| `verifyEscrowCreated` / `verify_escrow_created` | A successful transaction made escrows with these terms, and the ids the chain gave them. |
| `verifyEscrowSettlement` / `verify_escrow_settlement` | A successful transaction released or refunded an escrow, and who sent it. |
| `verifyEscrow` / `verify_escrow` | An escrow as the chain holds it now: open with its terms, gone, or never made. |
| `verifyJobOutcome` / `verify_job_outcome` | A [job board](JOBS.md) hire: who hired whom for which job and how much, and how it ended. |
| `verifyBond` / `verify_bond` | A seller's bond as the chain holds it now: how much, until when, and which arbiters can take from it. |

There are two kinds of refusal. A `LightClientError` means the node's
evidence doesn't hold up, or the node withheld it. A `ReceiptError` means
the evidence is sound and the claim is false: the transaction failed
(`tx_failed`), paid too little (`underpaid`), carries another memo
(`memo_mismatch`), and so on. Each has a `code`.

## How a transaction is proven

CometBFT puts two hashes in its headers that make this possible.

1. **The transaction is in the block.** A header's `data_hash` is the Merkle
   root of the block's transactions. The node's `/tx?prove=true` answer
   holds the transaction's bytes and a Merkle path. The client checks that
   the bytes hash to the hash you asked for, verifies the header at that
   height, and checks the path against its `data_hash`.
2. **Its result.** The header of the *next* block has `last_results_hash`,
   the Merkle root of the results of every transaction in the block. The
   client fetches the block's results (`/block_results`), checks them
   against the next verified header, and takes the one at the transaction's
   index.

So a result is known one block after the transaction. A transaction in the
node's newest block is refused with `result_not_final`; ask again a block
later (about six seconds).

**Only four fields of a result are hashed: the code, the data, and the two
gas numbers.** Events, the log, the info text and the codespace are in no
header. A node can serve any events it likes and nothing would catch it. So
nothing here reads events. What a transaction did is read from:

- **its own bytes**: the messages (who sends what to whom), the memo;
- **the result's code**: 0 means every message ran, anything else means none
  did;
- **the result's data**: each message's response, which is how an escrow's
  id is proven (`MsgCreateEscrowResponse`).

**One check beyond CometBFT's.** A Merkle path doesn't say how many
transactions the block has: the last of five has the same one-step path as
the second of two, and CometBFT's own `TxProof.Validate` accepts either. A
node could use that to pair a transaction with another transaction's result.
The client requires the path's count to equal the number of results, which
the next header fixes (`results_count_mismatch`).

## How state is proven

`verifyEscrow`, `verifyBond` and a hire with no settling transaction read
x/escrow's store with ICS-23 proofs against a verified header's app hash,
as balances are in the light client. All the values one call reads are
proven against the same header.

## What each claim means, exactly

**A payment.** The amount is the sum of the top-level bank sends in the
transaction to your address, in the denom you name (uaeth by default), from
the sender you name if you name one. This is what a paywall needs for the
`aether-memo` scheme and what an x402 seller needs after settlement:
`verifyPayment(tx, { to, amount, memo })`. One payment can still be shown to
two sellers: keep a record of the transaction hashes you have served, as
the paywall does.

**A notarization.** `valid` means all four hold: the path leads from the
hash to the root; the root's transaction is proven in a block at the
receipt's height, succeeded, and is a send from the notary to itself with
the memo `notary:v1:<root>:<size>`; the notary is one you trust (Aether's
own on aether-1 unless you pass a list); and the receipt is for the hash you
gave. It proves the hash existed by that block's time. It doesn't prove the
data is true or who made it.

**An escrow's outcome.** A release or refund succeeds only once and only
while the escrow is open, so a successful settling transaction is the
outcome. x/escrow lets only the payer or the arbiter release and only the
payee or the arbiter refund, so the sender tells you which party settled.

**A hire.** From the hire's transaction: buyer, seller, arbiter, amount, the
job's id (the terms `job:<id>`) and the escrow's id. With the post's
transaction: that the buyer posted the job and the spec's hash. With the
settling transaction: `released-by-buyer`, `released-by-arbiter`,
`refunded-by-seller` or `refunded-by-arbiter`. Without one, the chain's
state says `open` or `gone`.

**A bond.** An open escrow from the seller to the job board's keyless
address, with no arbiter, refunded at its deadline, with bond terms. The
amount is what it holds now, after anything an arbiter took.

## What is not proven

- **Everything the light client doesn't prove** ([LIGHT-CLIENT.md](LIGHT-CLIENT.md#what-it-doesnt-prove)):
  the trusted header is yours to get right; validators with over two thirds
  of the power can sign anything; consensus keys are ed25519.
- **Events.** No header commits to them. Whatever is known only from events
  is not proven here: an escrow settled by its deadline, a bond take's
  amount, a find's reward.
- **How an escrow ended at its deadline.** Deadline settlements run at the
  end of a block, with no transaction. The state shows the escrow is `gone`;
  it doesn't show which way the money went. It went the way the escrow's
  `onExpiry` says, unless someone settled it first, and that "unless" is the
  part not proven. A settling transaction, when there is one, proves it.
- **That a transaction doesn't exist.** A node can say it has no such
  transaction (`tx_not_found`). That is never proof of absence. Ask another
  node.
- **Some gone escrows.** x/escrow keeps index entries with empty values
  after its escrows, and ICS-23 can't prove a key absent next to an empty
  value. So "gone" can't be proven for an escrow when no escrow with a
  higher id is open (`unprovable_absence`). On a chain in use there almost
  always is one. An id the chain never gave out is decided from the next-id
  counter and has no such limit.
- **Sends inside other messages.** A bank send wrapped in an authz exec or a
  proposal is not counted as a payment. A multi-send isn't either.
- **Who a payment was for.** A payment proves money moved to an address with
  a memo. Binding it to one request is the memo's job (the invoice's hash).
- **The job board's listings.** Offers, deliveries and the board's records
  are read from transaction history, which a node can serve partly. A hire's
  money and outcome are proven; that the seller offered or delivered is not,
  unless you hold those transactions and check each with `verifyTx`.
- **The service a payment bought.** That is the seller's signed receipt
  (the paywall's), a different thing.
- **Spent only once.** A proof says a transaction happened. It doesn't say
  nobody has shown it to you before.
- **Old evidence still needs a fresh starting point.** The trusted header
  must be inside the trusting period (a day by default). From it the client
  walks back by header hashes to older blocks, one request each, at most
  2,000 blocks.

## What a lying node can and can't do

| The node… | Outcome |
| --- | --- |
| serves another transaction for the hash | `tx_hash_mismatch` |
| serves a path for another block or list | `data_hash_mismatch`, `invalid_tx_proof` |
| changes a result's code or data | `results_hash_mismatch` |
| passes a failed transaction off as a success | `results_hash_mismatch` |
| pairs the transaction with another's result | `results_count_mismatch`, `invalid_tx_proof` |
| serves another block's results | `wrong_height`, `results_hash_mismatch` |
| forges a header to fit | refused by the light client (`header_hash_mismatch`, `invalid_commit`, …) |
| changes a stored escrow or bond | `invalid_proof` |
| changes events or logs | nothing: they are never read |
| withholds an answer | `tx_not_found` or a network error: no claim is accepted |

## How it is tested

- **Shared vectors from the chain's own Go code**
  (`clients/testdata/receipts.json`, written by
  `clients/vectors/receipts_vectors_test.go`). A synthetic chain of 18
  blocks with three validators, a real SDK store, and x/escrow's real keeper
  and message server. Every expected answer comes from a reference verifier
  that composes CometBFT's `TxProof.Validate`, `ABCIResults.Hash` and light
  verifier, the SDK's proof runtime, and the `notary` and `jobs` packages;
  none is written by hand. 165 cases, honest and forged: a wrong data hash,
  a proof for another transaction, a result swapped, a failed transaction
  passed off as a success, events altered (accepted, and ignored), height
  mismatches, forged headers, tampered stored values. Both clients run every
  case and must give the same code and the same result.
- **A devnet**: `scripts/rc/verified-receipts.sh` runs a one-validator
  `aether-rc-receipts` chain with a payment, a payment that fails in its
  block, a notarization by `cmd/notary`, a bond, a job and three hires
  (released by the buyer, refunded by the arbiter with the bond paying, and
  open). Both clients then prove all of it from a header before any of it
  happened, and refuse the same node when it passes the failed payment off
  as a success. Run on 2026-12-26: 42 checks passed in each client.
- **Not yet checked against aether-1.**

## Code

- TypeScript: `clients/ts/src/txProof.ts` (inclusion and results),
  `clients/ts/src/receipts.ts` (payments, notary, escrows, jobs, bonds),
  methods on `LightClient` in `lightClient.ts`.
- Python: `aether_client/tx_proof.py`, `aether_client/verified_receipts.py`,
  methods on `LightClient` in `light_client.py`.
- A provider other than the RPC one needs two more methods: `txProof(hash)`
  / `tx_proof(hash)` and `blockResults(height)` / `block_results(height)`,
  each returning the RPC's answer as is.
