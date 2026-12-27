package app

import (
	"math"
	"strings"
	"testing"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/accountauth"
	"github.com/whoyoujoshin/aether/x/escrow"
	"github.com/whoyoujoshin/aether/x/governance"
	"github.com/whoyoujoshin/aether/x/pow"
)

// The consensus hardening release has one height
// (gates.ConsensusHardeningHeight, docs/UPGRADE-CONSENSUS-HARDENING.md):
// the validator-set guard (x/pow/set_guard.go: exact seat totals, the
// record of keys holding power, the last validator's key), the bond
// rule's comparison by address, a recovery alone in its transaction, a
// rotation dropping the old key's pending recovery-set change, and
// governance's open-proposal index with its deposit floor and size
// limits, the upper bounds on x/pow's params, and the recipient guard's
// indexed escrow lookup (escrow_lookup.go). One validator swap before it. Unset ("never" on aether-1)
// until a release sets it, for all of them at once.
func TestConsensusHardening_OneHeight(t *testing.T) {
	h := gates.ConsensusHardeningHeight
	require.Equal(t, h, pow.ValidatorSetGuardHeight)
	require.Equal(t, h, BondAddressCompareHeight)
	require.Equal(t, h, accountauth.RecoverKeyAloneHeight)
	require.Equal(t, h, accountauth.KeyChangeDropsPendingHeight)
	require.Equal(t, h, governance.ProposalQueueHeight)
	require.Equal(t, h, pow.ParamBoundsHeight)
	require.Equal(t, h, EscrowLookupHeight)
	if h != math.MaxInt64 {
		require.Zero(t, h%1440, "an epoch start: the first boundary under exact totals is a whole epoch later")
		require.Greater(t, h, BondTakeHeight, "after the bond rule it amends")
		require.Greater(t, h, pow.SigningProofHeight, "after the rules the guard builds on")
	}
}

// Every rule of the release is off on aether-1 below the height and on
// from it, on from block 1 on a rehearsal chain, and never on anywhere
// else. Read through the exported gates the state machine itself uses.
func TestConsensusHardening_GatesFollowTheChain(t *testing.T) {
	const h = int64(2_880)
	defer pow.SetValidatorSetGuardHeightForTest(h)()
	defer accountauth.SetRecoverKeyAloneHeightForTest(h)()
	defer accountauth.SetKeyChangeDropsPendingHeightForTest(h)()
	defer governance.SetProposalQueueHeightForTest(h)()
	defer pow.SetParamBoundsHeightForTest(h)()
	orig := bondAddressCompareHeight
	defer func() { bondAddressCompareHeight = orig }()
	bondAddressCompareHeight = h
	origLookup := escrowLookupHeight
	defer func() { escrowLookupHeight = origLookup }()
	escrowLookupHeight = h

	at := func(chainID string, height int64) sdk.Context {
		return sdk.NewContext(nil, cmtproto.Header{ChainID: chainID, Height: height}, false, nil)
	}
	gatesOn := func(ctx sdk.Context) []bool {
		return []bool{
			pow.ValidatorSetGuardOn(ctx),
			bondAddressCompareOn(ctx),
			accountauth.RecoverKeyAloneOn(ctx),
			accountauth.KeyChangeDropsPendingOn(ctx),
			governance.ProposalQueueOn(ctx),
			pow.ParamBoundsOn(ctx),
			escrowLookupGate(ctx),
		}
	}
	all := func(v bool) []bool { return []bool{v, v, v, v, v, v, v} }
	require.Equal(t, all(false), gatesOn(at(gates.MainnetChainID, h-1)))
	require.Equal(t, all(true), gatesOn(at(gates.MainnetChainID, h)))
	require.Equal(t, all(true), gatesOn(at("aether-rc-1", 1)))
	for _, id := range []string{gates.TestnetChainID, "", "aether-devnet-1"} {
		require.Equal(t, all(false), gatesOn(at(id, 50_000_000)), id)
	}
}

