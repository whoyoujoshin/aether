# Upgrade: consensus hardening (aether-1)

**H = 521,280** (epoch 362; `gates.ConsensusHardeningHeight`), chosen by
Joshua on 2026-12-27 at tip 357,107: about 11:30 AM CST on Thursday
2027-01-07 at 5.86 s blocks (each 1% in block time moves it about three
hours; recompute the day before). **Abort line: 520,680** (H − 600, about
10:30 AM CST). Seven rules from the December 2026 consensus audit, and one
from audit pass 3 (IBC-1), share that one height; a test,
`TestConsensusHardening_OneHeight`, keeps their constants equal and
requires an epoch start (a multiple of 1,440). Rehearsal chains
(`aether-rc-*`) have every rule from block 1;
the retired testnet and other devnets never do.

Two fixes in the same binary have **no height** and take effect as soon
as a node runs it (see "No height" below). Because of them, the swap
should not wait for H: swap as soon as the release is out.

The base is `v1.0.32` (the founder's nodes run its `aetherd`,
`663ea1c4…99dc`). Nothing in this document has been run on aether-1.

| Rule from H | Constant (each defined as `gates.ConsensusHardeningHeight`) | Code |
|---|---|---|
| Exact seat totals: a boundary's powers add up to exactly 100,000,000 | `pow.ValidatorSetGuardHeight` | `x/pow/seats.go` (`exactSeats`) |
| The record of consensus keys holding power, and its backstop: no removal of a key CometBFT doesn't hold, no update that empties the set | `pow.ValidatorSetGuardHeight` | `x/pow/set_guard.go` |
| Evidence against a genesis validator's key whose miner has registered it but isn't seated yet removes the key (fresh chains; aether-1 has no such validator) | `pow.ValidatorSetGuardHeight` | `x/pow/evidence_heir.go` |
| The only active validator can't change its consensus key | `pow.ValidatorSetGuardHeight` | `x/pow/msg_server.go` |
| Bonds compare seller and arbiters as addresses, not strings | `app.BondAddressCompareHeight` | `x/escrow/bonds.go`, `app/bonds.go` |
| A recovered account signs nothing else in its recovery's transaction (AA-1) | `accountauth.RecoverKeyAloneHeight` | `app/rotation_ante.go`, `x/accountauth/recover_alone.go` |
| A rotation that applies drops the old key's pending recovery-set change (AA-2) | `accountauth.KeyChangeDropsPendingHeight` | `x/accountauth/stale_pending.go` |
| Governance reads only open proposals in EndBlock; a first deposit of at least a fifth of the minimum; size limits (GOV-1) | `governance.ProposalQueueHeight` | `x/governance/keeper.go`, `types.go` |
| Upper bounds on x/pow's `MsgUpdateParams` (GOV-2) | `pow.ParamBoundsHeight` | `x/pow/msg_server.go` |
| The recipient guard finds a transfer channel's escrow address in an index, not by reading every channel (audit pass 3, IBC-1) | `app.EscrowLookupHeight` | `app/escrow_lookup.go`, `x/inflowcap/escrow_index.go` |

## No height

