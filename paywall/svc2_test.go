package paywall

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// A paywall run without --settlement-claims (cmd/paywall's default: "safe
// only for a lone paywall") keeps served exact payments in its MemoryStore,
// which forgets a key once its `until` (now + --invoice-ttl) has passed,
// while the facilitator's MemoryClaims never forgets a settled claim. So
// the same exact payment, presented again after the invoice TTL, reconciles
// to "settled" and is served again: one payment buys one response per TTL
// for as long as the process runs.
func TestSVC2_ExactPaymentServedAgainAfterInvoiceTTL(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ledger := &fakeLedger{txs: map[string]*wallet.TransactionDetail{}}
	settler := &fakeSettler{}
	store := NewMemoryStore()
	store.now = clock // production: both are time.Now
	p, err := New(Config{
		PayTo: seller(), Price: math.NewInt(10_000), Network: "aether-1",
		Lookup: ledger.lookup, Now: clock, InvoiceTTL: 10 * time.Minute, Store: store,
		Exact: &ExactConfig{Settler: settler, Service: "weather"}, // Redeemed nil: no --settlement-claims
	})
	require.NoError(t, err)
	served := 0
	srv := httptest.NewServer(p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served++
		_, _ = w.Write([]byte("sunny"))
	})))
	t.Cleanup(srv.Close)
	get := func(sig string) int {
		req, _ := http.NewRequest("GET", srv.URL+"/weather", nil)
		req.Header.Set(HeaderPaymentSignature, sig)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		return resp.StatusCode
	}

	sig, hash := exactPayment("one-payment")
	// What x402.Facilitator answers for this settlement id, the first time
	// (broadcast, in a block) and on every retry (MemoryClaims: settled).
	settler.set(x402.SettleResponse{Success: true, Payer: buyer(), Transaction: hash, Network: "cosmos:aether-1"})

	require.Equal(t, 200, get(sig))
	require.Equal(t, 402, get(sig), "a retry at once is refused")
	require.Equal(t, 1, served)

	for i := 0; i < 3; i++ {
		now = now.Add(12 * time.Minute) // past the invoice TTL
		get(sig)
	}
	require.Equal(t, 1, served, "one exact payment was served %d times", served)
}
