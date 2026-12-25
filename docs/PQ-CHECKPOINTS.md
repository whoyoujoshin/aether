# Post-quantum checkpoints (design)

**Status:** design only, refreshed 2026-12-25 against `main` and `aether-1`,
then revised the same day for the release-desk review of `#431`.
Nothing here is built. It changes consensus state, so it ships behind an
activation height agreed with every validator operator. No consensus code
until Joshua approves this design.

Checkpoints **detect** a history that ed25519 alone would have accepted.
They do not make consensus post-quantum, and they do not close the gap
`docs/WHITEPAPER.md` §12 already states: account signatures are ML-DSA-44;
consensus keys stay ed25519.

## The gap

Every Aether account transaction is signed with ML-DSA-44
(`app/post_quantum.go`, `PostQuantumDecorator`): no classical signature
moves AETH. Block finality is not post-quantum. Validators are chosen by
work in `x/pow`, with no stake, but CometBFT finalizes each block with
their **ed25519** consensus keys (`MsgRegisterValidatorPubkey`). An
attacker who could forge ed25519 signatures could forge commits for a
fake chain. Anyone checking Aether's history would accept that chain: a
CometBFT light client, an IBC counterparty, an exchange, or a new node
syncing from a peer. This design narrows that without replacing CometBFT.

## The idea

Every `N` blocks, the validators co-sign a **checkpoint** with ML-DSA-44:
the block hash and app hash at that height, plus a hash of the next
committee's keys **and snapshotted voting power**. Checkpoints chain from
committee to committee. Given one trusted checkpoint, anyone can verify
all later finalized history with ML-DSA alone, and ed25519 is never
consulted. A chain forged by someone who can break ed25519 has no valid
checkpoints, so a verifier that requires checkpoints refuses it.

The checkpoints use the validator set Aether already has: no new set, no
stake, no new token. Power stays with whoever earned a seat by mining
(`docs/SEAT-RULE.md`).

## What it does not do

Stated up front, because the pitch will be tested against it:

- **Consensus is still ed25519.** Blocks are still produced and finalized
  by CometBFT. Between checkpoints (up to `N` blocks plus the signing
  window), history is protected only by ed25519. Checkpoints detect a
  real-time ed25519 fork after the fact; they do not prevent one.
- **IBC counterparties don't see checkpoints.** Osmosis's light client of
  Aether (`07-tendermint-3780`) verifies ed25519 commits. Bridged assets
  keep their home chains' classical security either way. A counterparty
  would need a custom light client (for example 08-wasm) to use
  checkpoints.
- **Liveness and censorship are unchanged.** Checkpoints protect history,
  not the next block.
- **The trust root is a checkpoint, or the first committee.** A verifier
  starts from something it trusts out of band: the first committee
  written at activation, or a later FINAL checkpoint published with a
  release. Like any BFT system, it assumes less than a third of each
  committee's snapshotted voting power is dishonest.
- **A frozen committee can stall checkpoints.** If members holding a
  third or more of that snapshotted power vanish, later checkpoints
  cannot reach FINAL until the recovery proposal below is used, or the
  missing members return. The chain itself keeps producing blocks.

## Design

### Checkpoint keys

Each miner who wants a validator seat registers a dedicated ML-DSA-44
**checkpoint key**. It is separate from the miner's account key, so funds
stay in a cold key while the checkpoint key sits on the validator host.

```
MsgRegisterCheckpointKey {
  miner      string   // signer; the miner account (ML-DSA, as every tx)
  pubkey     bytes    // ML-DSA-44 public key, 1,312 bytes
  pop        bytes    // ML-DSA-44 signature by pubkey over popBytes
}
popBytes = "AETHER-PQ-CHECKPOINT-KEY-V1\x00" || chain_id || "\x00" || miner
```

