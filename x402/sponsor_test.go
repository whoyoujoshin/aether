package x402

import (
	"context"
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

func (s signer) signWith(t *testing.T, msgs []sdk.Msg, number, sequence, timeoutHeight, gas uint64, feeAmt int64, granter sdk.AccAddress) []byte {
	t.Helper()
	if gas == 0 {
		gas = 200000
	}
	signed, err := s.w.BuildAndSignMsgsTx("payer", msgs, wallet.TxParams{
		ChainID: testChain, AccountNumber: number, Sequence: sequence, GasLimit: gas,
		Fees: sdk.NewCoins(sdk.NewCoin("uaeth", math.NewInt(feeAmt))), FeeGranter: granter,
		TimeoutHeight: timeoutHeight,
	})
	require.NoError(t, err)
	return signed.Bytes
}

func sponsorReq(granter string) PaymentRequirements {
	req := requirement()
	req.Extra = FeeSponsorship{Granter: granter}.ApplyExtra(map[string]any{"symbol": "AETH"})
	return req
}

func sponsoring(t *testing.T, chain Chain, granter string) *Facilitator {
	t.Helper()
	f := NewFacilitator(testChain, chain)
	s, err := ParseFeeSponsorship(granter, 0, 0, 0, 0)
	require.NoError(t, err)
	f.Sponsor = s
	return f
}

func TestSponsoredExactPaymentIsAccepted(t *testing.T) {
	s := newSigner(t)
	granter := sdk.AccAddress("x402_fee_granter_addr").String()
	chain := &fakeChain{number: 7, sequence: 3, height: 100}
	f := sponsoring(t, chain, granter)
	req := sponsorReq(granter)
	tx := s.signWith(t, []sdk.Msg{send(s.addr, payTo, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500)))}, 7, 3, 0, 200000, 20, sdk.MustAccAddressFromBech32(granter))

	got := f.Verify(context.Background(), payloadFor(req, tx), req)
	require.Equal(t, VerifyResponse{IsValid: true, Payer: s.addr}, got)

	sup := f.Supported()
	require.Equal(t, granter, sup.Kinds[0].Extra[FeeGranterKey])
	require.Equal(t, "1000", sup.Kinds[0].Extra[MaxFeeKey])
	require.Equal(t, "400000", sup.Kinds[0].Extra[MaxGasKey])
	require.Equal(t, "payer", sup.Kinds[0].Extra["feePayer"])
}

func TestUnsponsoredExactStillWorksWhenSponsorshipIsOn(t *testing.T) {
	s := newSigner(t)
	granter := sdk.AccAddress("x402_fee_granter_addr").String()
	f := sponsoring(t, &fakeChain{number: 7, sequence: 3, height: 100}, granter)
	req := requirement() // an old offer, no feeGranter
	tx := s.sign(t, []sdk.Msg{send(s.addr, payTo, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500)))}, 7, 3, 0)
	require.True(t, f.Verify(context.Background(), payloadFor(req, tx), req).IsValid)

	off := NewFacilitator(testChain, &fakeChain{number: 7, sequence: 3, height: 100})
	require.True(t, off.Verify(context.Background(), payloadFor(req, tx), req).IsValid)
	require.Nil(t, off.Supported().Kinds[0].Extra[FeeGranterKey])
}

func TestSponsoredExactRefusesAbuse(t *testing.T) {
	s := newSigner(t)
	granterAddr := sdk.AccAddress("x402_fee_granter_addr")
	granter := granterAddr.String()
	other := sdk.AccAddress("someone_else_granter_").String()
	chain := &fakeChain{number: 7, sequence: 3, height: 100}
	f := sponsoring(t, chain, granter)
	req := sponsorReq(granter)
	msg := send(s.addr, payTo, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500)))
	ctx := context.Background()

	// Sponsorship off: any granter is refused, as before.
	off := NewFacilitator(testChain, chain)
	sponsored := s.signWith(t, []sdk.Msg{msg}, 7, 3, 0, 200000, 20, granterAddr)
	require.Equal(t, ReasonFee, off.Verify(ctx, payloadFor(req, sponsored), req).InvalidReason)

	// Wrong granter.
	wrong := s.signWith(t, []sdk.Msg{msg}, 7, 3, 0, 200000, 20, sdk.MustAccAddressFromBech32(other))
	require.Equal(t, ReasonFee, f.Verify(ctx, payloadFor(req, wrong), req).InvalidReason)

	// Offer did not advertise the granter.
	plain := requirement()
	require.Equal(t, ReasonFee, f.Verify(ctx, payloadFor(plain, sponsored), plain).InvalidReason)

	// Fee over the cap (default 1000 uaeth).
	fat := s.signWith(t, []sdk.Msg{msg}, 7, 3, 0, 200000, 1001, granterAddr)
	require.Equal(t, ReasonFee, f.Verify(ctx, payloadFor(req, fat), req).InvalidReason)

	// Gas over the cap (default 400,000).
	gassy := s.signWith(t, []sdk.Msg{msg}, 7, 3, 0, 400001, 20, granterAddr)
	require.Equal(t, ReasonGas, f.Verify(ctx, payloadFor(req, gassy), req).InvalidReason)

	// Accepted copy names a different granter.
	mismatch := payloadFor(req, sponsored)
	mismatch.Accepted.Extra = sponsorReq(other).Extra
	require.Equal(t, ReasonFee, f.Verify(ctx, mismatch, req).InvalidReason)
}

