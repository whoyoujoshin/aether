package pow

import (
	"bytes"

	cometed25519 "github.com/cometbft/cometbft/crypto/ed25519"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// removeTakenOverKey closes a gap in the evidence path on chains that
// start with genesis validators (from the consensus hardening height).
//
// A genesis validator is active under the address made from its consensus
// key. When its operator's miner registers that key (the takeover), the
// key -> miner index names the miner at once, but the miner is seated
// only at the next boundary: until then the genesis address is the active
// one and the key holds its power in CometBFT's set. Evidence against the
// key in that window finds the miner, which isn't active, so
// ProcessMisbehavior bans it and schedules no removal: the key would keep
// its power, and at the boundary the genesis address leaves the active
// set with no update, so nothing would ever take the key out.
//
// Here: if the guard's record says CometBFT still holds the banned
// miner's key, that key's removal is scheduled (as a revocation of the
// key itself, so a later key change can't redirect it) and the genesis
// address stops being active. A key the record doesn't hold gets no
// update, which is what `wasActive` is there to ensure.
func (k Keeper) removeTakenOverKey(ctx sdk.Context, minerAddr sdk.AccAddress, consensusAddr []byte) {
	if !setGuardOn(ctx) {
		return
	}
	pubkey, ok := k.GetValidatorPubkey(ctx, minerAddr)
	if !ok || len(pubkey) != cometed25519.PubKeySize {
		return
	}
	if !bytes.Equal(cometed25519.PubKey(pubkey).Address(), consensusAddr) {
		return // the miner has moved to another key since; this one was revoked then
	}
	if !ctx.KVStore(k.storeKey).Has(cometKeyKey(pubkey)) {
		return
	}
	k.MarkPendingKeyRevocation(ctx, minerAddr, pubkey)
	if genesis := sdk.AccAddress(consensusAddr); k.IsActiveValidator(ctx, genesis) {
		k.RemoveActiveValidator(ctx, genesis)
	}
	k.logger.Error("evidence against a taken-over genesis key: removing the key from the validator set",
		"miner", minerAddr.String())
}
