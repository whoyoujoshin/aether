# The seat rule

**Status:** live. On `aether-1` the seat rule is on from block 1. On the
retired testnet it switched on at block **396,000**
(`SeatRuleActivationHeight`, `x/pow/seats.go`); the upgrade runbook is
`docs/UPGRADE-SEAT-RULE.md`. This is phase 0 of `docs/MAINNET.md`.

## Why

Under the rule that ran on the testnet before 396,000:
- A miner's work is the number of native submissions it got accepted.
- One accepted submission and a consensus key qualify it for a seat.
- With 21 or fewer qualified miners, every one is seated.
- Every seat has equal power.

With today's four miners, 9 accounts with one submission each in an epoch
(about 6% of the native hash) would hold 9 of 13 seats, over two thirds.
That is enough to sign headers that IBC light clients accept
(`docs/MAINNET.md` §1). Three accounts are enough to halt the chain.

## The rule

From the activation height, at each epoch boundary:

1. **Seat work is hashes proved.**
   - Every accepted submission adds the difficulty it had to meet to its
     miner's seat work for the epoch. A native submission adds the native
     difficulty recorded at the height it builds on.
   - An AuxPoW submission adds the AuxPoW difficulty, credited to the reward
     address it commits to, not the account that relayed it. **Not on a
     fresh chain (aether-1, aether-rc-\*):** there merged work earns its
     reward but no seat work until `FreshMergedSeatWorkHeight`, which is
     "never" until an upgrade sets it (see "Merged work on mainnet" below).
   - Both tracks measure difficulty in expected scrypt hashes (a hash must be
     below 2^256/difficulty on each), so they add up directly.
2. **The window is three epochs.** Seat work is summed over this epoch and
   the two before it (about 7 h at 6-second blocks). Work older than that is
   deleted.
3. **Qualifying.** An address needs a consensus key, no ban, and at least
   **1%** of all the window's work. The total includes work by addresses that
   don't qualify, so dust can't lower the bar.
4. **Seats and power.**
   - The top `TopKSize` (21) qualifying addresses by work are seated.
   - Each gets power in proportion to its share of the seated work,
     out of about 100,000,000 in total.
5. **Power moves at most 10% an epoch.**
   - Compare those target powers with the current ones, each as a share of
     the total. Count only increases: if they add up to more than 10%, every
     validator moves the same fraction of the way toward its target, so 10%
     moves in all.
   - Validators seated under the old rule count as holding equal power.
   - A validator that stops mining fades out at the same pace and leaves the
     set when its power rounds to zero.
6. **If nobody qualifies, the set stays as it is.**

The submission counts (`miner-leaderboard`, `minerwatch`) are kept as they
were. The rule doesn't use them.

## What it buys

| Attack | Old rule | Seat rule |
|---|---|---|
| Hold 2/3 of the power | ~6% of native hash for one epoch, split over 9 accounts | more than 2/3 of all hashes proved, for about 17 h (7 epochs) |
| Halt (hold 1/3) | ~2% of native hash, 3 accounts | more than 1/3 of all hashes, for about 10 h (4 epochs) |
| Split into accounts | gains seats | gains nothing; accounts under 1% or outside the top 21 lose their work |

**Arithmetic tests:** `x/pow/seats_internal_test.go`. They cover:
- 17 accounts hold exactly what one account with the same work would;
- dust doesn't qualify;
- a newcomer with 90% of the hash goes 10%, 20%, 30% and so on, passing
  1/3 in its fourth epoch and 2/3 in its seventh;
- pool-scale work doesn't overflow.

**Handler and epoch tests:** `x/pow/seats_test.go`.

The 10% limit also keeps at least 90% of the power in place between
epochs. IBC light clients (trust level 1/3) can then skip-verify across set
changes, which they couldn't when the whole set could change at once.

