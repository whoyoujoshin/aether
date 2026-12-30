package x402

import (
	"context"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// With RequireTimeout, a payment that could be held and broadcast long
// after the request is refused: none, or one further ahead than its
// window. What Aether's clients sign (ExactTimeoutHeight) passes, even
// from a buyer whose node is a few blocks ahead.
func TestRequireTimeout(t *testing.T) {
	s := newSigner(t)
	chain := &fakeChain{number: 7, sequence: 3, height: 100}
	f := NewFacilitator(testChain, chain)
	req := requirement() // maxTimeoutSeconds 60
	ctx := context.Background()
	msg := send(s.addr, payTo, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500)))
	verify := func(timeout uint64) VerifyResponse {
		return f.Verify(ctx, payloadFor(req, s.sign(t, []sdk.Msg{msg}, 7, 3, timeout)), req)
	}

	// Off (the default): no timeout and a far one both pass, as before.
	require.True(t, verify(0).IsValid)
	require.True(t, verify(1_000_000).IsValid)

	f.RequireTimeout = true
	require.Equal(t, ReasonTimeout, verify(0).InvalidReason, "no timeout_height")
	require.Equal(t, ReasonTimeout, verify(1_000_000).InvalidReason, "far past the window")

	// The buyer's rule at the facilitator's height (100 + 60 + 20), and
	// from a buyer 20 blocks ahead: both pass. One block more doesn't.
	require.Equal(t, uint64(180), ExactTimeoutHeight(100, 60))
	require.True(t, verify(ExactTimeoutHeight(100, 60)).IsValid)
	require.True(t, verify(ExactTimeoutHeight(120, 60)).IsValid)
	require.Equal(t, uint64(200), RequireTimeoutLimit(100, 60))
	require.Equal(t, ReasonTimeout, verify(201).InvalidReason)

	// Passed is still "expired", not "timeout".
	require.Equal(t, ReasonExpired, verify(100).InvalidReason)

	// The window follows the requirement, clamped as buyers clamp it.
	long := req
	long.MaxTimeoutSeconds = 3600
	require.Equal(t, uint64(100+600+20+20), RequireTimeoutLimit(100, 3600))
	got := f.Verify(ctx, payloadFor(long, s.sign(t, []sdk.Msg{msg}, 7, 3, ExactTimeoutHeight(100, 3600))), long)
	require.True(t, got.IsValid, got.InvalidReason)
}