Proof of possession is domain-separated and bound to the chain. The
existing ed25519 registration (`RegisterValidatorPubkey`) signs only the
bare miner address, so this one does not copy it. As with consensus keys
from `ConsensusKeyOwnershipHeight` (`x/pow/consensus_key_owner.go`; block
1 on fresh chains), one checkpoint key belongs to one miner for good: a
key another miner registered is refused, even after that miner has moved
on, so evidence of what the key signed stays held against the miner who
held it. Rotation replaces the miner's current checkpoint key; the new
key signs from the next committee on. Signatures on an already-frozen
committee are still checked against the key that committee recorded.

#### Account rotation, key heirs, and bans

- **Account key rotation** (`x/accountauth`, `docs/PQ-KEY-ROTATION.md`)
  changes the ML-DSA key stored on the miner account and keeps the
  address. From `KeyChangeRevokesHeight` a rotation or guardian recovery
  retires authenticators, authz grants and fee allowances made under the
  earlier key. The checkpoint key is none of those: it stays registered
  to the same miner address. After rotation, `MsgRegisterCheckpointKey`
  is signed by the account's current stored key, as every other
  transaction is. A stolen account key can register a new checkpoint
  key; the frozen committee still verifies against the key it recorded,
  so the theft cannot rewrite signatures already counted, and the next
  committee is the first that can carry the attacker's key.
- **Key heirs** (`x/pow/key_heir.go`, `KeyHeirHeight` 331,200 on
  `aether-1`) move a genesis validator's earnings to the miner that took
  its consensus key over. The genesis address has no account key. The
  first committee and every later committee name **miner** addresses
  (the active set `ComputeValidatorUpdates` seats), never a keyless
  genesis address. A miner that takes over a genesis seat registers its
  own checkpoint key on its miner account.
- **Bans.** `SetBanned` is permanent. `ProcessMisbehavior` bans a miner
  for CometBFT equivocation, burns that miner's escrow, and removes them
  from the active set in the same block. A banned miner is never seated
  again (`seatEligible`). Phase 1 of checkpoints does **not** call
  `SetBanned`. A miner banned for ed25519 equivocation stays in any
  committee that already froze them, and that committee still verifies
  against the frozen checkpoint key; they simply cannot enter a later
  committee, because they are no longer in the active set a FINAL
  checkpoint snapshots.

### Checkpoint heights and records

A checkpoint is taken at every height `C` where `(C + 1) % N == 0`. `N`
must divide the live epoch length (`GetEpochLength`; genesis default
1,440). The proposed `N` is 240: six checkpoints an epoch while the
epoch length stays 1,440, about one every 24 minutes at about 6 s a
block. The last block of each epoch, `n×epoch_length−1`, is then always
a checkpoint height. That is the height whose EndBlock recomputes the
validator set (`ComputeValidatorUpdates` in `x/pow/module.go`), so every
set change at an epoch boundary is captured.

`epoch_length` is a governance parameter. `MsgUpdateParams` is reachable
only through `x/governance`'s param-change path; `UpdateParams` in
`x/pow/msg_server.go` writes the new length with `SetEpochLength`. From
checkpoint activation, `UpdateParams` refuses an `epoch_length` that `N`
does not divide, so every epoch boundary stays on a checkpoint height
and every set change is captured. The alternative, if Joshua prefers it,
is to derive checkpoint heights from the live epoch length so the last
block of each epoch stays a checkpoint after any accepted length change.
The default in this design is the refusal.

The record is built over two blocks, because a block's app hash is only
known in the next block's header:

- **EndBlock of `C`:** store `block_hash(C)` (from the FinalizeBlock
  request) and `next_committee`. At an epoch boundary this snapshot is
  taken **after** `ComputeValidatorUpdates` in `x/pow`'s `EndBlock`
  (`x/pow/module.go`, the call on the last block of the epoch). That
  call writes the new active set and each member's seat-rule power
  (`SetActiveValidator`, `setValidatorPower`) in the same EndBlock.
  Reading before it would freeze the previous set. `next_committee` is
  that active validator set as of the end of `C`, each member with its
  checkpoint key or none, **and that member's voting power at `C`**
  (`GetValidatorPower`; the seat rule's power. Seats from before
  `SeatRuleActivationHeight` hold the equal `ValidatorVotingPower` of
  1,000,000). A member with no checkpoint key is still listed, with an
  empty pubkey and its real power. CometBFT applies the validator
  updates `ComputeValidatorUpdates` returns two blocks later
  (`docs/WHITEPAPER.md` §5): blocks `C+1` and `C+2` are still signed by
  the previous CometBFT set. The checkpoint committee follows the
  `x/pow` set written in EndBlock of `C`.
