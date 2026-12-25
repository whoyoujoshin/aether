package accountauth

import (
	"math"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// Guardian exec signature metering (docs/AUDIT-2026-12.md A8,
// docs/UPGRADE-GUARDIAN-EXEC-GAS.md).
//
// MsgExecAuthenticated's guardian_threshold path verifies every attached
// signature whose pubkey is registered, including duplicates, and never
// stops at the threshold. None of those ML-DSA-44 verifies is charged.
// A transaction can therefore force unbounded handler crypto for the
// cost of its bytes, which is a consensus-sensitive DoS: every node
// does the work, and gas does not grow with it.
//
// recoveryApproves already charges SignatureVerifyGas (2,000, the ante's
// price for one ML-DSA-44 verify), skips a guardian already counted, and
// stops once the threshold is met. From GuardianExecGasHeight the exec
// path does the same. Which transactions meet the threshold does not
// change: a duplicate never counted, and signatures past the threshold
// never changed the outcome. What changes is gas, and a transaction
// whose gas limit cannot cover the verifies fails out of gas before
// next_sequence moves or any inner message runs.
//
// Before the height the old loop is kept exactly, so a replay of
// aether-1 matches the chain.

// GuardianExecGasHeight is the aether-1 height guardian-exec metering
// switches on. The shipped value is math.MaxInt64: unset, waiting for
// the release desk. While it is unset every chain keeps the unmetered
// path, including aether-1 and rehearsal chains. Once the desk sets H,
// aether-1 has it from H, rehearsal chains (aether-rc-*) from block 1,
// and the retired testnet, other devnets and an empty chain ID never do.
const GuardianExecGasHeight int64 = math.MaxInt64

// guardianExecGasHeight is what the gate reads, so tests can move it
// and restore it afterwards.
var guardianExecGasHeight = GuardianExecGasHeight

// GuardianExecGasOn reports whether guardian-exec metering applies to
// ctx's block. An unset height (0 or math.MaxInt64) is off everywhere.
func GuardianExecGasOn(ctx sdk.Context) bool {
	if guardianExecGasHeight <= 0 || guardianExecGasHeight == math.MaxInt64 {
		return false
	}
	return gates.AfterLaunch(ctx, guardianExecGasHeight)
}

// SetGuardianExecGasHeight lets tests open the gate at a small aether-1
// height. The shipped constant stays unset.
func SetGuardianExecGasHeight(h int64) (restore func()) {
	orig := guardianExecGasHeight
	guardianExecGasHeight = h
	return func() { guardianExecGasHeight = orig }
}
