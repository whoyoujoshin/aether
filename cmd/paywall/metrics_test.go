package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

func TestPaywallMetricsChallengePaymentReplayAnd5xx(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/boom" {
			http.Error(w, "no", http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, "data")
	}))
	defer upstream.Close()
	target, _ := url.Parse(upstream.URL)

	payTo := sdk.AccAddress("seller______________").String()
	payer := sdk.AccAddress("buyer_______________").String()
	var memo string
	pw, err := paywall.New(paywall.Config{
		PayTo: payTo, Price: math.NewInt(5), Network: "n",
		Lookup: func(hash string) (*wallet.TransactionDetail, error) {
			return &wallet.TransactionDetail{Hash: hash, Memo: memo, Timestamp: time.Now().UTC().Format(time.RFC3339),
				Transfers: []wallet.Transfer{{From: payer, To: payTo, Amount: "5uaeth"}}}, nil
		},
	})
	require.NoError(t, err)
	proxy := newProxy(target)
	pm := newPaywallMetrics()
	srv := httptest.NewServer(pm.wrap(newHandler(proxy, pw.Middleware(withPayerHeaders(proxy)), nil, pw.ManifestHandler("Test", "d"), pw.WithdrawHandler(), nil, nil)))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api")
	require.NoError(t, err)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api", nil)
	r402, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	var pr paywall.PaymentRequired
	require.NoError(t, json.NewDecoder(r402.Body).Decode(&pr))
	r402.Body.Close()
	invoice := pr.Accepts[0].Extra.Invoice
	memo = paywall.MemoFor(invoice)
	proof, _ := paywall.EncodeMemoPayment("n", invoice, "ABCD")

	paid, _ := http.NewRequest(http.MethodGet, srv.URL+"/api", nil)
	paid.Header.Set(paywall.HeaderPayment, proof)
	paidResp, err := http.DefaultClient.Do(paid)
	require.NoError(t, err)
	io.Copy(io.Discard, paidResp.Body)
	paidResp.Body.Close()
	require.Equal(t, http.StatusOK, paidResp.StatusCode)

	replay, _ := http.NewRequest(http.MethodGet, srv.URL+"/api", nil)
	replay.Header.Set(paywall.HeaderPayment, proof)
	replayResp, err := http.DefaultClient.Do(replay)
	require.NoError(t, err)
	io.Copy(io.Discard, replayResp.Body)
	replayResp.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, replayResp.StatusCode)

	// A fresh invoice for the 5xx path.
	req2, _ := http.NewRequest(http.MethodGet, srv.URL+"/boom", nil)
	r402b, err := http.DefaultClient.Do(req2)
	require.NoError(t, err)
	var pr2 paywall.PaymentRequired
	require.NoError(t, json.NewDecoder(r402b.Body).Decode(&pr2))
	r402b.Body.Close()
	invoice2 := pr2.Accepts[0].Extra.Invoice
	memo = paywall.MemoFor(invoice2)
	proof2, _ := paywall.EncodeMemoPayment("n", invoice2, "BEEF")
	boom, _ := http.NewRequest(http.MethodGet, srv.URL+"/boom", nil)
	boom.Header.Set(paywall.HeaderPayment, proof2)
	boomResp, err := http.DefaultClient.Do(boom)
	require.NoError(t, err)
	io.Copy(io.Discard, boomResp.Body)
	boomResp.Body.Close()
	require.Equal(t, http.StatusBadGateway, boomResp.StatusCode)

	text := pm.reg.Gather()
	require.Contains(t, text, "aether_paywall_challenges_total")
	require.Contains(t, text, `aether_paywall_payments_total{scheme="aether-memo"}`)
	require.Contains(t, text, "aether_paywall_replay_rejections_total 1")
	require.Contains(t, text, "aether_paywall_upstream_5xx_total 1")
}

func TestPaywallMetricsOffLeavesHandlerAlone(t *testing.T) {
	h := newHandler(http.NotFoundHandler(), http.NotFoundHandler(), nil, http.NotFoundHandler(), http.NotFoundHandler(), nil, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)
}
