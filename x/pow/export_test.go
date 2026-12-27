package pow

import (
	storetypes "cosmossdk.io/store/types"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// BuildValidAuxPowForTest lets the external test package build real,
// internally consistent AuxPoW proofs for handler tests.
var BuildValidAuxPowForTest = buildValidAuxPow

// StoreKeyForTest lets the external test package check exactly what a
// handler wrote.
func (k Keeper) StoreKeyForTest() storetypes.StoreKey { return k.storeKey }

// Signing proof's counters and the boundary's held set, for the external
// test package.
func (k Keeper) RecordProofBlockForTest(ctx sdk.Context) { k.recordProofBlock(ctx) }
func (k Keeper) RecordProofSignatureForTest(ctx sdk.Context, a sdk.AccAddress) {
	k.recordProofSignature(ctx, a)
}
func (k Keeper) UnprovenSignersForTest(ctx sdk.Context, epoch int64, addrs ...sdk.AccAddress) map[string]bool {
	prev := make([]seat, len(addrs))
	for i, a := range addrs {
		prev[i] = seat{Addr: a, Power: 1}
	}
	return k.unprovenSigners(ctx, epoch, prev)
}

// SetNilSignedHeightForTest moves NilSignedHeight for one test and puts
// it back when the test ends.
func SetNilSignedHeightForTest(t interface{ Cleanup(func()) }, h int64) {
	old := nilSignedHeight
	nilSignedHeight = h
	t.Cleanup(func() { nilSignedHeight = old })
}

// EndBlockUpdatesForTest is EndBlock's work before the validator-set
// guard: the deduped updates, as every binary before the guard returned
// them.
func (am AppModule) EndBlockUpdatesForTest(ctx sdk.Context) []abci.ValidatorUpdate {
	updates, _ := DedupeValidatorUpdates(am.endBlockUpdates(ctx))
	return updates
}

// MayRemoveForDowntimeForTest is the downtime removal cap's answer for a.
func (k Keeper) MayRemoveForDowntimeForTest(ctx sdk.Context, a sdk.AccAddress) bool {
	return k.mayRemoveForDowntime(ctx, a)
}

// SetValidatorPowerForTest records a's voting power, as a boundary does.
func (k Keeper) SetValidatorPowerForTest(ctx sdk.Context, a sdk.AccAddress, power int64) {
	k.setValidatorPower(ctx, a, power)
}

// KeepRemovalOnOldKeyForTest is RegisterValidatorPubkey's check for a
// removal pending from this block.
func (k Keeper) KeepRemovalOnOldKeyForTest(ctx sdk.Context, a sdk.AccAddress, newPubkey []byte) {
	k.keepRemovalOnOldKey(ctx, a, newPubkey)
}