// Through the real app on aether-1: a bond whose terms spell the arbiter
// in upper case is not taken from below the height and is from it; on
// the retired testnet's chain ID, never.
func TestBondAddressCompare_FromItsHeight(t *testing.T) {
	origTake, origCompare := bondTakeHeight, bondAddressCompareHeight
	t.Cleanup(func() { bondTakeHeight, bondAddressCompareHeight = origTake, origCompare })
	bondTakeHeight, bondAddressCompareHeight = 1, 6

	chainID := gates.MainnetChainID
	app := newChainApp(t, dbm.NewMemDB(), chainID)
	genesisOn(t, app, chainID)
	finalizeAndCommit(t, app, 1)
	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: chainID, Height: 2, Time: testGenesisTime.Add(2 * time.Minute)})

	seller := sdk.AccAddress("bond_cmp_seller_________________")
	buyer := sdk.AccAddress("bond_cmp_buyer__________________")
	arbiter := sdk.AccAddress("bond_cmp_arbiter________________")
	fund(t, app, ctx, seller, 50_000_000)
	fund(t, app, ctx, buyer, 50_000_000)
	srv := escrow.NewMsgServerImpl(app.EscrowKeeper)
	deadline := ctx.BlockTime().Add(30 * 24 * time.Hour).Unix()
	bond, err := srv.CreateEscrow(ctx, &escrow.MsgCreateEscrow{
		Payer: seller.String(), Payee: jobBoardAddress().String(), Amount: uaeth(20_000_000),
		ExpiresAt: deadline, OnExpiry: escrow.ON_EXPIRY_REFUND, Terms: escrow.BondTerms(seller.String(), strings.ToUpper(arbiter.String())),
	})
	require.NoError(t, err)

	refundAHire := func(ctx sdk.Context) {
		t.Helper()
		hire, err := srv.CreateEscrow(ctx, &escrow.MsgCreateEscrow{
			Payer: buyer.String(), Payee: seller.String(), Arbiter: arbiter.String(), Amount: uaeth(6_000_000),
			ExpiresAt: deadline, OnExpiry: escrow.ON_EXPIRY_RELEASE, Terms: "job:0123456789abcdef",
		})
		require.NoError(t, err)
		_, err = srv.RefundEscrow(ctx, &escrow.MsgRefundEscrow{Sender: arbiter.String(), Id: hire.Id})
		require.NoError(t, err)
	}
	held := func(ctx sdk.Context) int64 {
		e, ok := app.EscrowKeeper.GetEscrow(ctx, bond.Id)
		require.True(t, ok)
		return e.Amount.AmountOf("uaeth").Int64()
	}

	at5 := ctx.WithBlockHeight(5)
	refundAHire(at5)
	require.EqualValues(t, 20_000_000, held(at5), "below the height: compared as strings, nothing taken")
	require.EqualValues(t, 50_000_000, app.BankKeeper.GetBalance(at5, buyer, "uaeth").Amount.Int64())

	at6 := ctx.WithBlockHeight(6)
	refundAHire(at6)
	require.EqualValues(t, 14_000_000, held(at6), "from the height: the same arbiter, however spelled")
	require.EqualValues(t, 56_000_000, app.BankKeeper.GetBalance(at6, buyer, "uaeth").Amount.Int64())
	require.NoError(t, app.CheckInvariants(at6))

	// The gate itself: never on the testnet or an unnamed chain, block 1 on a rehearsal.
	require.False(t, bondAddressCompareOn(ctx.WithChainID("aether-testnet-1").WithBlockHeight(1<<40)))
	require.False(t, bondAddressCompareOn(ctx.WithChainID("").WithBlockHeight(1<<40)))
	require.True(t, bondAddressCompareOn(ctx.WithChainID(gates.RehearsalPrefix+"x").WithBlockHeight(1)))
}
