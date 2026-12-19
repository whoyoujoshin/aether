# Upgrade: a takeover carries the genesis validator's earnings (aether-1)

A consensus change after launch, **scheduled at H = 331,200** (about
1:20 PM CST on Fri 2026-12-25; abort line 330,600) with the agent rules
release: the runbook is [UPGRADE-AGENT-RULES.md](UPGRADE-AGENT-RULES.md),
which covers the swaps and checks below for all four changes.

From H, on aether-1:

1. **At H, once:** every genesis validator address that a miner has taken
   over (the miner registered the same consensus key) sends everything it
   holds to that miner. On aether-1 that is the founder's genesis address
   `aether1nfut6h3w969dtsm64qvfa4j5hmjpgwhq4fp3p9` (31.85 AETH at the
   recipient guard's check, 2026-12-08) to the founder's miner
   `aether1ksl6a…22kh`, which took London's key over at 4,790. An event
   `key_heir_swept` (genesis, heir, amount) records it.
2. **From H on:** escrow due to such an address is released to its heir,
   and a reward credited to it is escrowed under the heir.

A genesis address nobody has taken over is untouched, as is every other
account. Rehearsal chains (`aether-rc-*`) have the routing from block 1
(so nothing ever reaches a taken-over genesis address there); the retired
testnet and other devnets never do.

## Why

On a fresh chain a genesis validator is active from block 1 under an
address made from its own consensus key (`BootstrapValidator`): 20 bytes
of an ed25519 public key's hash, with no account key behind it. A miner
that registers that consensus key takes the validator over, seat and
power (`keyHeir`, `x/pow/seats.go`), but not what the validator earned
before the takeover:

- From block 1 to the boundary at 5,759, the founder's genesis address
  was active and was credited validator shares into escrow.
- `ReleaseMaturedEscrows` paid that escrow to the genesis address itself,
  at 48,958 (5,758 + the 43,200-block cooldown).
- Nobody can sign for that address, so the 31.85 AETH there can never
  move. Since the recipient guard (63,360) nothing more can reach it
  either, but what is there stays.

The second part matters only for a new chain's genesis validators: on
aether-1 the founder's genesis address left the set at 5,759 and has no
escrow left.

## Why it's safe

- **Nobody else holds the coins.** The genesis address has no key; the
  only party with any claim is the operator whose consensus key made it.
  The heir (`earningsHeir`) is the miner the key → miner index names for
  that key: registering a key needs the key's own signature over the
  miner's address, so it is the key's holder.
- **One key, one owner, for good.** Since `ConsensusKeyOwnershipHeight`
  (block 1 on fresh chains) a consensus key stays indexed to the first
  miner that registered it, even after that miner moves to a new key, so
  nobody can become the heir later. That is why the routing reads the
  index and not `keyHeir` (the seat's heir), which also needs the miner
  to hold the key still: a founder's miner that changed its consensus
  key before H would lose the genesis seat, rightly, but must not lose
  what the genesis validator earned.
- **A banned heir gets nothing more.** A heir banned for double-signing
  receives no sweep and no released escrow; the genesis address's
  escrow is released where it always was, as a banned validator's own
  escrow stays locked.
- **No new state.** It writes nothing to x/pow's store; it moves bank
  balances and escrow payouts. A send the bank refuses (a send
  restriction) is logged and skipped, in a cached context, so it changes
  nothing.
- **Nothing before H.** Every path checks the height first; a node on an
  older binary agrees on every block before H and disagrees at H (the
  sweep's bank writes change the app hash).

## Checked

`x/pow/key_heir_test.go`:

- the sweep at H moves a taken-over genesis address's whole balance to
  its heir, once; an untaken genesis address and the heir's own balance
  are otherwise untouched; nothing moves before H or after it;
- the sweep runs only on aether-1 (not the testnet, rehearsal chains or an
  empty chain ID);
- a heir that has since registered a new consensus key still inherits
  (it no longer holds the genesis seat); a banned heir inherits nothing;
- a transfer the bank refuses changes nothing and doesn't stop the block;
- escrow released and validator shares credited go to the genesis
  address before H and to the heir from H;
- the height is "never" until set.

Plus the whole `x/...` and `app/...` suites. The real bank's only
restriction on a transfer is the recipient guard (`app/recipient_guard.go`),
which looks at the receiving address alone and refuses 20-byte ones; a
heir is a miner account, 32 bytes (ML-DSA-44), so it passes. The transfer
runs in a cached context, since the bank debits the sender before it
applies send restrictions.

## Steps (once Joshua picks H)

1. Pick H a day or more out, after the founder's miner is confirmed as
   the heir: it registered London's consensus key (`9A78BD5E…`) first, at
   4,790, and that index never moves (F10), so check it isn't banned
   (`aetherd q pow ban-status aether1ksl6a…22kh`, or the hosted MCP's
   `get_miner_status`), that `9A78BD5E…`'s voting power equals the
   founder's miner's, and that the genesis address's balance is what
   `scripts/recipientguard` reported. Abort line H − 600.
2. Set `KeyHeirHeight` to H in `x/pow/key_heir.go`, update this file and
   `TestKeyHeir_HeightNotSetYet` (which then checks H), merge, and tag a
   release.
3. Every node swaps to the release before H, one at a time, as for
   `v1.0.6` ([UPGRADE-NIL-SIGNED.md](UPGRADE-NIL-SIGNED.md)): Tokyo's RPC
   node, Tokyo's main node, sync4, then London, and vencibo's validator.
   **A validator on an older binary stops at H**, so vencibo's must be on
   it too: tell him the release and H well ahead.
4. After H: the genesis address reads 0 and the founder's miner +31.85
   AETH (`get_balance` on the hosted MCP), and block H's EndBlock events
   have `key_heir_swept`. All nodes agree on H − 10 to H + 10.

If any validator isn't on the release by the abort line, don't run past
H: a new release sets `KeyHeirHeight` back to "never".
