# Upgrade: CometBFT v0.38.27 (GHSA-xhmq-g59g-c4cv), aether-1

A rolling binary swap with **no upgrade height**: every node moves from
CometBFT v0.38.26 to v0.38.27 one at a time. Reported by Venci.

## Why

A block's time is the weighted median of the timestamps in the commit it
carries. Up to v0.38.26 the median was the first time whose weight
reached half of the votes counted, and nil precommits counted. So a set
of times holding exactly half could pick the median, and with a
minimum-quorum commit a validator with **under a third of the power**
could set the next block's time and halt the chain
([GHSA-xhmq-g59g-c4cv](https://github.com/cometbft/cometbft/security/advisories/GHSA-xhmq-g59g-c4cv)).

v0.38.27 (`types/time/time.go`, `state/state.go`, `state/validation.go`):

- the median must be **strictly more than half** of the weight;
- only **commit** precommits count; nil and absent votes don't;
- a v0.38.27 node **accepts either** time when it validates a block (the
  new one, or the one v0.38.26 would compute), so it replays the old
  chain, syncs from genesis, and follows v0.38.26 proposers;
- a v0.38.27 proposer always uses the new time.

Aether's own rule that a nil precommit counts as signed (`x/pow`,
`NilSignedHeight`) is the app's liveness and signing-proof bookkeeping
and is unchanged; this is only CometBFT's block time.

## What a mixed set does

The two versions agree on every block until a nil precommit moves the
median; then they work out different times. A v0.38.27 node accepts
either; a v0.38.26 node only its own. So:

- **While v0.38.27 holds under two thirds of the power:** a v0.38.26
  validator prevotes nil on a v0.38.27 proposer's block whose time it
  disagrees with ("invalid block time"), that round fails and the next
  proposer tries. Some blocks come late; nothing stops.
- **Once v0.38.27 holds over two thirds:** such a block commits without
  the old nodes, and **every v0.38.26 node stops** at the first one. Its
  consensus logs `CONSENSUS FAILURE!!!` ("+2/3 prevoted for an invalid
  block: invalid block time", or "+2/3 committed an invalid block" when
  it only sees the commit; `consensus/state.go`) and stops, while the
  process keeps running and answering RPC at the old height: nothing
  restarts it. That includes full nodes, so Tokyo's public RPC node,
  Tokyo main and sync4 swap **before** London, and so does every
  outside node anyone runs. A stopped node starts again on the new
  binary with no rollback (it accepts either time).

So this is a consensus upgrade with no fixed height: the moment is when
the new version passes two thirds of the power. Aether's validators
precommit nil often, so the first such block comes within minutes. Do
it in one announced window, not over days, and nobody swaps back once
it's past two thirds.

**Rehearsed** with `scripts/rc/cometbft-swap.sh`: four operators on an
`aether-rc-cbft` devnet, one precommitting nil often, swapped two, then
three, then four:

| Stage | Nodes on v0.38.27 | Blocks | After round 0 | Nil votes in commits | Mean / longest gap | Old nodes' refusals |
|---|---|---|---|---|---|---|
| 0 | none | 79 | 3 | 20 | 2.4 s / 4.7 s | 0 |
| 1 | a, b (36% of the power) | 45 | 39 | 0 | 4.4 s / 4.8 s | 0 logged |
| 2 | a, b, c (71%) | 41 | 21 | 5 | 4.6 s / 10.1 s | d: 2, then stopped |
| 3 | all four | 85 | 0 | 35 | 2.3 s / 2.5 s | 0 |

- In stage 2 the old node d refused a v0.38.27 proposer's block at 217
  ("invalid block time", 1.6 ms apart), then logged `CONSENSUS FAILURE!!!
  ... +2/3 prevoted for an invalid block` and froze at 216 with its
  process still up. Started on v0.38.27 it signed again at 246, with no
  rollback.
- Stage 1's late rounds are mostly the nil voter (c) holding over a
  third of the power: a round it precommits nil in can't commit. An
  earlier run with the nil voter at 20-27% had 3 of 81 blocks late in
  the mixed stage, the old nodes refusing 5 proposals.
- All four nodes ended on the same app hash (2CEF82A97DD7 at 333), a
  fresh v0.38.27 full node synced every block from genesis with no
  errors and the same app hash, and no invariant broke (every node
  checks them every block).

## Order

Validator safety rules as in `CLAUDE.md` (one node at a time, only while
the others sign).

1. Announce the window in #aether-signers with the release and its
   sha256, and that every node, validators and full nodes, must run it:
   an old node stops once the new version passes two thirds.
2. Tokyo's public RPC node, Tokyo main, sync4 (full nodes first, so the
   public endpoints never stop).
3. Outside validators, each in turn in the window.
4. London last.
5. Anyone who missed it: their node's consensus will have stopped with
   `CONSENSUS FAILURE!!!` (its RPC still answers, at the old height);
   start it on the new binary.

## Check each node

- The running binary's sha256 is the release's `aetherd`.
- It signs (validators) or keeps up with the tip (full nodes).
- No "invalid block time" or "CONSENSUS FAILURE" lines in its
  journal after the swap.

## After every node runs it

- Blocks at their usual pace; no more "invalid block time" lines.
- No state changed, so nothing else to check.