- **BeginBlock of `C+1`:** store `app_hash` from header `C+1` (the state
  after `C`) and open the record for signatures.

```
Checkpoint {
  height              int64
  block_hash          bytes  // 32
  app_hash            bytes  // 32, state after height
  committee_ref       int64  // height of the checkpoint whose next_committee signs this one
  next_committee      []Member{miner, pubkey, power}  // sorted by miner address
  next_committee_hash bytes  // SHA-256 over the sorted members
  signatures          []{miner, signature}
  status              PENDING | FINAL | EXPIRED
}

Member encoding, concatenated in miner-address order:
  miner address bytes || uint16be(len(pubkey)) || pubkey || int64be(power)
  (empty pubkey if the member has no checkpoint key; power is always
  the member's real snapshotted voting power)

signBytes = "AETHER-PQ-CHECKPOINT-V1\x00" || chain_id || "\x00"
            || uint64be(height) || block_hash || app_hash || next_committee_hash
```

`next_committee_hash` commits each member's checkpoint key **and**
snapshotted voting power. A keyless member keeps its real power in that
encoding. Zeroing the power would shrink the quorum denominator to the
members who registered a key: in phase 1, one key holder could then
finalize checkpoints alone. Sign bytes are fixed-layout binary rather
than JSON or amino, so the Go and TypeScript verifiers can't disagree
about encoding.

#### Activation boundary and pending-window order

Activation height `H` is an `aether-1` height chosen later; rehearsal
chains (`aether-rc-*`) turn the same rules on from block 1
(`gates.AfterLaunch`). Prefer `H` at an epoch start
(`H % epoch_length == 0`), so the set written in block `H` is the set
`ComputeValidatorUpdates` produced at the previous epoch's last block.

- **Block `H` writes the first committee, and does not open a signed
  checkpoint.** There is no previous committee to sign one. EndBlock of
  `H` stores the first committee (active set, checkpoint keys, voting
  power). If `H` is an epoch last block, that write is after
  `ComputeValidatorUpdates`, same as any other checkpoint height.
  Verifiers trust that record out of band.
- The first checkpoint height is the first `C > H` with `(C + 1) % N == 0`.
  Its `committee_ref` is `H`.
- If a later upgrade ever placed `H` on a checkpoint height, the same
  rule holds: block `H` writes the first committee and does not open a
  PENDING record for `H`.
- **BeginBlock order at every height from `H` on:** first expire any
  PENDING record whose signing window has ended, then open a new record
  if the previous height was a checkpoint height. Expiry before opening
  means a checkpoint that opens in the same block another expires still
  takes `committee_ref` from the last FINAL checkpoint, and the frozen
  committee does not change.

### Who signs: the committee

The committee for a checkpoint is **frozen**: it is the `next_committee`
of the **last finalized** checkpoint (`committee_ref`), or the first
committee written at `H` when no checkpoint has finalized yet. It is
never the live set.

- The live set can change in the middle of an epoch. From
  `SeatHardeningHeight` (block 1 on `aether-1`) a validator that misses
  more than half of `LongLivenessWindow` (1,440 blocks, about 68 minutes
  at ~5.7 s, about 72 minutes at ~6 s) is removed, and downtime removals
  between two boundaries take out at most `SeatEntryLimitBps` (10%) of
  the power (`mayRemoveForDowntime`). A frozen committee means a
  verifier holding the previous checkpoint knows exactly whose
  signatures count, and with what power.
- Chaining only through *finalized* checkpoints means an expired one
  never strands a verifier. The next checkpoint is signed by the same
  committee as the expired one.
