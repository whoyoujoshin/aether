package accountauth

import (
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// A recovered account signs nothing else in the recovery's transaction.
//
// MsgRecoverKey is signed by its submitter, which nothing in the
// guardians' signatures names, and its guardian signatures and new-key
// proof are public once it is broadcast. A thief still holding the
// account's old key could copy them into a transaction signed by the
// account with that key, and put messages of the account's after the
// recovery: an authz grant, a fee allowance, a new authenticator, a
// rotation. The ante handler checks the old key (still the stored one),
// the recovery then changes the key and the generation, and the messages
// that follow run for the account and are recorded under the new
// generation, so they outlive the recovery (keygen.go).
//
// From RecoverKeyAloneHeight a transaction that carries a MsgRecoverKey
// is refused if the recovered account signs any other message in it
// (app.checkRotationMsgs). The account may still submit its own recovery,
// alone.

// RecoverKeyAloneHeight is the aether-1 height the rule applies from.
// Unset ("never") until a release chooses it: every node needs a binary
// with it first, since an older one runs a transaction this one refuses.
// Rehearsal chains (aether-rc-*) have it from block 1; the retired
// testnet, other devnets and an empty chain ID never do.
const RecoverKeyAloneHeight = gates.ConsensusHardeningHeight

// recoverKeyAloneHeight is what the gate reads, so tests can move it.
var recoverKeyAloneHeight = RecoverKeyAloneHeight

// SetRecoverKeyAloneHeightForTest moves the gate and returns a function
// that puts it back.
func SetRecoverKeyAloneHeightForTest(h int64) (restore func()) {
	orig := recoverKeyAloneHeight
	recoverKeyAloneHeight = h
	return func() { recoverKeyAloneHeight = orig }
}

// RecoverKeyAloneOn reports whether the rule applies to ctx's block.
func RecoverKeyAloneOn(ctx sdk.Context) bool {
	return gates.Hardening(ctx, recoverKeyAloneHeight)
}
