# Upgrade: a block's finds are paid the same in any order (aether-1)

A consensus change after launch, reported by Venci (#aether-signers,
2026-12-19). From **H** (`FindSettleHeight`, `x/pow/find_settle.go`;
**not chosen yet**, "never" in the code until a release sets it) what a
native or merged find earns no longer depends on the order of the
block's transactions. **Abort line: H − 600.**

## Why

Each block takes one native find and one merged (AuxPoW) find, one slot
each. While both tracks are mining, a native find earns the reward less
the merged share (75%) and a merged find the merged share (25%); a track
mining alone earns the full reward. "Mining" means a find on that track
within the last 5 target block times.

`NativeReward` and `AuxReward` read whether the *other* track is mining
when their own transaction runs, and an accepted find marks its own track
as mining at once. So in a block where a quiet track resumes and both
tracks find:

| Order | Before H |
|---|---|
| merged, then native | 100% + 75% = **175%** of a reward |
| native, then merged | 100% + 25% = **125%** |

The proposer chooses the order. At most 0.75 of a reward is overpaid per
resumption. On aether-1 both tracks have been mining almost without a
break since 78,185, so this has seldom if ever happened (not checked against the chain's
history); it would
whenever the merged miner, or native mining, pauses for a few minutes
and then resumes.

## The rule from H

- A find is paid in its own transaction only what it earns whatever
  else lands in the block: native the reward less the merged share,
  merged the merged share. While the other track is mining, that is
  final.
- While the other track is quiet, the rest of the full reward is held
  (`find_topup/` in the store). The block's EndBlock pays it only if the
  other track is still quiet then, meaning no find on it landed later in
  the block; otherwise it is dropped. Either way the entry is cleared in
  the same block.
- So both orders pay 75% and 25% when both tracks find, and a track
  finding alone still earns the full reward. A lone find is paid in two
  parts, each with its own 15% treasury cut, so the split can differ by
  1 uaeth from one payment of the full reward.
- The find's transaction emits `pow_find` (`track`, `recipient`,
  `amount`, and `topup_if_alone` when a top-up is held); EndBlock emits
  `pow_find_topup` for a top-up it pays. Wallet history
  (`wallet.withFindTopUp`, Aether Pay) adds the top-up to the find's line
  unless the other track found at that height.
- A find's gas is unchanged: the payment it makes is the same kind as
  before; the top-up runs in EndBlock, which no transaction pays for.

## Why it's safe

- Nothing changes in a block with one find while the other track is
  mining, the common case on aether-1, apart from the `pow_find` event.
- The held top-up is written and cleared in the same block, so state
  between blocks is unchanged; the pow invariants hold
  (`app/find_settle_test.go` checks them through the real bank).
- A top-up that fails to pay is logged and dropped, never minted, so
  EndBlock can't fail. Its recipient was already paid by the same find's
  transaction, so in practice it pays.

## Checked

- `x/pow/find_settle_test.go`: every combination of quiet and mining
  tracks in both orders pays exactly one reward (75% and 25%); a lone
  find on either track is topped up to the full reward at EndBlock and
  nothing is paid twice; no top-up is held while the other track mines;
  the events; before H the old rule's 175% is reproduced; on aether-1 it
  starts at H.
- `app/find_settle_test.go`: a lone native find on a rehearsal chain,
  through FinalizeBlock and the real bank, ends its block with the full
  reward less 15% and every invariant holding. It fails with EndBlock's
  `SettleFinds` call removed (3.1875 instead of 4.25 AETH).
- `wallet/find_topup_test.go`: the history line with and without the
  other track's find, a failed one, an unreachable node.
- `x/pow`, `app` and `wallet` suites.

## Steps

As for every aether-1 consensus change. Builds run on a workstation,
never on a node.

1. **Choose H** (Joshua): far enough out for every validator,
   outside ones included, to swap before H − 600.
2. **Release:** a PR sets `FindSettleHeight` to H; Joshua tags its merge.
3. **Build** the tag with `scripts/rc/build-aetherd.sh`, linux and
   windows, and compare sha256 with the release's `aetherd`.
4. **Swap the non-validators first, one at a time:** Tokyo's RPC node,
   Tokyo's main node, sync4. After each, check that it follows the
   chain's app hash.
5. **London**, while the others sign; then the outside validators, each
   by its operator.
6. **Check** each node's running binary by sha256 before the abort line.

An older binary agrees on every block until the first find at or after
H made while the other track is quiet (while both mine, the two pay the
same), and stops there with an app-hash mismatch: it pays the full
reward at once and writes no `find_topup/` entry. To recover a node that stopped that way:
on the old binary, run `aetherd rollback --home <home>` once, then start
the new one.

Credit: Venci, who found it.
