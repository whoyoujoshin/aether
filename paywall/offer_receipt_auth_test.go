package paywall

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa65"
)

// A payee whose key stays off the server signs the offer-receipt binding
// ahead of time; the paywall serves it as is, and a verifier accepts it.
func TestOfferReceipt_PreSignedAuthorizationIsServedAndAccepted(t *testing.T) {
	k := specSeedKey(t)
	kid := k.Public().DIDKey()
	h := newReceiptHarness(t, payeeSigns)
	h.srv.Close()
	auth, err := NewOfferReceiptAuthorization(h.payee.address, k.Public(), kid, h.now.Add(365*24*time.Hour).Unix(), h.payee.sign)
	require.NoError(t, err)
	p, err := New(Config{
		PayTo: h.payee.address, Price: math.NewInt(10_000), Network: "aether-testnet-1",
		Lookup: h.ledger.lookup, Now: func() time.Time { return h.now },
		OfferReceipts: &OfferReceiptConfig{Key: k, Authorization: auth},
		PublicURL:     "https://seller.example/svc/weather",
	})
	require.NoError(t, err)
	h.srv = newPaywallServer(t, h, p)

	resp, _, _ := h.payMemo("/forecast", `{"city":"oslo"}`)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var got OfferReceiptAuthorization
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderOfferReceiptKey), &got))
	require.Equal(t, *auth, got)

	var settled SettlementResponse
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentResponse), &settled))
	raw, _ := json.Marshal(settled)
	rep := AssessAnyBytes(context.Background(), raw, AssessOptions{Authorization: &got, PayTo: h.payee.address, Now: h.now.Unix()})
	require.True(t, rep.Valid, rep.Problem)
	require.Equal(t, "payee-address", rep.Authorized)

	// Past its expiry the paywall stops serving it rather than serve a
	// binding verifiers refuse.
	h.now = h.now.Add(366 * 24 * time.Hour)
	resp, _, _ = h.payMemo("/forecast", `{"city":"bergen"}`)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Empty(t, resp.Header.Get(HeaderOfferReceiptKey))
}

// The paywall refuses to start on a binding verifiers wouldn't accept.
func TestOfferReceipt_PreSignedAuthorizationIsCheckedAtStart(t *testing.T) {
	k := specSeedKey(t)
	kid := k.Public().DIDKey()
	other, err := mldsa65.Generate()
	require.NoError(t, err)
	h := newReceiptHarness(t, payeeSigns)
	stranger := newAgentKey(t)
	exp := h.now.Add(24 * time.Hour).Unix()

	build := func(a *OfferReceiptAuthorization) error {
		_, err := New(Config{
			PayTo: h.payee.address, Price: math.NewInt(10_000), Network: "aether-testnet-1",
			Lookup: h.ledger.lookup, Now: func() time.Time { return h.now },
			OfferReceipts: &OfferReceiptConfig{Key: k, Authorization: a},
		})
		return err
	}
	sign := func(payTo string, pub *mldsa65.PublicKey, kid string, exp int64, s Signer) *OfferReceiptAuthorization {
		a, err := NewOfferReceiptAuthorization(payTo, pub, kid, exp, s)
		require.NoError(t, err)
		return a
	}

	require.NoError(t, build(sign(h.payee.address, k.Public(), kid, exp, h.payee.sign)))
	require.ErrorContains(t, build(sign(stranger.address, k.Public(), kid, exp, stranger.sign)), "names payee")
	require.ErrorContains(t, build(sign(h.payee.address, other.Public(), kid, exp, h.payee.sign)), "different ML-DSA-65 key")
	require.ErrorContains(t, build(sign(h.payee.address, k.Public(), "did:jwk:other#0", exp, h.payee.sign)), "kid")
	require.ErrorContains(t, build(sign(h.payee.address, k.Public(), kid, h.now.Unix(), h.payee.sign)), "expired")
	// Signed by another key but claiming the payee: a delegate, or a forger.
	require.ErrorContains(t, build(sign(h.payee.address, k.Public(), kid, exp, stranger.sign)), "payee's own key")
	tampered := sign(h.payee.address, k.Public(), kid, exp, h.payee.sign)
	tampered.Expires++
	require.ErrorContains(t, build(tampered), "bad signature")
}