- Each member's weight is the voting power snapshotted in that
  committee record, including a member whose frozen pubkey is empty.
  A member with no checkpoint key counts as not signing; its real
  power still sits in the denominator. The encoding above keeps that
  power, so a verifier hashing the members sees the same denominator.
- A signature is verified against the **checkpoint key frozen in that
  committee record**, not against the miner's current checkpoint key.

A checkpoint becomes **FINAL** once valid signatures recorded for it
carry strictly more than two thirds of the committee's snapshotted
voting power, counting every member's real power, including members
with an empty frozen pubkey. On `aether-1` the six seats hold unequal
power (about 100,000,000 total, `SeatPowerScale`).

`committee_ref` on a checkpoint must be the height of the immediately
preceding FINAL checkpoint in the chain being verified, or `H` for the
first checkpoints after activation. A verifier rejects a chain that
skips a FINAL checkpoint, or that points `committee_ref` at an EXPIRED
record or at a height with no record.

### Bootstrap: the first committee

The first committee is the active validator set at activation height
`H`: each member's miner address, checkpoint key (or none), and real
voting power, written in block `H` with the same member encoding as
every later `next_committee`. A keyless member keeps its power here
too. Verifiers trust it out of band, like a light client's first
header. The first FINAL checkpoint after `H` is then a second trust
root that can be published with a release.

Pending checkpoints that do not finalize simply lapse (`EXPIRED`). The
frozen committee stays unchanged. An expired checkpoint does not rotate
the committee and does not halt the chain.

### Submitting signatures

```
MsgSubmitCheckpointSignature {
  submitter  string   // any ML-DSA account; pays the fee
  height     int64
  miner      string   // the committee member this signature is for
  signature  bytes    // ML-DSA-44 over signBytes(height), 2,420 bytes
}
```

The checkpoint signature is verified in an ante decorator, before the
handler runs. The decorator sits after `NewDeductFeeDecorator` in
`newAnteChain` (`app/rotation_ante.go`). `CheckTx` runs the ante chain
and not the message (`app/mining_fee.go` records the same split for
mining submissions), so an invalid checkpoint signature never enters a
node's mempool. A block that still carries one fails the transaction
with the fee paid. The handler then records a signature the ante has
already accepted.

The handler accepts a signature only if all of these hold:

- the record exists and is PENDING;
- the miner is in its committee and that committee record has a key for
  them;
- no signature for that miner is recorded yet;
- the signature verifies against **that frozen key**.

The ante decorator applies the same signature check, against the frozen
key, so `CheckTx` can drop a bad submission. The handler still re-checks
the record: between `CheckTx` and inclusion the record may have become
FINAL or EXPIRED, or a signature for that miner may already be stored.

The checkpoint signature is its own authentication, so any account may
submit it. A small sidecar can relay signatures from a fee account, and
the miner's account key never has to be online. Signatures arriving
after FINAL are refused, which keeps the record small.

**Gas.** Two ML-DSA-44 verifications are charged, not one:

- the ante handler charges 2,000 gas for the submitter's transaction
  signature (`app/app.go` `SigGasConsumer`, `"ante verify: mldsa44"`);
- the checkpoint-signature ante decorator charges another 2,000 for the
  checkpoint signature, the same price `x/accountauth` uses
  (`SignatureVerifyGas`).

Registration charges the ante 2,000 plus 2,000 for the proof of
possession. Equivocation evidence charges the ante 2,000 plus 2,000 for
the conflicting checkpoint signature. Transaction-size gas
(`tx_size_cost_per_byte`) applies on top, as for every transaction.

**Spam.** `aether-1` today asks
`minimum-gas-prices = "0.0001uaeth"` (`docs/OPERATOR.md`); a lone native
`MsgSubmitPoW` with valid proof-of-work is the only fee-free exception
(`app/mining_fee.go`). Checkpoint submissions are not that exception.

A failed-submission cap in the message handler cannot work. `CheckTx`
does not run the handler. A handler that returns an error has its state
writes discarded, so it cannot count its own failures.
`minimum-gas-prices` is node-local `app.toml` config (`miningFeeChecker`
checks the fee against `ctx.MinGasPrices()` only in `CheckTx`; in a
block, fees are never checked against that price). Consensus cannot see
it, so a handler cannot even know whether fees are zero.

