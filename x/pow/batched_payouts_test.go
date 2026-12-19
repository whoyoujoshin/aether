package pow_test

import (
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/pow"
)

// From the height, a validator's share above its bond floor is owed in
// the store, not sent inside the find; EndBlock's PayOwed pays each
// validator once with the block's total and clears the entries.
func TestBatchedPayouts_OwedThenPaidOncePerValidator(t *testing.T) {
	k, ctx, bank := setupKeeper(t)
	ctx = ctx.WithChainID(gates.RehearsalPrefix + "payouts").WithBlockHeight(pow.SeatRuleActivationHeight)
	floor := math.NewInt(pow.ValidatorBondFloor)
	vals := []sdk.AccAddress{sdk.AccAddress("batched_payout_val_a"), sdk.AccAddress("batched_payout_val_b"), sdk.AccAddress("batched_payout_val_c")}
	for _, v := range vals {
		k.SetActiveValidator(ctx, v)
		k.AddEscrow(ctx.WithBlockHeight(1), v, floor) // at the floor: every share is paid out
	}

	for i := 0; i < 3; i++ { // three finds in one block
		require.Equal(t, math.NewInt(3_000_000), k.CreditTreasuryShareToValidators(ctx, math.NewInt(3_000_000)))
	}
	require.Empty(t, bank.SendCalls, "nothing is sent inside the finds")
	for _, v := range vals {
		require.Equal(t, math.NewInt(3_000_000), k.GetOwed(ctx, v))
		require.Equal(t, floor, k.GetEscrowBalance(ctx, v))
		unlock, ok := k.GetEscrowUnlockHeight(ctx, v)
		require.True(t, ok)
		require.Equal(t, ctx.BlockHeight()+k.GetBondCooldown(ctx), unlock, "the bond's unlock still moves forward")
	}
	require.Equal(t, math.NewInt(9_000_000), k.OwedTotal(ctx))

	k.PayOwed(ctx)
	require.Len(t, bank.SendCalls, len(vals), "one send per validator for the whole block")
	for _, s := range bank.SendCalls {
		require.Equal(t, int64(3_000_000), s.Coins.AmountOf("uaeth").Int64())
	}
	require.True(t, k.OwedTotal(ctx).IsZero())
	k.PayOwed(ctx)
	require.Len(t, bank.SendCalls, len(vals), "nothing twice")
}

// Off where the gate is off: aether-1 before its height, the retired
// testnet, an empty chain ID. Shares above the floor are sent at once as
// before.
func TestBatchedPayouts_OffSendsAtOnce(t *testing.T) {
	require.Equal(t, int64(331_200), pow.PayoutBatchHeight)
	for _, chainID := range []string{gates.MainnetChainID, "aether-testnet-1", ""} {
		k, ctx, bank := setupKeeper(t)
		h := pow.SeatRuleActivationHeight
		if chainID == gates.MainnetChainID {
			h = pow.PayoutBatchHeight - 1
		}
		ctx = ctx.WithChainID(chainID).WithBlockHeight(h)
		v := sdk.AccAddress("batched_payout_off_v")
		k.SetActiveValidator(ctx, v)
		k.AddEscrow(ctx, v, math.NewInt(pow.ValidatorBondFloor))
		k.CreditTreasuryShareToValidators(ctx, math.NewInt(1_000_000))
		require.Len(t, bank.SendCalls, 1, chainID)
		require.True(t, k.GetOwed(ctx, v).IsZero(), chainID)
	}

	restore := pow.SetPayoutBatchHeightForTest(500_000)
	defer restore()
	k, ctx, bank := setupKeeper(t)
	v := sdk.AccAddress("batched_payout_h_val")
	k.SetActiveValidator(ctx, v)
	k.AddEscrow(ctx, v, math.NewInt(pow.ValidatorBondFloor))
	k.CreditTreasuryShareToValidators(ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(499_999), math.NewInt(1_000_000))
	require.Len(t, bank.SendCalls, 1, "below aether-1's height")
	k.CreditTreasuryShareToValidators(ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(500_000), math.NewInt(1_000_000))
	require.Len(t, bank.SendCalls, 1, "from it: owed")
	require.Equal(t, math.NewInt(1_000_000), k.GetOwed(ctx, v))
}

// Each payout owed in a transaction is named there by a pow_payout event
// (recipient, amount), so a wallet's transaction search still finds the
// money EndBlock pays (wallet.historyLine). Events are outside the app
// hash and the results hash: this changes no block.
func TestBatchedPayouts_EventNamesEachPayout(t *testing.T) {
	k, ctx, _ := setupKeeper(t)
	ctx = ctx.WithChainID(gates.RehearsalPrefix + "payouts").WithBlockHeight(pow.SeatRuleActivationHeight).
		WithEventManager(sdk.NewEventManager())
	floor := math.NewInt(pow.ValidatorBondFloor)
	vals := []sdk.AccAddress{sdk.AccAddress("batched_payout_evt_a"), sdk.AccAddress("batched_payout_evt_b")}
	for _, v := range vals {
		k.SetActiveValidator(ctx, v)
		k.AddEscrow(ctx.WithBlockHeight(1), v, floor)
	}
	k.CreditTreasuryShareToValidators(ctx, math.NewInt(2_000_000))

	got := map[string]string{}
	for _, e := range ctx.EventManager().Events() {
		if e.Type != pow.EventTypePayout {
			continue
		}
		attrs := map[string]string{}
		for _, a := range e.Attributes {
			attrs[a.Key] = a.Value
		}
		require.NotEmpty(t, attrs["sender"])
		got[attrs["recipient"]] = attrs["amount"]
	}
	require.Len(t, got, len(vals))
	for _, v := range vals {
		require.Equal(t, sdk.NewCoin("uaeth", k.GetOwed(ctx, v)).String(), got[v.String()])
	}
}
