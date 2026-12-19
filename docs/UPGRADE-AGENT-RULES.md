# Upgrade: bonds version B, batched payouts, capped send grants (aether-1)

Three consensus changes for the agent strategy, in one release and at one
height **H** (not chosen yet: all three constants are `math.MaxInt64`, so
the release is off on aether-1 until a later release sets H; a test,
`TestAgentRules_OneHeight`, keeps the three equal). Rehearsal chains
(`aether-rc-*`) have all three from block 1.

| Change | Constant | Code |
|---|---|---|
| Bonds version B: an arbiter's refund of a hire takes from the seller's bonds that name that arbiter, and pays the buyer | `app.BondTakeHeight` | `x/escrow/bonds.go`, `app/bonds.go` |
| Batched validator payouts: a validator's share above its bond floor is owed in the store and paid in EndBlock, one send a validator a block | `pow.PayoutBatchHeight` | `x/pow/batched_payouts.go` |
| Capped send grants: per-payment and daily limits on an agent's allowance (#338) | `app.CappedSendAuthzHeight` | `app/agentauth.go`, `docs/AGENT-SPEND-CAPS.md` |

## Why

- **Bonds version B** (Joshua, 2026-12-18/19: a cheater's bond goes to
  the wronged buyer; a bond names the arbiters allowed to take from it).
  Version A bonds only showed what a seller had at stake. Anyone can open
  an escrow paying a seller and name any arbiter, so the seller's consent
  is the list of arbiters in the bond's own terms
  (`bond:<seller>:<arbiter>[,<arbiter>]`, at most two). When one of them
  refunds a hire of that seller (`job:` terms), the hire's amount is
  taken from those bonds, oldest first, in the hire's denom, and paid to
  the buyer. Nothing else takes from a bond: the seller's own refund, the
  deadline, another arbiter, a non-hire, or a bond naming no arbiter.
  docs/JOBS.md "Bonds" is the seller's guide.
- **Batched payouts.** A find pays a share to every active validator.
  Above a validator's 1,000 AETH bond floor each share was its own bank
  send inside the find's transaction, so a find's gas grew with the set
  (found 2026-12-17, when six validators pushed finds past the old
  400,000 default). Through the real bank, one find's validator payouts
  cost 258,741 gas with 6 validators and 905,829 with 21 (the seat rule's
  limit), which with the rest of the find passes the 1,000,000 fee-free
  ceiling (`app/mining_fee.go`): past that every find fails and miners
  can't earn seats. Batched: 70,071 and 244,791
  (`TestBatchedPayouts_GasPerFind`). Validators are paid the same
  amounts in the same block.
- **Capped send grants** were merged on 2026-12-17 with their height
  unset, waiting for a validator swap; this release is that swap.

## Why it's safe

- **Bonds.** A seller's bond can only be taken by an arbiter the seller
  named in it, only for a hire paying that seller, only up to that hire's
  amount, and only to that hire's buyer. Version A bonds are untouched.
  The x/escrow invariant (the module covers every open escrow) holds: a
  bond's stored amount drops by exactly what is sent. Tested:
  `x/escrow/bonds_test.go` (every case that must take nothing),
  `app/bonds_test.go` (real keepers, every invariant before and after),
  `scripts/rc/bonds-b.sh` (real transactions on a devnet).
- **Payouts.** The same payees get the same amounts in the same block;
  only when moves from inside the find to the block's EndBlock, which no
  transaction pays for. Owed entries are cleared by that EndBlock, and
  the pow invariant counts them while they exist. A payee whose send
  fails is escrowed instead, as before.
- **Capped grants:** see docs/AGENT-SPEND-CAPS.md.

## What a binary without it does

No store is added and nothing halts at H. An old binary agrees on every
block until the first of these at or after H, where it splits with an
app-hash mismatch:

- the first find that pays a validator above its floor (in practice the
  first find after H: several validators are at their floor);
- the first arbiter refund of a hire whose seller has a bond naming that
  arbiter;
- the first capped send grant.

So every node, outside validators included, runs the release before H.
To recover a node that stopped: on the old binary `aetherd rollback
--home <home>` once, then start the release.

## Steps

Builds run on a workstation, never on a node.

1. **Choose H** (Joshua): an epoch start (a multiple of 1,440) far
   enough out for the outside validators to swap, announced in
   #aether-signers with the release link. Set all three constants to H
   in one PR, with the date, the tip and the abort line (H − 600) beside
   each, as `RecipientGuardHeight` does.
2. **Release.** Joshua tags the merge; check its `aetherd` against a
   clean `scripts/rc/build-aetherd.sh` build, linux and windows.
3. **Swap the non-validators first, one at a time:** Tokyo's RPC node,
   Tokyo main, sync4 (backups `.pre-agentrules`), each followed by a
   check that it follows London's app hash.
4. **London last**, while the others sign. Set its memory limits in the
   same restart (CLAUDE.md, the 2026-12-17 stall: about
   `GOMEMLIMIT=5000MiB`, `MemoryHigh=6000M`, `MemoryMax=6800M`).
5. **Outside validators** swap before the abort line; check each one's
   signatures continue across its restart.
6. **Check** every node's running binary by sha256 before the abort line.
   **Abort line: H − 600.** If a validator over a third isn't swapped by
   then, move H later in a new release.

## After H

- All nodes agree on H − 10 to H + 10, and every validator signed them.
- The first find after H: the find's transaction uses far less gas than
  before (a block explorer's gas used), and EndBlock pays each validator
  above its floor once.
- A bond-taking test on mainnet only with Joshua's go-ahead: a throwaway
  seller bonds 1 AETH naming a throwaway arbiter, a throwaway buyer hires
  it for 0.5 AETH, the arbiter refunds; the buyer gets 1 AETH back, the
  bond holds 0.5.
- Clients: agentmcp, the explorer and the TS/Python clients read bonds'
  arbiters and what each holds now from the release on; `post_bond`
  takes `arbiters`.

## Rehearsed on a devnet

`scripts/rc/bonds-b.sh` (2026-12-19), real transactions on a
one-validator `aether-rc-bonds`: the seller bonded 5 AETH naming the
arbiter and 3 AETH naming nobody; the buyer hired the seller for 2 AETH
with that arbiter (`job:` terms) and the arbiter refunded it. The buyer
went from 9.99996 to 13.99996 AETH (the hire back and 2 AETH from the
bond), the first bond held 3 AETH, the second was untouched, and the
refund's transaction carried `escrow_bond_taken` (bond 1, hire 3, the
seller, buyer and arbiter, 2000000uaeth). A second hire the seller
refunded itself took nothing.
