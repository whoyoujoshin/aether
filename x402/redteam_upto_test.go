package x402

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The upto offer's amount is the price of one request, and a paywall
// serves the request once the engine accepts the voucher. The voucher's
// own amount is the buyer's to write: one for 1 uaeth must not buy a
// request priced at 10,000.
func TestRedteam_UptoVoucherBelowThePriceBuysTheRequest(t *testing.T) {
	store, err := OpenFileUptoStore("")
	require.NoError(t, err)
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	k := newUptoKey(t)
	e := uptoEngine(t, store, fakeUptoGrants{}, now)
	e.Grants = fakeUptoGrants{g: liveGrant(e.PayTo, 100_000)}.get
	req := UptoRequest{Host: "api.example", Method: "GET", Path: "/meter"}
	offer := e.Offer(e.Price, 60, 60) // 10,000 uaeth a request

	p := signUpto(t, k, e, 1, "1", "100000", "req-cheap", now, req)
	s := e.Accept(context.Background(), p, offer, req)
	require.False(t, s.Success, "a voucher for %s uaeth was accepted for a request priced at %s", s.Amount, offer.Amount)
	require.Equal(t, ReasonUptoAmount, s.ErrorReason)
}