Invalid checkpoint signatures are refused in the ante decorator:
`CheckTx` drops them, and a block carrying one fails with the fee paid.
This design drops the handler-based failed-submission cap. If a later
design ever counted failures, that count would have to be written from
the ante step, which is the only place `CheckTx` and inclusion both run
the check.

A record still PENDING after `W` blocks (proposed `W = N`) becomes
**EXPIRED**, and an event is emitted. Expiry does not stop the chain.
The next checkpoint uses the same committee.

### Equivocation: records in phase 1

ML-DSA signatures are on-chain evidence. Anyone may submit:

```
MsgSubmitCheckpointEquivocation {
  submitter, miner, height, block_hash, app_hash, next_committee_hash, signature
}
```

The handler rebuilds sign bytes with the fixed layout above. It accepts
the evidence only if all of these hold:

- a checkpoint record exists at `height`;
- `miner` is in that record's committee and the committee has a frozen
  key for them;
- `signature` verifies against that frozen key;
- the rebuilt sign bytes **differ** from the recorded checkpoint's sign
  bytes.

It rejects evidence that matches the recorded checkpoint (that is a
duplicate signature, not a conflict) and evidence naming a height with
no record.

**Phase 1 records the evidence and does nothing else.** No ban, no
escrow burn, no removal from the set. A sidecar bug that signed the
wrong bytes must not permanently ban an honest outside operator
(`SetBanned` is never cleared). The record is public, so operators and
verifiers can see a conflict.

A later phase, after phase 1 has run without false evidence, can match
ed25519 equivocation (`ProcessMisbehavior`): permanent ban, escrow
burn, and removal from the active set. That phase is a separate height
and a separate decision.

### Frozen committee recovery (proposal, `K` open)

If members holding a third or more of the last FINAL committee's
snapshotted power vanish for good (keys lost, operators gone, a halt
rescue that dropped them), checkpoints cannot reach FINAL again. The
chain continues; checkpoint verification stops.

**Proposal awaiting Joshua's decision.** After `K` epochs with no FINAL
checkpoint, the current active validator set may open a new committee.
The chain records an explicit transition, `"PQ chain broken at X,
re-anchored at Y"`, naming the last FINAL checkpoint height `X` (or `H`
if none finalized) and the re-anchor height `Y`. Verifiers must
re-trust the new committee out of band, as they trusted the first one.
`K` is left open. The reset is authorized by the live set under
classical consensus, so it must be rare, public, and announced well
ahead. It is not in phase 1 unless Joshua decides it is.

A halt rescue (`docs/HALT-RECOVERY.md`, `x/pow/rescue.go`) drops offline
validators from the live set so the chain can restart. It does not
rewrite a frozen checkpoint committee. If the dropped members held a
third or more of that committee's power, checkpoints stay unable to
FINAL until those members sign again or this recovery is used.

### The sidecar

`cmd/checkpointd` runs on each validator host next to `aetherd`:

- it follows new PENDING records over RPC;
- it signs with the checkpoint key (a file with mode 0600, like
  `priv_validator_key.json`);
- it submits the signature from a fee account.

Signing the same checkpoint twice is harmless (same bytes), so a sidecar
restart on the same data can't cause equivocation. The sign bytes come
from chain state, so an honest sidecar can only sign what the chain
recorded.

**After a resync or state sync, `checkpointd` refuses to sign** until
the operator explicitly pins a trusted checkpoint (height and hash). A
node that has just replayed or restored a snapshot must not sign
whatever PENDING record it sees first: that record might belong to a
history the operator has not accepted. Pinning is a local operator
action; the chain does not record it.

`checkpointd` ships as a prebuilt binary for each operator OS
(linux/amd64 as `scripts/prebuild.sh` already builds the other host
tools; windows/amd64 as `scripts/rc/build-aetherd.sh` already does for
`aetherd`). Nothing is compiled on a validator.

