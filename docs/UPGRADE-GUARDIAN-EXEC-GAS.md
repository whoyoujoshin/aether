# Upgrade: meter guardian ML-DSA verifies on `MsgExecAuthenticated`

Consensus change for audit finding A8 (`docs/AUDIT-2026-12.md`).
**H is unset** (`GuardianExecGasHeight = math.MaxInt64` in
`x/accountauth/guardian_exec_gas.go`). While it is unset, every chain
keeps today's unmetered path. The release desk sets H after every
validator is on a binary that carries this code. Rehearsal chains
(`aether-rc-*`) then have it from block 1. The retired testnet, other
devnets and an empty chain ID never do.

It adds no store, so the height needs no halt and no restart. An old
binary agrees on every block until the first guardian exec at or after
H, and splits there if that exec's gas or result differs. Swap every
node before H. No tag, merge or deploy is part of this change.

## What switches on at H

`acceptGuardianThreshold` today verifies every attached signature whose
pubkey is registered, including duplicates, never stops at the
threshold, and charges no gas for those ML-DSA-44 verifies. A
transaction can force unbounded handler crypto for the cost of its
bytes.

From H the exec path matches `recoveryApproves`:

- each ML-DSA-44 verify is charged `SignatureVerifyGas` (2,000) before
  it runs, the same price as the ante handler and as rotation;
- a nil entry, a key that isn't a registered guardian, and a guardian
  already counted are not verified;
- none is checked once the threshold is met.

Which transactions meet the threshold does not change: a duplicate
never counted, and signatures past the threshold never changed the
outcome. What changes is gas. A transaction whose gas limit cannot
cover the verifies fails out of gas; `next_sequence` does not move and
no inner message runs.

The 2,000 is the chain's existing ML-DSA-44 verify price
(`app.go`'s `SigGasConsumer`, `x/accountauth.SignatureVerifyGas`). It
is not scaled to signature size: tx bytes are already charged
separately. Session-key exec is unchanged: the outer tx signature is
already metered in the ante handler. Rotation's `recoveryApproves`
already charged this way; this upgrade does not change it.

A 2-of-3 guardian exec that attaches the two signatures it needs pays
4,000 more gas from H. `--gas auto` simulation runs the handler, so
estimates pick the charge up. A client that hard-codes a gas limit
sized for today's unmetered exec may need to raise it.

## Why it's gated

Changing handler gas is consensus-sensitive on live `aether-1`. Below
H the old loop is kept exactly, so a replay matches the chain. The
shipped placeholder is `math.MaxInt64`, the same "height unset"
convention as capped send grants.

## Release desk

1. Review this PR. Do not tag, merge or deploy from the implementing
   agent.
2. When a release is wanted, set `GuardianExecGasHeight` to an epoch
   start with a few days' margin, and an abort line 600 blocks before
   it. Keep `TestGuardianExecGas_ShippedHeightUnset` in step with that
   constant (it currently holds the unset placeholder).
3. Every validator, and the nodes that replay or serve queries,
   installs the binary that carries H. Check the running binary's
   sha256, not the app version.
4. After H: a 2-of-2 guardian exec succeeds, `next_sequence` advances,
   and the same exec with a gas limit of 1 fails out of gas without
   moving `next_sequence` or the balances.

## Checks

```
go test ./x/accountauth/ ./app/ -count=1 -timeout 20m
```

- `TestGuardianExecGas_ShippedHeightUnset`, `TestGuardianExecGas_Gate`
- `TestGuardianExecGas_BeforeHeight_GasIndependentOfSignatureCount`
- `TestGuardianExecGas_UnsetHeight_MatchesPreActivationGas`
- `TestGuardianExecGas_AfterHeight_ChargesPerVerify`
- `TestGuardianExecGas_AfterHeight_ScalesLinearly`
- `TestGuardianExecGas_AfterHeight_FailedVerifyStillCharged`
- `TestGuardianExecGas_AfterHeight_OutOfGasDoesNotMutate`
- `TestGuardianExecGas_BeforeHeight_LimitThatFailsAfterHStillSucceeds`
- `TestGuardianExecGas_SessionKeyUnchanged`
- `TestGuardianExecGas_E2E_BeforeHeightUnmetered`
- `TestGuardianExecGas_E2E_AtHeightChargesAndOutOfGasRollsBack`
- `TestGuardianExecGas_E2E_UnsetHeightNeverMetersMainnet`
- `TestGuardianExecGas_E2E_RehearsalMetersFromBlock1`
