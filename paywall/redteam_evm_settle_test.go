package paywall

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// A Base buyer whose authorization verifies and then can't be settled
// (it moved its USDC away, cancelled the authorization or used the nonce
// while the upstream worked) is refused the response, but an upstream
// whose work is the product has already done it: a notarized hash is
// anchored and its receipt is free at /receipt, a ruling is on chain.
// A paywall in front of such an upstream settles first.
func TestRedteam_EVMSettleFailureAfterTheUpstreamWorked(t *testing.T) {
	h := newEVMHarness(t, false, nil)
	h.fac.refuse = "insufficient_funds" // verify passes; settle is refused
	ledger := &fakeLedger{txs: map[string]*wallet.TransactionDetail{}}
	p, err := New(Config{
		PayTo: seller(), Price: math.NewInt(500), Network: "aether-1",
		Lookup: ledger.lookup, Now: func() time.Time { return h.now },
		EVM: &EVMConfig{Network: x402.NetworkBaseSepolia, PayTo: evmPayee, Price: math.NewInt(1000), Facilitator: h.fac, SettleFirst: true},
	})
	require.NoError(t, err)
	var work atomic.Int32
	srv := httptest.NewServer(p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		work.Add(1) // the hash is queued and will be anchored
		_, _ = w.Write([]byte(`{"status":"queued"}`))
	})))
	t.Cleanup(srv.Close)

	resp, err := http.Post(srv.URL+"/", "application/json", strings.NewReader("{}"))
	require.NoError(t, err)
	resp.Body.Close()
	var pr x402.PaymentRequired
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentRequired), &pr))
	var offer x402.PaymentRequirements
	for _, a := range pr.Accepts {
		if x402.IsEVMNetwork(a.Network) {
			offer = a
		}
	}
	for i := 0; i < 3; i++ {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/", strings.NewReader(`{"hash":"aa"}`))
		req.Header.Set(HeaderPaymentSignature, h.sign(t, offer))
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	}
	require.EqualValues(t, h.fac.settled, work.Load(), "the upstream did its work %d times for %d settled payments", work.Load(), h.fac.settled)

	// And a payment that does settle is served, once.
	h.fac.refuse = ""
	header := h.sign(t, offer)
	for i, want := range []int{http.StatusOK, http.StatusPaymentRequired} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/", strings.NewReader(`{"hash":"bb"}`))
		req.Header.Set(HeaderPaymentSignature, header)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		require.Equal(t, want, resp.StatusCode, "attempt %d", i)
	}
	require.EqualValues(t, 1, work.Load())
	require.Equal(t, 1, h.fac.settled)
}
