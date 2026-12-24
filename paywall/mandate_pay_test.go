package paywall

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

// A mandate names the agent that may pay. The payer is known only after
// the payment is checked, so MandatePayerCheck runs after Middleware.
// A mismatch must not keep the payment: the buyer can retry with a
// mandate that names the account that paid.
func TestMandatePayerCheck_MismatchReleasesTheMemoPayment(t *testing.T) {
	ledger := &fakeLedger{txs: map[string]*wallet.TransactionDetail{}}
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	p, err := New(Config{
		PayTo: seller(), Price: math.NewInt(10_000), Network: "aether-testnet-1",
		Lookup: ledger.lookup, Now: func() time.Time { return now },
		Mandates: &MandateConfig{Required: true},
	})
	require.NoError(t, err)

	served := 0
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served++
		fmt.Fprint(w, "ok")
	})
	srv := httptest.NewServer(p.MandateGate(p.Middleware(p.MandatePayerCheck(upstream))))
	t.Cleanup(srv.Close)

	get := func(payment, mandate string) (int, string) {
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/weather", nil)
		require.NoError(t, err)
		if payment != "" {
			req.Header.Set(HeaderPayment, payment)
		}
		if mandate != "" {
			req.Header.Set(HeaderMandate, mandate)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}

	owner := newAgentKey(t)
	wrong, err := EncodeMandate(signedMandate(t, owner, func(m *Mandate) {
		m.Network = "aether-testnet-1"
		m.Agent = buyer() + "x" // well-formed, not the payer
		m.MaxPerPayment = "10000"
		m.NotBefore = now.Add(-time.Hour).Unix()
		m.Expires = now.Add(time.Hour).Unix()
	}))
	require.NoError(t, err)
	right, err := EncodeMandate(signedMandate(t, owner, func(m *Mandate) {
		m.Network = "aether-testnet-1"
		m.Agent = buyer()
		m.MaxPerPayment = "10000"
		m.NotBefore = now.Add(-time.Hour).Unix()
		m.Expires = now.Add(time.Hour).Unix()
	}))
	require.NoError(t, err)

	code, body := get("", right)
	require.Equal(t, http.StatusPaymentRequired, code, body)
	var pr PaymentRequired
	require.NoError(t, json.Unmarshal([]byte(body), &pr))
	inv := pr.Accepts[0].Extra.Invoice
	ledger.pay("CD34", MemoFor(inv), seller(), 10_000, now.Add(time.Minute), 0)
	pay := proof(inv, "CD34")

	code, body = get(pay, wrong)
	require.Equal(t, http.StatusForbidden, code, body)
	require.Zero(t, served)

	code, body = get(pay, right)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, 1, served)
}