Until a pool merge-mines, the cost of a takeover is still the cost of
outmining the native miners, CPUs today. The rule makes that cost a real
majority, held long enough to be seen. Merged mining is what makes it
expensive. A pool's AuxPoW difficulty runs many orders of magnitude above
native difficulty, which is capped at `MaxDifficulty` (10⁸). Once a pool
merge-mines, it holds most of the power, and native miners fall under the
1% bar. That is the security model: seats follow the hash that protects
the chain.

## Known weaknesses

Found by reading the code (Grok's strategy review, 2026-10-19) and
confirmed with the simulation in [SEAT-SIM.md](SEAT-SIM.md), which calls
the real `computeSeats`. Neither is a reason to hold back 396,000: the old
rule is weaker on both counts. Both are reasons not to open meaningful IBC
value, or set a mainnet date, until they're fixed behind a later height.

- **A4, denominator capture.** The 1% bar is measured against all window
  work, including merged work credited to an address with no consensus key.
  An unregistered pool with most of the hash pushes the CPU validators under
  1%, and an attacker with about 1% of the hash and a key becomes the only
  one that qualifies. It can halt the chain at the fifth boundary after the
  pool appears and controls it at the eighth (the first is lost while the
  window fills). Merged work is uncapped (`AuxMaxDifficulty`, 2^62) while
  native work is capped at `MaxDifficulty` per submission, so any real
  scrypt pool dwarfs native miners.
- **A5, freeze.** The same pool with no attacker: nobody qualifies, every
  boundary leaves the set as it is, and a validator removed for downtime
  never comes back. At the first boundary, check that every validator still
  clears 1% of the window's total.
- **A6, downtime amplification.** A validator that misses more than 30 of
  the last 60 blocks (~3 minutes) is removed at once, and its power isn't
  replaced until a boundary, so every other share jumps with no damping;
  it returns only through the 10% entry limit. Against four equal honest
  validators, an attacker with over 20% of the work gets halt power from
  one removal, and from 34% it can remove them all and hold the whole set.
  The simulation's sweep has the numbers.

## Hardening (on at block 460,800)

`x/pow/seat_hardening.go` holds four fixes. They sit behind one new
height, `SeatHardeningHeight`: block **460,800** on the testnet (320 ×
1,440, an epoch's first block, about five days after the seat rule). On a
fresh chain (`aether-1`, `aether-rc-*`) they're on from block 1. Like
396,000, the height needs a coordinated binary swap:
`docs/UPGRADE-SEAT-HARDENING.md` is the runbook. Binaries built before the
height was set carry a placeholder (20,001,600) and fall off at 460,800.

- **A4 and A5: the 1% bar is measured against eligible work only.**
  `computeSeats` takes `eligibleTotal`, so work credited to an address with
  no consensus key, or a banned one, no longer counts toward the total. In
  the simulation, which runs this code, the A4 attacker stays at its fair
  share (27%) and the A5 set never freezes. Miner status (`wallet`)
  measures the bar the same way from the height.
- **A6: a cap on removals.** Downtime removals between two boundaries take
  out at most 10% of the power (`SeatEntryLimitBps`, the same as the entry
  limit). A validator over the liveness threshold past the cap stays in the
  set, still counted as missing, until the next boundary resets the budget.
  A removal happens only while blocks are being made, so keeping it never
  halts the chain; it only slows the rounds it would have proposed. With
  four validators at a quarter each, none is removed for downtime: an
  offline one fades through the seat rule instead, as its work does.
- **A6: reserved power.** A validator removed for downtime keeps its power
  at the next boundary, outside the entry budget, if its miner added seat
  work after the removal. One that didn't re-enters through the entry
  limit, sharing it with any newcomer, so a validator that's still offline
  isn't handed back its full power. A reserve lasts one boundary.
- **A6: a longer liveness window.** It grows from 60 blocks to 1,440 (one
  epoch), still removing at more than half missed, so a removal takes
  about 68 minutes offline instead of 3. Short outages of our own, such as
  peer-1's VPN drop-outs and the seed's restarts, no longer cost a seat.
  The bitmap is one bit per block (180 bytes), and one kept under the old
  window starts over at the height.

The simulation's A6 sweep, for the least share of the work that reaches
control:

| Control from | 4 honest validators | 10 honest validators |
|---|---|---|
| As at 396,000 | 34% of the work | 17% |
| Window and reserve, no cap | 34% | 34% |
| Hardened (with the cap) | **61%** | **62%** |

The window and the reserve alone don't raise the bar, because an attacker
can take several validators offline at once (under 1/3 in all, so blocks
continue). The cap does.

## Merged work on mainnet

On `aether-testnet-1` merged work has counted toward seats since 396,000,
and still does. On a fresh chain it doesn't, for now (`x/pow/seats.go`,
`FreshMergedSeatWorkHeight`; decided 2026-11-01):

- **Why:** native mining is out of reach for scrypt ASICs (Aether's
  header is longer than the 80 bytes Litecoin hardware hashes), but merged
  mining isn't. One rented Litecoin-class ASIC does about a million times a
  small network's native rate, so with merged work counting and no honest
  pool seated, whoever registers a validator behind one outweighs every
  native miner.
- **What still happens:** merged mining is accepted and paid its share of
  the block reward. It just doesn't seat anyone.
- **Turning it on:** an upgrade sets `FreshMergedSeatWorkHeight` once at
  least two independent Litecoin or Dogecoin pools commit to running
  validators. Until then the A4/A5 hardening (eligible work only) already
  keeps unregistered merged work out of the bar.
- **Test:** `TestSeatRule_FreshChainMergedWorkSeatsNobody`.

## Left out on purpose

- **No cap on one validator's power.** With a cap, an honest miner's excess
  goes to everyone else, accounts an attacker split up included. One honest
  miner with 80% of the work and an attacker with 20% split eleven ways would
  leave the attacker with most of the power.
- **The beacon no longer picks seats.** Seats are the top 21 by work, so
  there is no draw to grind. The beacon still runs.
- **Governance stays one vote per validator,** weighted by tenure.

## Before activating it

- **Pools and escrow: settled by a bond floor** (`ValidatorBondFloor`,
  1,000 AETH, same height). Below the height a seated validator's rewards
  all stay in escrow while it is active (`AddEscrow`), so a seated pool
  couldn't pay its miners. From the height, a validator's rewards fill its
  escrow up to the floor and the rest is paid out at once
  (`escrowReward`). The floor stays locked while the validator is active,
  because its unlock height still moves forward with every reward. It is
  burned if the validator equivocates. A CPU validator reaches the floor in
  a few epochs, and a pool much faster. Raising the floor makes a seat cost
  more to misuse. Lowering it pays out sooner.
- **A pool that wants a seat** registers a consensus key for its reward
  address (`register-validator-pubkey`, signed by that address) and runs a
  validator for it.
- **The height** is 396,000, an epoch boundary. A node without a binary
  carrying it falls off the chain at the first submission accepted from
  then on, when seat work starts being recorded. The first boundary under
  the rule is the end of 397,439.
- **Watch the first boundary.** All four testnet validators are CPU miners,
  so their powers will follow their hash rates, moving at most 10% at the
  first boundary.
- **Miner status under the rule:**
  - **Where:** `get_miner_status` (agentmcp and the public `/mcp`),
    `/api/miner` and the `miners` service.
  - **What they report:** selectionRule `seat_work_power`, each address's
    seat work over the window and this epoch, rank and on-track by seat
    work, and its voting power from the validator set. Before the height
    they name the rule coming (`nextSelectionRule`,
    `nextRuleFromHeight`).
  - **How:** seat work is read from x/pow's store (a `/subspace` query of
    `seat_work/`), so no node needs a new query.
  - **minerwatch:** warns on no seat work this epoch, which counts merged
    work, and says the power falls rather than that the seat ends.
  - **Checked** on a devnet with the height patched to 40. At the first
    boundary under the rule, the validator's power went from 1,000,000 to
    100,000,000, and the status showed the same.
- **Follow-ups:**
  - a gRPC query for seat work;
  - a `minerwatch` alert when a newcomer's power grows;
  - the explorer's validator page showing power.