### Store and state sync

Checkpoint keys, committee records, checkpoint records and phase-1
equivocation evidence live in the existing `x/pow` store (`pow.StoreKey`,
mounted from genesis in `app/app.go`). No new store is added, so
activation does not halt nodes at `H` the way a store-adding upgrade
does (`docs/UPGRADE-INFLOWCAP-FEES.md`).

A new store would also have to be planned for state sync.
`app/statesync.go` (`storePlanHeight`) mounts every height-gated store
on an empty node with `[statesync] enable = true`, because restore
refuses an item for a store the app did not mount (`cannot import into
non-IAVL store "accountauth"`, found 2026-11-09). Keeping records in
`x/pow` avoids that class of bug.

**Pruning.** FINAL checkpoint records, and the committee each one
names, stay: a verifier walking from a trusted checkpoint needs them.
EXPIRED records may drop their signature lists after a grace period
past expiry; the height, hashes, `committee_ref` and status stay so a
replay and a verifier still see that the height expired. The first
committee at `H` stays. Phase-1 equivocation records stay.

### Why not the alternatives

- **ABCI vote extensions (CometBFT 0.38):** validators would attach the
  ML-DSA signature to each precommit. The costs:
  - it needs a consensus-parameter change;
  - it adds about 2.4 KB to every vote in every block;
  - it couples checkpoint signing to liveness: a broken or failing
    extension can stall the chain.

  The sidecar has none of these costs. Vote extensions can be revisited
  once checkpoints have run for a while.
- **Patching CometBFT for ML-DSA consensus keys:** post-quantum
  consensus, but it means a CometBFT fork maintained by a solo project,
  and every IBC counterparty's light client would break. It's out of
  scope; checkpoints come first either way.

## Verifiers

- **Go:** a `pqcheckpoint` package:
  - `Verify(trusted CommitteeOrCheckpoint, chain []Checkpoint) (latest
    Checkpoint, err)` walks finalized checkpoints from the trusted first
    committee or a trusted checkpoint, checking each committee's
    power-weighted threshold, `next_committee_hash`, and that
    `committee_ref` is the immediately preceding FINAL checkpoint (or
    `H`);
  - `VerifyBlock(latest, header)` confirms a block at or below a
    checkpoint height (via the block hash, or an app-hash proof for
    state).

  It is used by `aetherd q pow checkpoint` / `checkpoint-proof`, the
  explorer and agentmcp.
- **TypeScript and Python:** the same walk, in `aether-chain-client`.
  Both clients already carry ML-DSA-44. Shared test vectors live in
  `clients/testdata/`, so all three agree.
- **Explorer:** a mark on blocks at or below the latest FINAL
  checkpoint, a checkpoints page (committee, snapshotted power,
  signatures, status) and `/api/checkpoints` (added, not changed, per
  `docs/API-STABILITY.md`). The mark means "this block is at or below a
  FINAL checkpoint".
- **Full nodes:** an optional `--pq-verify` mode checks checkpoints
  while syncing and **warns** on a mismatch. It does not halt: halting
  on a disagreement would let a broken sidecar stop a node.

## Size and cost

Figures below use ~6 s blocks, the live `aether-1` pace (about 5.96 s
in epoch 227 on 2026-12-25).

- **Per checkpoint:** `n` × 2,420 bytes of signatures, plus the
  committee (`n` × (miner address + key bytes + 8-byte power); a
  keyless member still carries its real 8-byte power and an empty
  pubkey), stored on every record so a verifier need not reconstruct
  it. With 6 validators that is about 23 KB every 240 blocks; with 21,
  about 80 KB.
- **A month of chain:** 30 × 24 × 3600 / 6 = 432,000 blocks, 1,800
  checkpoints at `N = 240`. Signatures alone are about 26 MB at 6
  validators and about 18 MB at 4; with committee snapshots, on the
  order of 40 MB a month at 6 validators and about 30 MB at 4. Plan for
  **18+ MB/month**, growing with the seat count up to `TopKSize` (21).
