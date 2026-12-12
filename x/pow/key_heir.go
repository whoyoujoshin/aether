package pow

import (
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// A takeover carries what the genesis validator earned
// (docs/UPGRADE-KEY-HEIR.md).
//
// On a fresh chain a genesis validator starts active under an address made
// from its own consensus key (BootstrapValidator). Nobody holds a key for
// that address: it is twenty bytes of an ed25519 public key's hash. When
// a miner registers the same consensus key it takes the validator over,
// seat and power (keyHeir, seats.go), but until now not what the
// validator had earned: rewards escrowed while the genesis address was
// active were released to that keyless address, and stayed there for
// good. On aether-1 the founder's genesis address,
// aether1nfut6h3w969dtsm64qvfa4j5hmjpgwhq4fp3p9, holds 31.85 AETH that way
// (docs/UPGRADE-RECIPIENT-GUARD.md, "After H").
//
// From KeyHeirHeight a reward or released escrow due to a genesis address
// goes to the miner that took its key over (its heir), and at the height
// itself whatever such an address already holds moves to its heir. A
// genesis address with no heir is untouched, as is every other account.

// KeyHeirHeight is the aether-1 height a takeover starts carrying the
// genesis validator's earnings. Not chosen yet: "never" until a release
// sets it. Rehearsal chains (aether-rc-*) have it from block 1 (where the
// sweep has nothing to move: rewards never reach a genesis address once
// it has an heir); the retired testnet and other devnets never do.
const KeyHeirHeight int64 = 1<<63 - 1

var keyHeirHeight = KeyHeirHeight

func keyHeirOn(ctx sdk.Context) bool { return gates.AfterLaunch(ctx, keyHeirHeight) }

// payee is where a reward or released escrow due to a goes: a's heir if
// a is a genesis validator's own address that a miner has taken over,
// else a.
func (k Keeper) payee(ctx sdk.Context, a sdk.AccAddress) sdk.AccAddress {
	if keyHeirOn(ctx) {
		if heir := k.keyHeir(ctx, a); heir != nil {
			return heir
		}
	}
	return a
}

// SweepToKeyHeirs moves everything each taken-over genesis address holds
// to its heir, once, at KeyHeirHeight on aether-1. EndBlock calls it every
// block; it does nothing at any other height or on any other chain.
func (k Keeper) SweepToKeyHeirs(ctx sdk.Context) {
	if ctx.ChainID() != gates.MainnetChainID || ctx.BlockHeight() != keyHeirHeight {
		return
	}
	for _, a := range k.validatorPubkeyAddrs(ctx) {
		heir := k.keyHeir(ctx, a)
		if heir == nil {
			continue
		}
		coins := k.bankKeeper.GetAllBalances(ctx, a)
		if coins.IsZero() {
			continue
		}
		// A send the bank refuses (it can't be, to a miner's own
		// account, but a send restriction could) changes nothing.
		cache, write := ctx.CacheContext()
		if err := k.bankKeeper.SendCoins(cache, a, heir, coins); err != nil {
			k.logger.Error("could not move a genesis validator's balance to the miner that took its key over",
				"genesis", a.String(), "heir", heir.String(), "coins", coins.String(), "error", err)
			continue
		}
		write()
		ctx.EventManager().EmitEvent(sdk.NewEvent("key_heir_swept",
			sdk.NewAttribute("genesis", a.String()),
			sdk.NewAttribute("heir", heir.String()),
			sdk.NewAttribute("amount", coins.String()),
		))
		k.logger.Info("moved a genesis validator's balance to the miner that took its key over",
			"genesis", a.String(), "heir", heir.String(), "coins", coins.String())
	}
}

// validatorPubkeyAddrs is every address with a consensus key stored, in
// store order.
func (k Keeper) validatorPubkeyAddrs(ctx sdk.Context) []sdk.AccAddress {
	store := ctx.KVStore(k.storeKey)
	it := store.Iterator(KeyValidatorPubkeyPrefix, storetypes.PrefixEndBytes(KeyValidatorPubkeyPrefix))
	defer it.Close()
	var out []sdk.AccAddress
	for ; it.Valid(); it.Next() {
		out = append(out, sdk.AccAddress(append([]byte(nil), it.Key()[len(KeyValidatorPubkeyPrefix):]...)))
	}
	return out
}
