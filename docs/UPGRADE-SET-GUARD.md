# Upgrade: the validator-set guard (aether-1)

**Superseded by [UPGRADE-CONSENSUS-HARDENING.md](UPGRADE-CONSENSUS-HARDENING.md):** the guard shares one height, `gates.ConsensusHardeningHeight`, with the rest of that release (`TestConsensusHardening_OneHeight`). This page keeps the detail on the guard itself.

A consensus change after launch, from the December 2026 consensus audit.
From **H** (`ValidatorSetGuardHeight`, `x/pow/set_guard.go`, and
`BondAddressCompareHeight`, `app/bonds.go`, held equal by
`TestConsensusHardening_OneHeight`; **not chosen yet**, "never" in the code until a
release sets both) four hardening changes apply. **Abort line: H − 600.**
H is an epoch start (a multiple of 1,440), so the first boundary under
exact totals is the end of H + 1,439.

The evidence fixes that came before this need no height; this does.

## What changes at H

| Change | Where | What differs between an old and a new binary |
|---|---|---|
| Exact seat totals | `x/pow/seats.go` (`exactSeats`) | Every boundary's powers from H: they add up to exactly 100,000,000, the few missing units going to validators that already held power. Stored powers and the validator updates differ, so the app hash and the next validator set differ at the first boundary at or after H. |
| The record of keys holding power | `x/pow/set_guard.go` | Block H itself: its BeginBlock writes the record (`comet_key/…`, `comet_keys_seeded`), so the app hash differs at H. |
| The backstop | `x/pow/set_guard.go` (`GuardValidatorUpdates`) | Only a block whose updates CometBFT would refuse (a power-0 update for a key that holds none, or updates that leave no validator): the old binary halts every node there, the new one drops or withholds the update and goes on. |
| The last validator can't change its key | `x/pow/msg_server.go` | A `MsgRegisterValidatorPubkey` with a new key from the only active validator: accepted before (and the block then halts the chain), refused from H (pow code 13). |
| Bond arbiters compared as addresses | `x/escrow/bonds.go` | An arbiter's refund of a hire where the bond's terms, or the hire's payee, spell an address in upper case: nothing taken before, the bond taken from H. |

So an old binary stops agreeing at H itself. Every node, outside
validators included, runs the release before the abort line.

## Exact totals

Each share was rounded down, so a boundary's total came out a few units
under 100,000,000. A newcomer enters at exactly 10,000,000, and the
downtime removal cap is a tenth of the total: 10,000,000 against
99,999,997 is a hair over it, so a newcomer that never signed could not be
removed in its first epoch. From H the missing units go, in proportion to
power, to validators that held power before the boundary and aren't held
by the signing proof (then to any that held power, then to anyone), never
to a newcomer while another validator can take them.

The removal cap itself is unchanged: it is still measured against the
power held (active plus reserved). After a mid-epoch ban the total is
below the scale until the next boundary, as before.

## The backstop

x/pow keeps the consensus keys it has given power to. From H, after a
block's updates are deduplicated:

- a power-0 update for a key not in the record is dropped;
- if the updates would leave no key with power, every removal among them
  is withheld and tried again each block until it wouldn't (a validator
  with evidence against it is still banned and earns nothing; it keeps
  validating only because nobody else can);
- each is logged at error level and emits `validator_update_withheld`
  (`consensus_key`, `reason` `holds_no_power` or `would_empty_the_set`).

Neither should ever happen. Alert on that event and that log line.

## Before H

1. Every node on the release, checked by the running binary's sha256.
2. Compare x/pow's active validators with CometBFT's set: every key in
   `/validators` must belong to an active validator
   (`aetherd q pow active-validators`), and the other way round. The
   record starts from the active validators at H; a key CometBFT holds
   that no active validator has would never be removable afterwards.

## After H

1. App hashes agree on H − 10 … H + 10 across every node.
2. At the end of H + 1,439: the powers in `/validators` add up to exactly
   100,000,000.
3. No `validator_update_withheld` event in any block.
