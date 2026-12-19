# Upgrade: bonds version B, batched payouts, capped send grants, key heir (aether-1)

Four consensus changes in one release and at one height:
**H = 331,200** (chosen by Joshua 2026-12-19 at tip 233,348: the start
of epoch 230, about **1:20 PM CST on Fri 2026-12-25** at 5.88 s blocks;
at 5.7 s it is about 8:25 AM CST, at 6.0 s about 6:35 PM CST, so it stays
on the 25th). **Abort line 330,600**, about an hour earlier. A test,
`TestAgentRules_OneHeight`, keeps the four constants equal at an epoch
start. Rehearsal chains (`aether-rc-*`) have all four from block 1.

**`v1.0.22` is not enough (found in review 2026-12-19):** in it an
arbiter's refund of a hire read every escrow the seller was payer, payee
or arbiter of, and anyone can open escrows naming the seller as arbiter
(1 uaeth each, 200 per payer). About 150 of them pushed the refund past
agentmcp's 400,000 gas, about 110,000 past the block's 200,000,000, so
a cheating seller could keep the arbiter from refunding at all and be
paid at the hire's deadline. The release after it keeps an index of each
seller's bonds by the arbiters they name (only escrows the seller
signed), and the refund reads only that. It changes what block H writes,
so a `v1.0.22` node and one on the fixed release split at H: **every
node that swapped to `v1.0.22` swaps again** to the fixed release before
the abort line. H is unchanged.

H falls on Christmas Day. Nothing needs anyone at a keyboard at H
itself (no store is added, no node halts): the swaps are done days
before, and the checks after H can wait until someone is free.

| Change | Constant | Code |
|---|---|---|
| Bonds version B: an arbiter's refund of a hire takes from the seller's bonds that name that arbiter, and pays the buyer | `app.BondTakeHeight` | `x/escrow/bonds.go`, `app/bonds.go` |
| Batched validator payouts: a validator's share above its bond floor is owed in the store and paid in EndBlock, one send a validator a block | `pow.PayoutBatchHeight` | `x/pow/batched_payouts.go` |
| Capped send grants: per-payment and daily limits on an agent's allowance (#338) | `app.CappedSendAuthzHeight` | `app/agentauth.go`, `docs/AGENT-SPEND-CAPS.md` |
| Key heir: a takeover carries the genesis validator's earnings; at H the founder's genesis address (31.85 AETH) moves to the founder's miner (#308) | `pow.KeyHeirHeight` | `x/pow/key_heir.go`, `docs/UPGRADE-KEY-HEIR.md` |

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
- **Key heir** (Joshua, 2026-12-19: join this height). 31.85 AETH sits at
  the founder's genesis address `aether1nfut6h3w969dtsm64qvfa4j5hmjpgwhq4fp3p9`,
  which has no key (docs/UPGRADE-KEY-HEIR.md "Why"). At H it moves once
  to the founder's miner `aether1ksl6a2x…22kh`; checked 2026-12-19 at
  233,348 through the hosted MCP: the genesis address holds 31.85 AETH,
  and the founder's miner is an active validator, not banned, with a
  consensus key registered.

## Why it's safe

- **Bonds.** A seller's bond can only be taken by an arbiter the seller
  named in it, only for a hire paying that seller, only up to that hire's
  amount, and only to that hire's buyer. Version A bonds are untouched.
  The x/escrow invariant (the module covers every open escrow) holds: a
  bond's stored amount drops by exactly what is sent. Tested:
  `x/escrow/bonds_test.go` (every case that must take nothing),
  `app/bonds_test.go` (real keepers, every invariant before and after),
  `scripts/rc/bonds-b.sh` (real transactions on a devnet). A refund
  reads only the index of the seller's bonds naming its arbiter
  (`x/escrow` prefix `0x06`, written from H as bonds open and close;
  the bonds open before H are indexed once in block H's BeginBlock,
  `IndexOpenBonds`), so escrows other people open can't raise its gas
  (`TestBonds_OthersEscrowsDontRaiseTheRefundsGas`, which fails on the
  `v1.0.22` loop). Its gas grows only with the seller's own bonds naming
  that arbiter: about 28,500 a bond taken from (199 one-uaeth bonds:
  5.7M gas, within a block); agentmcp asks 40,000 more a bond.
- **Payouts.** The same payees get the same amounts in the same block;
  only when moves from inside the find to the block's EndBlock, which no
  transaction pays for. Owed entries are cleared by that EndBlock, and
  the pow invariant counts them while they exist. A payee whose send
  fails is escrowed instead, as before.
- **Capped grants:** see docs/AGENT-SPEND-CAPS.md.
- **Key heir:** moves only what a keyless genesis address holds, to the
  miner that registered that genesis validator's consensus key (the key's
  own signature was needed to register it), and only if that miner isn't
  banned. Tested in `x/pow/key_heir_test.go`.

## What a binary without it does

No store is added and nothing halts at H. An old binary agrees on every
block until the first of these at or after H, where it splits with an
app-hash mismatch:

- the first find that pays a validator above its floor (in practice the
  first find after H: several validators are at their floor);
- the first arbiter refund of a hire whose seller has a bond naming that
  arbiter;
- the first capped send grant;
- block H itself, on aether-1, if the key heir's sweep moves anything
  (it will: the founder's genesis address holds 31.85 AETH);
- block H itself, everywhere the bond rule is on: its BeginBlock writes
  the bond index's marker (and an entry for each bond already open),
  which a `v1.0.22` binary doesn't.

So **an old binary stops at H**, `v1.0.22` included.

So every node, outside validators included, runs the release before H.
To recover a node that stopped: on the old binary `aetherd rollback
--home <home>` once, then start the release.

## Steps

Builds run on a workstation, never on a node.

1. **Choose H** (Joshua, 2026-12-19): 331,200, Fri 2026-12-25. All four
   constants are set in one PR, with the date, the tip and the abort line
   beside each. Announce it in #aether-signers with the release link as
   soon as the tag is out: outside validators need days, not hours.
   Re-check the block time midweek; if blocks have slowed so H drifts
   past the 25th, or a validator over a third can't swap in time, move
   H later in a new release before the abort line.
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
6. **Before the abort line,** check every node's running binary by
   sha256, and that the key heir will find its heir. The heir is fixed by
   who first registered London's consensus key (the founder's miner, at
   4,790, tx `C8242698…`; the key → miner index never moves, F10), so
   check only that it isn't banned: `aetherd q pow ban-status
   aether1ksl6a2x…22kh` reads not banned (or `get_miner_status` on the
   hosted MCP: `"banned": false`), and the CometBFT validator `9A78BD5E…`
   has the same voting power as the founder's miner in `get_miner_status`.
   **Abort line: 330,600.** If a validator over a third isn't swapped by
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
- Key heir: the genesis address reads 0 and the founder's miner
  +31.85 AETH (`get_balance` on the hosted MCP), and block H's EndBlock
  events have `key_heir_swept`.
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