type grantChain struct {
	fakeChain
	allow bool
	err   error
}

func (g *grantChain) HasFeeAllowance(context.Context, string, string) (bool, error) {
	return g.allow, g.err
}

func TestSponsoredExactRequiresAnAllowanceWhenTheChainCanSay(t *testing.T) {
	s := newSigner(t)
	granterAddr := sdk.AccAddress("x402_fee_granter_addr")
	granter := granterAddr.String()
	req := sponsorReq(granter)
	tx := s.signWith(t, []sdk.Msg{send(s.addr, payTo, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500)))}, 7, 3, 0, 200000, 20, granterAddr)

	none := &grantChain{fakeChain: fakeChain{number: 7, sequence: 3, height: 100}}
	f := sponsoring(t, none, granter)
	require.Equal(t, ReasonFee, f.Verify(context.Background(), payloadFor(req, tx), req).InvalidReason)

	none.allow = true
	require.True(t, f.Verify(context.Background(), payloadFor(req, tx), req).IsValid)
}

func TestSponsoredExactRateLimitPerPayer(t *testing.T) {
	s := newSigner(t)
	granterAddr := sdk.AccAddress("x402_fee_granter_addr")
	granter := granterAddr.String()
	f := sponsoring(t, &fakeChain{number: 7, sequence: 3, height: 100}, granter)
	f.Sponsor.PerPayerPerMin = 1
	f.Sponsor.Burst = 1
	req := sponsorReq(granter)
	msg := send(s.addr, payTo, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500)))
	ctx := context.Background()

	first := s.signWith(t, []sdk.Msg{msg}, 7, 3, 0, 200000, 20, granterAddr)
	require.True(t, f.Verify(ctx, payloadFor(req, first), req).IsValid)
	// The same payment again does not count twice.
	require.True(t, f.Verify(ctx, payloadFor(req, first), req).IsValid)

	second := s.signWith(t, []sdk.Msg{msg}, 7, 4, 0, 200000, 20, granterAddr)
	require.Equal(t, ReasonFee, f.Verify(ctx, payloadFor(req, second), req).InvalidReason)
}

func TestSponsoredSettleBroadcasts(t *testing.T) {
	s := newSigner(t)
	granterAddr := sdk.AccAddress("x402_fee_granter_addr")
	granter := granterAddr.String()
	chain := &fakeChain{number: 7, sequence: 3, height: 100}
	f := sponsoring(t, chain, granter)
	f.PollInterval = 1
	req := sponsorReq(granter)
	tx := s.signWith(t, []sdk.Msg{send(s.addr, payTo, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500)))}, 7, 3, 0, 200000, 20, granterAddr)
	got := f.Settle(context.Background(), payloadFor(req, tx), settling(req, "sponsored-1"))
	require.True(t, got.Success, got.ErrorReason)
	require.Equal(t, TxHash(tx), got.Transaction)
}

func TestParseFeeSponsorship(t *testing.T) {
	_, err := ParseFeeSponsorship("not-an-address", 0, 0, 0, 0)
	require.Error(t, err)
	_, err = ParseFeeSponsorship("", 1000, 0, 0, 0)
	require.Error(t, err)
	s, err := ParseFeeSponsorship("", 0, 0, 0, 0)
	require.NoError(t, err)
	require.Empty(t, s.Granter)
}
