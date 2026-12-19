package app

import (
	"testing"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/escrow"
	"github.com/whoyoujoshin/aether/x/pow"
)

// On at BondTakeHeight on aether-1 (331,200), from block 1 on rehearsal
// chains, never elsewhere.
func TestBondTake_Heights(t *testing.T) {
	at := func(chainID string, h int64) sdk.Context {
		return sdk.Context{}.WithChainID(chainID).WithBlockHeight(h)
	}
	require.False(t, bondTakeOn(at(gates.MainnetChainID, 331_199)), "off before H on aether-1")
	require.True(t, bondTakeOn(at(gates.MainnetChainID, 331_200)), "on at H")
	require.True(t, bondTakeOn(at("aether-rc-1", 1)))
	require.False(t, bondTakeOn(at("aether-testnet-1", 10_000_000)))
	require.False(t, bondTakeOn(at("", 10_000_000)))

	orig := bondTakeHeight
	t.Cleanup(func() { bondTakeHeight = orig })
	bondTakeHeight = 300_000
	require.False(t, bondTakeOn(at(gates.MainnetChainID, 299_999)))
	require.True(t, bondTakeOn(at(gates.MainnetChainID, 300_000)))
}

// Through the real bank and escrow keepers on a fresh chain: a bond
// naming the arbiter pays the buyer when the arbiter refunds the hire,
// and every invariant holds before and after.
func TestBondTake_RealKeepers(t *testing.T) {
	const chainID = gates.RehearsalPrefix + "bonds"
	app := newChainApp(t, dbm.NewMemDB(), chainID)
	genesisOn(t, app, chainID)
	finalizeAndCommit(t, app, 1)
	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: chainID, Height: 2, Time: testGenesisTime.Add(2 * time.Minute)})

	seller := sdk.AccAddress("bond_test_seller________________")
	buyer := sdk.AccAddress("bond_test_buyer_________________")
	arbiter := sdk.AccAddress("bond_test_arbiter_______________")
	fund(t, app, ctx, seller, 50_000_000)
	fund(t, app, ctx, buyer, 50_000_000)

	srv := escrow.NewMsgServerImpl(app.EscrowKeeper)
	deadline := ctx.BlockTime().Add(30 * 24 * time.Hour).Unix()
	bond, err := srv.CreateEscrow(ctx, &escrow.MsgCreateEscrow{
		Payer: seller.String(), Payee: jobBoardAddress().String(), Amount: uaeth(20_000_000),
		ExpiresAt: deadline, OnExpiry: escrow.ON_EXPIRY_REFUND, Terms: escrow.BondTerms(seller.String(), arbiter.String()),
	})
	require.NoError(t, err)
	hire, err := srv.CreateEscrow(ctx, &escrow.MsgCreateEscrow{
		Payer: buyer.String(), Payee: seller.String(), Arbiter: arbiter.String(), Amount: uaeth(6_000_000),
		ExpiresAt: deadline, OnExpiry: escrow.ON_EXPIRY_RELEASE, Terms: "job:0123456789abcdef",
	})
	require.NoError(t, err)
	require.NoError(t, app.CheckInvariants(ctx))

	_, err = srv.RefundEscrow(ctx, &escrow.MsgRefundEscrow{Sender: arbiter.String(), Id: hire.Id})
	require.NoError(t, err)
	require.EqualValues(t, 50_000_000+6_000_000, app.BankKeeper.GetBalance(ctx, buyer, "uaeth").Amount.Int64())
	left, ok := app.EscrowKeeper.GetEscrow(ctx, bond.Id)
	require.True(t, ok)
	require.EqualValues(t, 14_000_000, left.Amount.AmountOf("uaeth").Int64())
	require.NoError(t, app.CheckInvariants(ctx))
}

// Bonds version B, batched payouts and capped send grants share one
// release and one height (docs/UPGRADE-AGENT-RULES.md): one validator
// swap before it, one height to watch.
func TestAgentRules_OneHeight(t *testing.T) {
	require.Equal(t, CappedSendAuthzHeight, BondTakeHeight)
	require.Equal(t, CappedSendAuthzHeight, pow.PayoutBatchHeight)
	require.Equal(t, CappedSendAuthzHeight, pow.KeyHeirHeight)
	require.Equal(t, int64(331_200), CappedSendAuthzHeight)
	require.Zero(t, CappedSendAuthzHeight%1440, "an epoch start")
}

// On aether-1 a bond opened before BondTakeHeight is indexed by the first
// block at it (BeginBlock) and taken from after it, through the real app.
func TestBondTake_BondFromBeforeTheHeight(t *testing.T) {
	orig := bondTakeHeight
	t.Cleanup(func() { bondTakeHeight = orig })
	bondTakeHeight = 4

	chainID := gates.MainnetChainID
	app := newChainApp(t, dbm.NewMemDB(), chainID)
	genesisOn(t, app, chainID)
	finalizeAndCommit(t, app, 1)
	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: chainID, Height: 2, Time: testGenesisTime.Add(2 * time.Minute)})

	seller := sdk.AccAddress("bond_test_seller________________")
	buyer := sdk.AccAddress("bond_test_buyer_________________")
	arbiter := sdk.AccAddress("bond_test_arbiter_______________")
	fund(t, app, ctx, seller, 50_000_000)
	fund(t, app, ctx, buyer, 50_000_000)
	srv := escrow.NewMsgServerImpl(app.EscrowKeeper)
	deadline := ctx.BlockTime().Add(30 * 24 * time.Hour).Unix()
	bond, err := srv.CreateEscrow(ctx, &escrow.MsgCreateEscrow{
		Payer: seller.String(), Payee: jobBoardAddress().String(), Amount: uaeth(20_000_000),
		ExpiresAt: deadline, OnExpiry: escrow.ON_EXPIRY_REFUND, Terms: escrow.BondTerms(seller.String(), arbiter.String()),
	})
	require.NoError(t, err)
	for h := int64(2); h <= 4; h++ {
		finalizeAndCommit(t, app, h)
	}

	ctx = app.NewUncachedContext(false, cmtproto.Header{ChainID: chainID, Height: 5, Time: testGenesisTime.Add(5 * time.Minute)})
	hire, err := srv.CreateEscrow(ctx, &escrow.MsgCreateEscrow{
		Payer: buyer.String(), Payee: seller.String(), Arbiter: arbiter.String(), Amount: uaeth(6_000_000),
		ExpiresAt: deadline, OnExpiry: escrow.ON_EXPIRY_RELEASE, Terms: "job:0123456789abcdef",
	})
	require.NoError(t, err)
	_, err = srv.RefundEscrow(ctx, &escrow.MsgRefundEscrow{Sender: arbiter.String(), Id: hire.Id})
	require.NoError(t, err)
	require.EqualValues(t, 50_000_000+6_000_000, app.BankKeeper.GetBalance(ctx, buyer, "uaeth").Amount.Int64())
	left, ok := app.EscrowKeeper.GetEscrow(ctx, bond.Id)
	require.True(t, ok)
	require.EqualValues(t, 14_000_000, left.Amount.AmountOf("uaeth").Int64())
	require.NoError(t, app.CheckInvariants(ctx))
}
