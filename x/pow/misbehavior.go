package pow

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// burnerModule is the module account a double-signer's escrow is burned
// from: x/governance's, which holds the Burner permission
// (app/app.go maccPerms). x/pow's own account has only Minter, and the
// SDK's BurnCoins panics, rather than returning an error, for an account
// without Burner. A test in app holds this equal to governance.ModuleName.
const burnerModule = "governance"

// burnForfeited burns a double-signer's escrow by moving it to the
// burner module's account and burning it there. Any failure, a panic
// included, leaves the coins in x/pow's account and is logged: a block
// carrying evidence must never stop the chain.
func (k Keeper) burnForfeited(ctx sdk.Context, miner sdk.AccAddress, coins sdk.Coins) {
	cache, write := ctx.CacheContext()
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("panic: %v", p)
			}
		}()
		if err := k.bankKeeper.SendCoinsFromModuleToModule(cache, ModuleName, burnerModule, coins); err != nil {
			return err
		}
		return k.bankKeeper.BurnCoins(cache, burnerModule, coins)
	}()
	if err != nil {
		k.logger.Error("failed to burn forfeited escrow", "miner", miner.String(), "error", err)
		return
	}
	write()
}
