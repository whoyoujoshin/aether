# Upgrade: a takeover carries the genesis validator's earnings (aether-1)

A consensus change after launch, **not scheduled**: `KeyHeirHeight` in
`x/pow/key_heir.go` is "never" until Joshua picks H and a release sets it.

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
  only party with any claim is the operator whose consensus key made it,
  and the heir is by definition the miner that registered that same key
  (`keyHeir` checks the address is the key's own hash and that the heir's
  stored key is byte-for-byte the same).
- **One key, one owner.** Since `ConsensusKeyOwnershipHeight` a consensus
  key stays with the first miner that registered it, so the heir can't be
  changed later by someone else registering the key.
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
- escrow released and validator shares credited go to the genesis
  address before H and to the heir from H;
- the height is "never" until set.

Plus the whole `x/...` and `app/...` suites.

## Steps (once Joshua picks H)

1. Pick H a day or more out, after the founder's miner is confirmed as
   the heir: `aetherd q pow validator-info` (or the hosted MCP's
   `get_miner_status` for `aether1ksl6a…22kh`) shows the founder's miner
   holding London's consensus key (`9A78BD5E…`), and the genesis
   address's balance is what `scripts/recipientguard` reported. Abort
   line H − 600.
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
