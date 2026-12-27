package pow

import (
	"bytes"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// A removal names the key the miner held when it was removed.
//
// A removal is scheduled in BeginBlock, by evidence (ProcessMisbehavior)
// or the liveness rule (CheckValidatorLiveness), under the miner's
// address, and EndBlock of the same block sends it for whatever key the
// miner has registered by then. The block's transactions run in between,
// and one can be that miner registering another consensus key: it is no
// longer active, so the key change schedules no revocation of the old
// key, and EndBlock's removal would name the new key. CometBFT has never
// held that key, refuses the block's updates ("failed to find validator
// to remove"), and every node halts at that block for good; the old key
// would keep its power besides.
//
// A validator can arrange it alone, at no cost: it proposes the block in
// which its own missed signatures cross the liveness threshold (or the
// one carrying evidence of its own double-sign) and puts its key
// registration in it.
//
// keepRemovalOnOldKey is RegisterValidatorPubkey's part: when the miner
// has a removal pending and is moving to a different key, the removal
// becomes a revocation of the old key, which EndBlock sends for exactly
// that key (MarkPendingKeyRevocation). It has no height: the only blocks
// it changes are ones no binary without it can get past, so there is no
// committed block it reads differently (and it charges an ordinary
// registration no gas, see below). Where revocations aren't sent at
// all (below RotationRevocationActivationHeight on the retired testnet)
// it does nothing.
func (k Keeper) keepRemovalOnOldKey(ctx sdk.Context, minerAddr sdk.AccAddress, newPubkey []byte) {
	if !gates.On(ctx, RotationRevocationActivationHeight) {
		return
	}
	// Looked up without charging gas: a transaction's gas_used is part of
	// consensus (the block's results hash), and an ordinary registration,
	// with no removal pending, must use exactly the gas it did before
	// this check existed.
	pending := append(append([]byte{}, KeyPendingRemovalPrefix...), minerAddr.Bytes()...)
	if !ctx.WithGasMeter(storetypes.NewInfiniteGasMeter()).KVStore(k.storeKey).Has(pending) {
		return
	}
	store := ctx.KVStore(k.storeKey)
	oldPubkey, ok := k.GetValidatorPubkey(ctx, minerAddr)
	if !ok || bytes.Equal(oldPubkey, newPubkey) {
		return
	}
	k.MarkPendingKeyRevocation(ctx, minerAddr, oldPubkey)
	store.Delete(pending)
	k.logger.Info("a validator removed in this block registered another consensus key: its removal stays on the key it held",
		"miner", minerAddr.String(), "height", ctx.BlockHeight())
}
