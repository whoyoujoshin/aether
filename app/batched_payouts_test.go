package app

import (
	"fmt"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/pow"
)

// The gas one find spends paying the active validators' shares, through
// the real bank: a send per validator before the batched-payout height,
// a store write per validator after it, with the sends in EndBlock. And
// every validator ends the block paid the same, with every invariant
// holding.
func TestBatchedPayouts_GasPerFind(t *testing.T) {
	const chainID = gates.RehearsalPrefix + "payouts"
	for _, n := range []int{6, 21} {
		app := newChainApp(t, dbm.NewMemDB(), chainID)
		genesisOn(t, app, chainID)
		finalizeAndCommit(t, app, 1)
		ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: chainID, Height: 2, Time: testGenesisTime.Add(2 * time.Minute)})

		floor := sdkmath.NewInt(pow.ValidatorBondFloor)
		var vals []sdk.AccAddress
		for i := 0; i < n; i++ {
			v := sdk.AccAddress(fmt.Sprintf("batched_payout_validator_%08d", i))
			vals = append(vals, v)
			app.PowKeeper.SetActiveValidator(ctx, v)
			require.NoError(t, app.BankKeeper.MintCoins(ctx, pow.ModuleName, sdk.NewCoins(sdk.NewCoin("uaeth", floor))))
			app.PowKeeper.AddEscrow(ctx, v, floor)
		}
		share := sdkmath.NewInt(1_000_000)
		require.NoError(t, app.BankKeeper.MintCoins(ctx, pow.ModuleName, sdk.NewCoins(sdk.NewCoin("uaeth", share.MulRaw(int64(2*n))))))

		gasFor := func(c sdk.Context) uint64 {
			c = c.WithGasMeter(storetypes.NewGasMeter(50_000_000))
			app.PowKeeper.CreditTreasuryShareToValidators(c, share.MulRaw(int64(n)))
			return c.GasMeter().GasConsumed()
		}
		before := gasFor(ctx.WithChainID(gates.MainnetChainID)) // the height unset on aether-1: sent at once
		after := gasFor(ctx)                                    // a rehearsal chain: owed, paid in EndBlock
		t.Logf("%d validators: %d gas sending each share, %d owing it (%d and %d a validator)", n, before, after, before/uint64(n), after/uint64(n))
		require.Less(t, after*3, before, "owing costs a fraction of sending")
		require.Less(t, after, uint64(400_000), "a find stays well under the 1,000,000 fee-free ceiling at the seat rule's 21")

		require.NoError(t, app.CheckInvariants(ctx), "owed payouts are counted against the pow module")
		app.PowKeeper.PayOwed(ctx)
		for _, v := range vals {
			require.Equal(t, share.MulRaw(2), app.BankKeeper.GetBalance(ctx, v, "uaeth").Amount, "paid the same either way")
		}
		require.NoError(t, app.CheckInvariants(ctx))
	}
}
