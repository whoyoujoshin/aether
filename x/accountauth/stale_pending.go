package accountauth

import (
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// A rotation that applies drops the old key's pending recovery-set change.
//
// A key change retires what the old key set up (keygen.go), and
// MsgRecoverKey drops every pending change. A scheduled rotation applying
// did not: a recovery-set change the old key had scheduled stayed pending
// and applied later, under the new key. A thief holding the old key
// could schedule its own guardians just before the owner's rotation
// applied, and about a day after the owner had moved to a new key those
// guardians could recover the account onto the thief's key at once.
//
// From KeyChangeDropsPendingHeight, when a scheduled rotation applies, a
// recovery-set change still pending is dropped with a
// key_rotation_cancelled event (reason "key_changed"). That is any set
// change scheduled in or after the rotation's own block; one scheduled
// earlier has applied by then. The owner schedules it again with the new
// key.

// KeyChangeDropsPendingHeight is the aether-1 height the rule applies
// from. Unset ("never") until a release chooses it: an older binary
// would apply the set change this one drops. Rehearsal chains
// (aether-rc-*) have it from block 1; the retired testnet, other devnets
// and an empty chain ID never do.
const KeyChangeDropsPendingHeight = gates.ConsensusHardeningHeight

// keyChangeDropsPendingHeight is what the gate reads, so tests can move it.
var keyChangeDropsPendingHeight = KeyChangeDropsPendingHeight

// SetKeyChangeDropsPendingHeightForTest moves the gate and returns a
// function that puts it back.
func SetKeyChangeDropsPendingHeightForTest(h int64) (restore func()) {
	orig := keyChangeDropsPendingHeight
	keyChangeDropsPendingHeight = h
	return func() { keyChangeDropsPendingHeight = orig }
}

// KeyChangeDropsPendingOn reports whether the rule applies to ctx's block.
func KeyChangeDropsPendingOn(ctx sdk.Context) bool {
	return gates.Hardening(ctx, keyChangeDropsPendingHeight)
}

// dropStaleRecovery drops the pending recovery-set change of an account
// whose scheduled rotation has just applied. The rotation's own due entry
// is already gone, so the set change's is removed whatever its height.
func (k Keeper) dropStaleRecovery(ctx sdk.Context, account sdk.AccAddress, st *RotationState) {
	p := st.PendingRecovery
	if p == nil {
		return
	}
	k.clearDue(ctx, p.ApplyHeight, account)
	st.PendingRecovery = nil
	ctx.EventManager().EmitEvent(sdk.NewEvent(EventTypeRotationCancelled,
		sdk.NewAttribute(AttributeAccount, account.String()), sdk.NewAttribute(AttributeReason, "key_changed")))
}