- **Verification:** ML-DSA-44 verification takes well under a
  millisecond, so checking a committee is negligible.
- **Pruning** EXPIRED signature lists keeps the unbounded growth to
  FINAL records.

## Rollout

Current `aether-1` (checked 2026-12-25 at height 328,165): six active
validators, unequal power, total 99,999,997. The largest seat holds
31,937,532 (about 31.9%), under a third. Average block time in the
current epoch is about 5.96 s. The liveness window is 1,440 blocks;
removal is capped at 10% of power per epoch.

The work runs in this order:

1. **Devnet** (`aether-rc-*`, activation from block 1 via
   `gates.AfterLaunch`). Tests:
   - keeper tests: record building across the `C`/`C+1` split and
     across the activation boundary at `H`; first-committee write;
     committee freezing and chaining across an expired checkpoint;
     power-weighted threshold; window expiry ordered before the next
     open; duplicate and late signatures; PoP refusal; key-in-use
     refusal; signatures checked against the frozen key after a later
     checkpoint-key rotation; phase-1 equivocation recorded and **not**
     banned; evidence rejected when it matches the record or names a
     height with no record; a keyless member encoded with its real
     power and counted in the quorum denominator; an invalid checkpoint
     signature refused in the ante decorator (`CheckTx` drops it; a
     block carrying one fails with the fee paid); `UpdateParams`
     refusing an `epoch_length` that `N` does not divide; `next_committee`
     at an epoch boundary read after `ComputeValidatorUpdates`;
   - a restart test proving a node replaying from genesis builds
     identical records (the gating discipline every `x/pow` activation
     follows);
   - a mid-epoch liveness removal while a checkpoint is pending, with
     the frozen committee unchanged;
   - a halt-rescue drop of a committee member, with checkpoints unable
     to FINAL if the dropped snapshotted power is a third or more.
2. **Activation height `H`** chosen with the operators, gated by
   `gates.AfterLaunch` (on `aether-1` from `H`, on `aether-rc-*` from
   block 1, never on the retired testnet). `gates.On` opens at block 1
   on `aether-1`, so this change uses `gates.AfterLaunch` with a real
   mainnet height. Every validator runs the
   new binary before `H`. The new message types
   (`MsgRegisterCheckpointKey`, `MsgSubmitCheckpointSignature`,
   `MsgSubmitCheckpointEquivocation`) are rejected before `H`, so mixed
   mempools cannot carry them onto an old binary. Upgrades go one node
   at a time, only while the validators still signing hold strictly
   more than two thirds of voting power. At the 2026-12-25 set, any
   one of the six can be restarted without halting; two of the larger
   seats together cannot.
3. **Phase 1, advisory:**
   - keys are registered and checkpoints recorded and signed;
   - equivocation is recorded only (no bans);
   - nothing else depends on checkpoints.

   The first committee at `H` and the first FINAL checkpoint after it
   are published as trust roots, with their hashes in the release
   notes.
4. **Phase 2, required (a later height):** `ComputeValidatorUpdates`
   skips miners without a checkpoint key, so every seat can sign. This
   waits until every current operator has registered one. Before that
   height, recompute the seat rule with those miners skipped and check
   the resulting power split: the remaining seats must still be able to
   make blocks (online honest power strictly more than two thirds), and
   the skip must not hand one remaining seat a third or more of the
   power as a side effect of others lacking keys.

## Open questions

- **`N` and `W`:** 240 and 240 are a starting point. A shorter interval
  narrows the ed25519-only window and costs more signatures.
- **`K` for frozen-committee recovery:** open, and the recovery itself
  is a proposal awaiting Joshua's decision.
- **Which hash to sign:** block hash and app hash, as above. The app
  hash lets a verifier check state proofs at a checkpoint, not only
  blocks.
- **Required keys:** should registering a checkpoint key be part of
  validator registration for new miners from phase 1, so phase 2 needs
  no migration?
- **`N` and a later `epoch_length` change:** this design refuses a
  governance `epoch_length` that `N` does not divide. The alternative
  is to derive checkpoint heights from the live epoch length.
