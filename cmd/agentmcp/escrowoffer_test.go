package main

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
)

// An escrow offer the seller didn't sign is refused before anything is
// locked, unless the caller opts in; a signed one must check out either
// way.
func TestCheckSignedEscrowOffer(t *testing.T) {
	seller, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	stranger, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	payTo := sdk.AccAddress(seller.PubKey().Address()).String()
	arbiter := sdk.AccAddress(stranger.PubKey().Address()).String()
	offer := paywall.EscrowOffer{PayTo: payTo, Denom: "uaeth", Invoice: "x402-inv-1", Price: math.NewInt(1000), Arbiters: []string{arbiter},
		Window: time.Hour, Max: 70 * time.Minute, CallURL: "https://api.example/x402/call/"}
	sign := func(k *mldsa.PrivKey, change func(*paywall.SignedEscrowOffer)) string {
		o := paywall.SignedEscrowOffer{Network: chainID, PayTo: payTo, Invoice: offer.Invoice, Arbiters: offer.Arbiters,
			WindowSeconds: 3600, MaxSeconds: 4200, CallURL: offer.CallURL, At: time.Now().Unix()}
		if change != nil {
			change(&o)
		}
		sig, err := k.Sign(paywall.EscrowOfferMessage(o))
		require.NoError(t, err)
		o.Signer, o.Signature = base64.StdEncoding.EncodeToString(k.PubKey().Bytes()), base64.StdEncoding.EncodeToString(sig)
		h, err := paywall.EncodeHeader(o)
		require.NoError(t, err)
		return h
	}
	code := func(err error) string {
		var ae *agentError
		require.True(t, errors.As(err, &ae), "%v", err)
		return ae.Code
	}
	ctx := context.Background()

	// Unsigned: refused by default, with its own code, and nothing else
	// about the offer is at fault.
	err = checkSignedEscrowOffer(ctx, offer, false)
	require.Equal(t, codeEscrowOfferUnsigned, code(err))
	require.Contains(t, err.Error(), "Nothing was paid")
	// The opt-in takes it.
	require.NoError(t, checkSignedEscrowOffer(ctx, offer, true))

	// Signed by the seller, for this offer: taken, with or without the
	// opt-in.
	good := offer
	good.SignedOffer = sign(seller, nil)
	require.NoError(t, checkSignedEscrowOffer(ctx, good, false))
	require.NoError(t, checkSignedEscrowOffer(ctx, good, true))

	// A signed offer that doesn't check out is refused even with the
	// opt-in: the opt-in is for no signature, not for a bad one.
	for name, signed := range map[string]string{
		"a stranger's":    sign(stranger, nil),
		"another invoice": sign(seller, func(o *paywall.SignedEscrowOffer) { o.Invoice = "x402-other" }),
		"another arbiter": sign(seller, func(o *paywall.SignedEscrowOffer) { o.Arbiters = []string{payTo} }),
		"unreadable":      "!!!",
	} {
		bad := offer
		bad.SignedOffer = signed
		for _, allow := range []bool{false, true} {
			require.Equal(t, codePaymentUnsupported, code(checkSignedEscrowOffer(ctx, bad, allow)), name)
		}
	}
}
