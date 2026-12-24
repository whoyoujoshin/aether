package x402gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

func TestExactRedeemedKeysNeverExpire(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{8}, 32))
	require.NoError(t, err)
	defer store.Close()

	past := time.Now().Add(-time.Hour)
	require.True(t, store.Redeem("exact:paid:ABCD", past))
	require.True(t, store.Redeem("invoice-1", past))
	require.NoError(t, store.Prune(time.Now(), callRetention))

	require.False(t, store.Redeem("exact:paid:ABCD", time.Now().Add(time.Hour)), "an exact payment must stay redeemed after its TTL")
	require.True(t, store.Redeem("invoice-1", time.Now().Add(time.Hour)), "non-exact keys may expire")
}

func TestExactPaymentRefusedAfterTTL(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{8}, 32))
	require.NoError(t, err)
	defer store.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	gw := NewServer(Config{
		AllowPrivate: true,
		Pay: PayConfig{
			ChainID: "aether-1",
			DryRun:  false,
			AETH:    okSettler{},
			Lookup:  sandboxLookup,
			Now:     func() time.Time { return now },
		},
	}, store)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()

	h := &harness{t: t, store: store, srv: srv, up: up}
	h.apiKey, h.payTo = h.signIn()
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "ttl", Title: "TTL", UpstreamURL: up.URL, PayToAETH: h.payTo, PriceUAETH: 25, Methods: []string{"GET"},
	})
	resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	pl, _ := json.Marshal(x402.ExactPayload{Transaction: base64.StdEncoding.EncodeToString([]byte("tx-bytes"))})
	sig, err := paywall.EncodeHeader(x402.PaymentPayload{X402Version: 2, Payload: pl})
	require.NoError(t, err)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/g/ttl/", nil)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	paid, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(paid.Body)
	paid.Body.Close()
	require.Equal(t, http.StatusOK, paid.StatusCode, string(body))

	now = now.Add(48 * time.Hour)
	require.NoError(t, store.Prune(now, callRetention))

	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/g/ttl/", nil)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	replay, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	replay.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, replay.StatusCode)
}

type countingFac struct {
	verify int
	settle int
}

func (c *countingFac) Verify(_ context.Context, _ x402.PaymentPayload, _ x402.PaymentRequirements) (x402.VerifyResponse, error) {
	c.verify++
	return x402.VerifyResponse{IsValid: true, Payer: "0x0000000000000000000000000000000000000001"}, nil
}

func (c *countingFac) Settle(_ context.Context, _ x402.PaymentPayload, req x402.PaymentRequirements) (x402.SettleResponse, error) {
	c.settle++
	return x402.SettleResponse{Success: true, Transaction: "0xabc", Network: req.Network, Payer: "0x0000000000000000000000000000000000000001"}, nil
}

func TestMixedPriceUsesFacilitatorLimitAndByteBudget(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{6}, 32))
	require.NoError(t, err)
	defer store.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()

	fac := &countingFac{}
	gw := NewServer(Config{
		AllowPrivate: true,
		Pay: PayConfig{
			ChainID: "aether-1", DryRun: false, BaseNetwork: x402.NetworkBase,
			AETH: okSettler{}, EVM: fac, Lookup: sandboxLookup,
		},
	}, store)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()

	h := &harness{t: t, store: store, srv: srv, up: up}
	h.apiKey, h.payTo = h.signIn()
	require.NoError(t, store.SetPayToBase(mustAccountID(t, store, h.payTo), "0x209693Bc6afc0C5328bA36FaF03C514EF312287C"))
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "mix", Title: "Mix", UpstreamURL: up.URL, PayToAETH: h.payTo,
		PayToBase:  "0x209693Bc6afc0C5328bA36FaF03C514EF312287C",
		PriceUAETH: 25, PriceUSDC: "0.001", Methods: []string{"GET"},
	})
	resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	for i := 0; i < facRatePerMin; i++ {
		require.True(t, gw.facLimit.Allow("facilitator:203.0.113.9", facRatePerMin))
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/g/mix/", nil)
	req.Header.Set(paywall.HeaderPaymentSignature, "e30=")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	limited, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	limited.Body.Close()
	require.Equal(t, http.StatusTooManyRequests, limited.StatusCode)
	require.Equal(t, 0, fac.verify)

	gw.held.mu.Lock()
	gw.held.used = gw.held.max
	gw.held.mu.Unlock()
	gw.facLimit = newLimiter()
	pl, _ := json.Marshal(x402.ExactPayload{Transaction: base64.StdEncoding.EncodeToString([]byte("mix-tx"))})
	sig, err := paywall.EncodeHeader(x402.PaymentPayload{X402Version: 2, Payload: pl})
	require.NoError(t, err)
	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/g/mix/", nil)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	busy, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	busy.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, busy.StatusCode)
}