- **Evidence fixes** (already on the founder's nodes): a double-signer's
  escrow is burned through governance's account, which may burn; a
  removal is scheduled only for a miner still active; CheckTx checks
  every lone native find; a proposer lets only valid finds compete.
- **A removal stays on the key the miner held** (`x/pow/removal_key.go`).
  A removal is scheduled in BeginBlock and sent in EndBlock for the key
  the miner has by then. If the miner registered another key in that
  block, the removal named a key CometBFT never held, CometBFT refused
  the block's updates, and every node stopped there. Now the removal
  becomes a revocation of the old key.

Neither changes a block that a binary without it can get past, so
neither needs a height: a node without them stops at such a block, a
node with them goes on. Until more than two thirds of the power runs
them, such a block still stops the chain.

## Why

- **Exact totals.** Each share was rounded down, so a boundary's total
  came out a few units short. A newcomer enters at exactly 10,000,000 and
  the downtime removal cap is a tenth of the total: 10,000,000 of
  99,999,997 is just over it, so a newcomer that never signed could not
  be removed in its first epoch. The missing units go to validators that
  already held power, never to a newcomer while anyone else can take
  them. A few units of rounding go to incumbents that proved their
  signing; a larger gap (a cut at the top-K limit) is shared by every
  incumbent in proportion, held ones too, so no one validator is handed
  all of it. A newcomer that the hold rule's own rounding left a few
  units over the entry limit is brought back to exactly the limit.
- **The backstop.** CometBFT refusing a block's validator updates stops
  every node for good. x/pow records the keys it has given power to and
  never returns an update CometBFT would refuse for the set's sake: a
  removal of a key not in the record is dropped, and removals that would
  leave no validator are withheld and tried again each block. Each
  emits `validator_update_withheld` (`reason` `holds_no_power` or
  `would_empty_the_set`) and an error-level log line.
- **The last validator's key.** Its old key would lose its power in that
  block and the new one has none until a boundary: an empty set.
- **Bonds.** The bond index files a bond under the arbiter's address,
  but the refund compared the strings, and bech32 has an upper-case
  spelling: such a bond was listed and never taken from.
- **AA-1.** A recovery's guardian signatures are public once broadcast.
  A thief holding the old key could put the recovery in a transaction of
  its own, signed by the account with the old key, followed by a grant
  or a new authenticator, which then ran after the recovery and outlived
  it.
- **AA-2.** A recovery-set change the old key scheduled stayed pending
  when the owner's rotation applied, and applied later under the new
  key.
- **GOV-1.** Anyone could submit proposals with no deposit, and every
  later block loaded every proposal ever stored.
- **GOV-2.** `beacon_rounds_per_block` is a number of SHA-256 rounds run
  in every block; a huge value would keep every node from finishing a
  block, and no proposal could undo it. A huge `bond_cooldown` overflows
  the escrow unlock height.

- **IBC-1.** To tell whether a 20-byte address is a transfer channel's
  escrow, the recipient guard read every transfer channel in state, on
  the sender's gas: about 239 gas per channel on every outgoing
  transfer. Anyone can open channels (about 72,000 gas each) and a
  channel is never deleted, so about 840 of them put a 400,000-gas
  transfer out of gas, and enough of them put any transfer past the
  block's gas limit. From H the guard reads an index kept in
  x/inflowcap's store, escrow address to channel ID: two reads for an
  escrow (its entry, then the channel itself to confirm) and two for an
  address that is none (no entry, then the marker that says the index
  is complete), whatever the number of channels. An entry is written
  in the transaction that creates a transfer channel
  (`MsgChannelOpenInit`, `MsgChannelOpenTry`), which costs that
  transaction about 3,000 gas more from H. Which addresses are allowed
  doesn't change. Gas used is part of a transaction's result, which is
  why this needs the height.

## What a binary without it does

No store is added and nothing halts at H. A binary without the release
agrees on every block below H and **stops at H itself**: block H's
BeginBlock writes the key record (`comet_key/…`, `comet_keys_seeded`)
and the escrow index (x/inflowcap `0x04…`, one key per transfer channel
in state, and the marker `0x05`), and its EndBlock builds governance's
open index (`open/…`, `open_index_built`), so the app hash of block H
differs. An old node executes block H, computes its own app hash, and
stops when block H + 1 is proposed carrying the chain's:

```
CONSENSUS FAILURE!!! err="precommit step; +2/3 prevoted for an invalid block: wrong Block.Header.AppHash.  Expected <its own>, got <the chain's>"
```

(a full node, or one that is catching up, logs `wrong
Block.Header.AppHash` without the first part.) Its process stays up and its RPC keeps answering at height H; it signs
nothing more. In the rehearsal (below) every old node stopped with H as
its last block. After H an old binary would also differ at every
boundary (exact totals), at any transaction one of the rules refuses,
and in the gas used by every outgoing transfer (IBC-1).

### The escrow index is written a bounded number of channels a block

BeginBlock is unmetered and runs on every node at once, and the number
of transfer channels in state at H is whatever anyone chose to make it:
opening one costs about 72,000 gas (about 7 uaeth at the minimum
price), and H is public days before it comes. Writing every channel in
block H was measured at 2.2 s and about 0.3 GB of extra heap for
100,000 channels and 30 s and 1.7 GB for a million
(`TestAudit3_IBC1_BackfillCost`, on a loaded 4-core machine), which
nodes capped at 2.4 to 3.4 GB would not survive, all of them in the
same block. So block H writes at most `EscrowBackfillPerBlock` (2,000)
entries, the next block the next 2,000, and so on (a cursor,
x/inflowcap `0x06`, carries the place); the marker is set in the block
that writes the last one. Measured that way, the slowest block took
0.05 s with 10,000 channels, 0.25 s with 100,000 and 2.3 s with a
million. Until then the
guard answers a miss by reading every channel, as it does today, so
which addresses are allowed is the same at every block. With the two
channels aether-1 has, plus strangers' up to 2,000, it is all done in
block H.

## Recovering a node that was left behind

A node that ran the old binary into H has applied block H the old way
and saved that state. To bring it back:

1. Stop it.
2. `aetherd rollback --home <home>` **with the new binary** (the old
   binary's rollback works as well): it takes the application and
   CometBFT's state back to H − 1 and keeps the blocks.
3. Start it on the new binary. It applies H again, the new way, and
   follows the chain.

Starting the new binary without the rollback does not work: the node
answers `wrong Block.Header.AppHash` again at once, because the state
it saved for H is the old binary's. Both orders were rehearsed.

A validator that was left behind signs nothing while it is down. From
460,800's rules a validator past the removal cap isn't removed for
downtime, so it keeps its power and blocks slow by its share; if those
left behind hold over a third between them, **blocks stop at H** until
enough of them are back. That is why the abort line exists.

## Rolling the release back

- **Before H:** the release behaves as `v1.0.32` on every block below H
  except for the two fixes with no height, which only matter in a block
  that would have stopped the chain anyway. A node can go back to its
  `.pre-hardening2` backup at any time before H with a plain restart.
  If H has to move, a new release with a later H (or "never") replaces
  this one before the abort line; nodes already swapped swap once more.
- **After H:** there is no way back to the old binary for a node that
  has applied H the new way, short of every node rolling back together,
  which is a halt-recovery matter (`docs/HALT-RECOVERY.md`) and only on
  Joshua's word. A problem found after H is fixed forward, in a new
  release behind a new height.

## Choosing H

H is an epoch start: a multiple of 1,440 (a test requires it). With the
tip at height T at time t and blocks b seconds apart (about 5.9; take
the average of the last 10,000 blocks):

```
time of H  =  t + (H − T) × b
epoch k starts at height 1,440 × k; one epoch is 1,440 × b ≈ 2 h 22 min
abort line =  H − 600   (about an hour before H)
```

A one percent error in b moves a date ten days out by about two and a
half hours, one epoch, so name H by height and give the time as an
estimate; recompute it the day before.

What H has to leave room for:

- the replay of aether-1's history with the release (below), before the
  tag;
- the tag, and the release checked against a clean build;
- the founder's four nodes swapped, then the outside validators: five
  operators, reached through #aether-signers, who need days, not hours;
- the abort line falling when Joshua and Gitty are both awake, and H
  itself not in the middle of the night for them;
- nothing else scheduled around it (a governance vote ending, an
  IBC listing).

And what argues for sooner: IBC-1 is open today (a few uaeth a channel
puts every outgoing transfer out of gas), and so is everything else in
the table until H.

## Before H

Builds run on a workstation, never on a node.

1. **Replay aether-1's history with the release** on a workstation
   (`scripts/replay/replay.sh`, from a copy of a full node's data served
   by `scripts/replay/serve-copy.sh`; `docs/REVIEW.md`, "Replaying
   history"). It must end `RESULT matches`. The release changes rules
   only from H, so any block of the past it executes differently is a
   bug in the release, found before it is tagged.
2. **Choose H** (above); set `gates.ConsensusHardeningHeight` in one PR
   with the date, the tip and the abort line. Announce it in
   #aether-signers with the release link.
3. **Release.** Joshua tags the merge; check its `aetherd` against a
   clean `scripts/rc/build-aetherd.sh` build, linux and windows.
4. **Swap, one node at a time, each checked before the next**
   (backups `.pre-hardening2`; check by the running binary's sha256,
   never by its path):
   1. Tokyo's public RPC node;
   2. Tokyo main;
   3. sync4;
   4. the outside validators, each on its own, as they report in
      #aether-signers with the sha256 they run;
   5. London last, while the others sign, with its powminer left alone.

   After each of the first three: its app hash at a fresh height equals
   London's. A swapped validator signs again within a few blocks; the
   release changes nothing below H, so mixed binaries agree until H
   (rehearsed: 330 blocks with three of four validators swapped).
   London restarts with `double_sign_check_height = 10`, which makes it
   exit and restart for a minute or two before it signs (as on 12-19
   and 12-22); blocks continue meanwhile if London holds under a third,
   so check its share first.
5. **Before the abort line:**
   - every node's running binary, by sha256;
   - **who has swapped, by power.** Add up the voting power of the
     validators confirmed on the release. Over two thirds confirmed:
     the chain crosses H whatever the rest do, and those left behind
     stop and recover as above. Under two thirds: see the abort line;
   - **CometBFT's set equals x/pow's active set.** The record starts
     from the active validators at H. Compare `/validators` with
     `aetherd q pow active-validators`: every consensus key in one must
     belong to an active validator in the other, with the same power. A
     key CometBFT holds that no active validator has would never be
     removable after H; a key an active validator has that CometBFT
     doesn't hold would let a bad removal through. If they differ, do
     not cross H: move it later and find out why;
   - no `MsgRecoverKey`, rotation or param-change proposal is being
     prepared by anyone to land around H (they behave differently on
     either side of it);
   - open proposals: any proposal in its deposit or voting period at H
     is indexed by block H's EndBlock; nothing to do, but note their
     ids to check afterwards;
   - **how many transfer channels are in state** (`aetherd q ibc
     channel channels --count-total --limit 1`, the total, on a full
     node). Up to 2,000 are indexed in block H; more take one block per
     2,000 (100,000: 50 blocks, about five minutes; a million: 500
     blocks, about 50 minutes), during which outgoing transfers still pay for the scan,
     as they do today. A sudden jump in the number before H is someone
     preparing for it: it no longer endangers block H, but say so in
     #aether-signers.
6. **Abort line: H − 600.** If the validators confirmed on the release
   hold under two thirds of the power, H does not stand: tag a release
   with a later H before the height comes, and have the swapped nodes
   swap to it (the founder's four first). With between two thirds and
   everything confirmed, H stands, and the operators not yet swapped
   are told their node will stop at H and how to recover it.

## After H

- App hashes agree on H − 10 … H + 10 across every node, and every
  validator that swapped signed them.
- Each node's log has, once, at H: `indexed transfer channels by escrow
  address channels=<n> height=<H>`, with n the number of transfer
  channels counted before H (with over 2,000: `indexing transfer
  channels…` lines first, and the `indexed` line some blocks later).
- At the end of H + 1,439 (the first boundary): the powers in
  `/validators` add up to exactly 100,000,000.
- No `validator_update_withheld` event in any block. Alert on that event
  and on the log line "validator-set guard:".
- Every proposal that was open at H still resolves at its deadline
  (`aetherd q governance proposal <id>`).
- A transfer out over `channel-0` (Osmosis) and one over `channel-1`
  (Injective) succeed. Their gas: the guard's check now costs a fixed
  3,100 to 3,700 gas (two reads), where the scan cost about 80 plus 320
  a transfer channel in state. With fewer than about ten transfer
  channels a transfer therefore uses up to some 3,000 gas **more** than
  before H; with more, less, by about 320 a channel. Either way it is
  inside the 400,000 default limit, and two transfers differ by a
  couple of thousand gas anyway.
- A send to a 20-byte address that is no escrow is still refused.
- A proposal with a first deposit under 5 AETH is refused
  ("a proposal's first deposit must be at least 5000000uaeth").
- Any node that stopped at H (`CONSENSUS FAILURE!!!`, tip stuck at H):
  recover it as above.

## Tests

- `app/set_guard_test.go`: `TestConsensusHardening_OneHeight`,
  `TestConsensusHardening_GatesFollowTheChain`,
  `TestBondAddressCompare_FromItsHeight`.
- `x/pow/set_guard_test.go`, `set_guard_internal_test.go`: the guard and
  exact totals, each against a real `cmttypes.ValidatorSet`, with the
  old behaviour asserted below the height.
- `x/pow/removal_key_change_test.go`: a removal by evidence or by
  downtime followed by a key registration in the same block.
- `x/pow/review_exact_seats_test.go`, `review_heir_evidence_test.go`,
  `review_register_gas_test.go`: the independent review's findings.
- `x/pow/param_bounds_test.go`, `app/gov2_pow_params_test.go`.
- `app/aa1_recover_piggyback_test.go`,
  `x/accountauth/aa2_pending_recovery_test.go`, `stale_pending_test.go`.
- `app/gov1_proposal_spam_test.go`.
- `app/audit3_ibc1_backfill_test.go`: a backfill that takes several
  blocks (the guard answers as the scan at every block of it, a channel
  opened in the middle is indexed at once), and the measurement of its
  cost at a thousand to a million channels.
- `gates/hardening_test.go`: the rehearsal height (below) moves the
  rules on `aether-rc-*` chains only, and only in a build that sets it.
- `app/audit3_ibc1_test.go`, `audit3_ibc1_rc_test.go`
  (`TestAudit3_IBC1_*`): gas flat in the number of channels from the
  height and exactly the old scan's below it; the height crossed with
  channels opened on both sides of it; the same addresses allowed and
  refused on both sides; the same gas on a restarted node; no entry left
  by a reverted or simulated channel open. The invariant
  `transfer-escrow-index` (the index is exactly the transfer channels)
  runs after every block of every `app` test.
- `app/audit_harness_test.go` with `FuzzMoneySequences`: a mirror of
  CometBFT's validator set fed every block's updates.

## Rehearsed on a devnet

`scripts/rc/hardening-crossing.sh` crosses the height on this machine
with the real previous release beside the new build
(2026-12-27, two runs; nothing on aether-1).

**How the height is made to apply as on aether-1.** On a rehearsal chain
(`aether-rc-*`) every rule of the release is on from block 1, so there
is no "before". A build made with

```
-ldflags "-X github.com/whoyoujoshin/aether/gates.rehearsalHardeningHeight=<N>"
```

moves the hardening rules, on `aether-rc-*` chains only, from block 1 to
block N (`gates.Hardening`). A release build leaves the variable empty
and is unaffected; aether-1 never reads it; a test holds both. The
previous release needs no change: it is the published `aetherd`
(`663ea1c4…99dc`), which on an `aether-rc-*` chain has every earlier
rule from block 1 and none of these, exactly as it has on aether-1
below H. So below N the two binaries must agree block for block, at N
the new one writes the release's state, and the old one stops, which is
what aether-1 will see at H.

**The mixed run** (`STRANGERS=2500`, N = 400): validators a, b, c, d at
25% each and a full node f, all started on the previous release; a
counterparty chain (`counterpartyd`) joined by `cmd/relayer` and relayed
by `cmd/outbound` and `cmd/inbound`.

- Before 400: two transfer paths opened (`channel-0`, `channel-1`) and
  an interchain-accounts controller channel left in INIT on its own
  port; 1 AETH out and 0.4 home (207,727 gas); a send to a 20-byte
  address refused (code 4). Then 2,500 transfer channels opened by
  `MsgChannelOpenInit` and left in INIT: a transfer with the usual
  400,000 gas ran out of gas (code 11), and one given enough used
  932,024. That is IBC-1 on a live network.
- a, b and c swapped one at a time (each signing again within two
  blocks); d and f stayed on the previous release. All five agreed on
  every block up to 399.
- At 400 the swapped nodes logged `indexing transfer channels …
  channels=2000 height=400` and at 401 `indexed transfer channels …
  channels=502 height=401`, and `validator-set guard: recorded the
  consensus keys holding power height=400 keys=4`. Blocks went on with
  three of four signing. d and f executed 400, and stopped at the
  proposal of 401: `CONSENSUS FAILURE!!! … wrong
  Block.Header.AppHash`, process up, last block 400.
- After: the index held exactly the 2,502 transfer channels and not the
  interchain-accounts one; a third path opened and its channel was
  indexed as it opened; transfers out and home over the old and the new
  channel at the usual 400,000 gas (209,223 and 209,469 used); the same
  20-byte send refused.
- Recovery: d by `aetherd rollback` with the old binary, then the new
  binary: signing again seven blocks later. f started on the new binary
  without a rollback: `wrong Block.Header.AppHash` again; then
  `aetherd rollback` with the new binary and a start: caught up.
  Both replayed 400 and 401 the new way (their logs show the index
  written) and all five nodes agree on the app hash of 399, 400, 401,
  402 and the tip. No invariant broke on any node (checked every block).

**The all-swapped run** (`SWAP="a b c d f"`, N = 300, no strangers):
all four validators and the full node swapped before the height, one at
a time. Block 300 was signed by all four, each node logged `indexed
transfer channels … channels=2 height=300` once, nobody stopped, the
index held `channel-0` and `channel-1` and then the third path's
channel, transfers and the refusal behaved as before the height
(209,211 gas for a transfer after, 207,733 before: the fixed lookup
costs a little more than a scan of two channels), and every node agreed
on every app hash checked.

**Not covered by the rehearsal:** a boundary under exact totals (the
devnet's validators register no keys, so its set never changes; the
unit tests and `FuzzMoneySequences` cover it); the governance, recovery
and bond rules exercised through real transactions around the height
(in-process tests only); validators of unequal power; Windows.
