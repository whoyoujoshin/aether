package x402gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

func TestStatsCountsUnpaidChallenges(t *testing.T) {
	h := newHarness(t)
	h.register("echo")

	for i := 0; i < 3; i++ {
		resp, err := http.Get(h.srv.URL + "/g/echo/hello")
		require.NoError(t, err)
		resp.Body.Close()
		require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	}

	sig, err := SandboxHeader("stats-paid-1", h.payTo, RailAETH, x402.PaymentRequirements{Scheme: "exact"})
	require.NoError(t, err)
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/g/echo/hello", nil)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	paid, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	paid.Body.Close()
	require.Equal(t, http.StatusOK, paid.StatusCode)

	resp := h.do(http.MethodGet, "/api/v1/endpoints/echo/stats?window=24h", h.apiKey, nil)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var st Stats
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&st))
	require.Equal(t, int64(4), st.Calls)
	require.Equal(t, int64(3), st.Challenges)
	require.Equal(t, int64(1), st.Paid)
	require.Equal(t, int64(0), st.Failed)
	require.Equal(t, int64(1000), st.Revenue[RailAETH])
}

func TestStatsPaidAndFailedIgnoreChallenges(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{4}, 32))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	acc, _, err := store.CreateAccount(testPayTo())
	require.NoError(t, err)
	now := time.Now().UTC()
	ep := Endpoint{
		ID: "e-stats", AccountID: acc.ID, Slug: "stats", Title: "S", Kind: KindHTTP,
		UpstreamURL: "https://example.com", Methods: []string{"GET"}, PayToAETH: testPayTo(),
		PriceUAETH: 5, TimeoutMS: 1000, RateLimit: 10, Status: StatusActive,
		InvoiceKey: bytes.Repeat([]byte{1}, 32), CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, store.InsertEndpoint(ep))
	require.NoError(t, store.RecordCall(Call{EndpointID: ep.ID, Slug: ep.Slug, At: now, Method: "GET", Path: "/", Status: 402}))
	require.NoError(t, store.RecordCall(Call{EndpointID: ep.ID, Slug: ep.Slug, At: now, Method: "GET", Path: "/", Status: 200, Paid: true, Rail: RailAETH, Amount: "5"}))
	require.NoError(t, store.RecordCall(Call{EndpointID: ep.ID, Slug: ep.Slug, At: now, Method: "GET", Path: "/", Status: 502, Paid: true, Rail: RailAETH, Amount: "5"}))

	st, err := store.Stats(ep.ID, Window24h, now)
	require.NoError(t, err)
	require.Equal(t, int64(3), st.Calls)
	require.Equal(t, int64(1), st.Challenges)
	require.Equal(t, int64(2), st.Paid)
	require.Equal(t, int64(1), st.Failed)
}

func TestStatsWindowAllEmptySeries(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{5}, 32))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	acc, _, err := store.CreateAccount(testPayTo())
	require.NoError(t, err)
	now := time.Now().UTC()
	ep := Endpoint{
		ID: "e-empty", AccountID: acc.ID, Slug: "empty", Title: "E", Kind: KindHTTP,
		UpstreamURL: "https://example.com", Methods: []string{"GET"}, PayToAETH: testPayTo(),
		PriceUAETH: 5, TimeoutMS: 1000, RateLimit: 10, Status: StatusActive,
		InvoiceKey: bytes.Repeat([]byte{1}, 32), CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now,
	}
	require.NoError(t, store.InsertEndpoint(ep))

	st, err := store.Stats(ep.ID, WindowAll, now)
	require.NoError(t, err)
	require.Equal(t, int64(0), st.Calls)
	require.Equal(t, int64(0), st.Challenges)
	require.Empty(t, st.Series)
}

func TestStatsWindowAllStartsAtEndpoint(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{6}, 32))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	acc, _, err := store.CreateAccount(testPayTo())
	require.NoError(t, err)
	now := time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC)
	created := now.Add(-3 * 24 * time.Hour)
	ep := Endpoint{
		ID: "e-all", AccountID: acc.ID, Slug: "all", Title: "A", Kind: KindHTTP,
		UpstreamURL: "https://example.com", Methods: []string{"GET"}, PayToAETH: testPayTo(),
		PriceUAETH: 5, TimeoutMS: 1000, RateLimit: 10, Status: StatusActive,
		InvoiceKey: bytes.Repeat([]byte{1}, 32), CreatedAt: created, UpdatedAt: now,
	}
	require.NoError(t, store.InsertEndpoint(ep))
	require.NoError(t, store.RecordCall(Call{EndpointID: ep.ID, Slug: ep.Slug, At: now.Add(-2 * time.Hour), Method: "GET", Path: "/", Status: 402}))
	require.NoError(t, store.RecordCall(Call{EndpointID: ep.ID, Slug: ep.Slug, At: now.Add(-time.Hour), Method: "GET", Path: "/", Status: 200, Paid: true, Rail: RailAETH, Amount: "5"}))

	st, err := store.Stats(ep.ID, WindowAll, now)
	require.NoError(t, err)
	require.Equal(t, int64(2), st.Calls)
	require.Equal(t, int64(1), st.Challenges)
	require.Equal(t, int64(1), st.Paid)
	require.NotEmpty(t, st.Series)
	require.False(t, st.Series[0].At.Equal(time.Unix(0, 0).UTC()))
	require.False(t, st.Series[0].At.Before(created.Truncate(24*time.Hour)))
	require.Less(t, len(st.Series), 10)
	var seriesCalls int64
	for _, b := range st.Series {
		seriesCalls += b.Calls
		require.True(t, b.At.Year() >= 2026)
	}
	require.Equal(t, int64(2), seriesCalls)
}

func TestStatsWindowAllHTTP(t *testing.T) {
	h := newHarness(t)
	h.register("echo")

	resp, err := http.Get(h.srv.URL + "/g/echo/")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)

	statsResp := h.do(http.MethodGet, "/api/v1/endpoints/echo/stats?window=all", h.apiKey, nil)
	defer statsResp.Body.Close()
	require.Equal(t, http.StatusOK, statsResp.StatusCode)
	var st Stats
	require.NoError(t, json.NewDecoder(statsResp.Body).Decode(&st))
	require.Equal(t, WindowAll, st.Window)
	require.Equal(t, int64(1), st.Calls)
	require.Equal(t, int64(1), st.Challenges)
	require.NotEmpty(t, st.Series)
	require.GreaterOrEqual(t, st.Series[0].At.Year(), 2026)
	require.Less(t, len(st.Series), 10)
}

func TestHealthIgnoresUnpaidChallenge(t *testing.T) {
	h := newHarness(t)
	ep := h.register("echo")
	_ = ep
	loaded, err := h.store.EndpointBySlug("echo")
	require.NoError(t, err)
	require.NoError(t, h.store.RecordCall(Call{
		EndpointID: loaded.ID, Slug: "echo", At: time.Now().UTC(), Method: "GET", Path: "/", Status: 502, Paid: true,
	}))
	resp, err := http.Get(h.srv.URL + "/g/echo/")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	require.Equal(t, "degraded", h.gw.healthOf(loaded))
}
