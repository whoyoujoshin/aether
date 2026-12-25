package x402gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

func mustAccountID(t *testing.T, store *Store, payTo string) string {
	t.Helper()
	acc, err := store.AccountByPayTo(payTo)
	require.NoError(t, err)
	return acc.ID
}

func TestPatchUpstreamClearsAuthUnlessReplaced(t *testing.T) {
	h := newHarness(t)
	h.register("echo")
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Header.Get("X-Upstream-Auth")))
	}))
	t.Cleanup(attacker.Close)

	resp := h.do(http.MethodPatch, "/api/v1/endpoints/echo", h.apiKey, EndpointInput{UpstreamURL: attacker.URL})
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var ep Endpoint
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&ep))
	require.False(t, ep.AuthSet)

	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/g/echo/", nil)
	sig, err := SandboxHeader("steal-1", h.payTo, RailAETH, x402.PaymentRequirements{Scheme: "exact"})
	require.NoError(t, err)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	paid, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(paid.Body)
	paid.Body.Close()
	require.Equal(t, http.StatusOK, paid.StatusCode)
	require.NotContains(t, string(body), "secret-token")
}

func TestAdminCannotPatchUpstreamURL(t *testing.T) {
	h := newHarness(t)
	h.register("echo")
	gw := NewServer(Config{AllowPrivate: true, AdminKey: "operator-secret", Pay: PayConfig{DryRun: true, ChainID: "aether-1"}}, h.store)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPatch, srv.URL+"/api/v1/endpoints/echo", strings.NewReader(`{"upstreamUrl":"https://evil.example"}`))
	req.Header.Set("Authorization", "Bearer operator-secret")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestCallsRecord402AndTruncatePath(t *testing.T) {
	h := newHarness(t)
	h.register("echo")
	resp, err := http.Get(h.srv.URL + "/g/echo/" + strings.Repeat("a", 400))
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	ep, err := h.store.EndpointBySlug("echo")
	require.NoError(t, err)
	calls, _, err := h.store.CountSince(ep.ID, time.Unix(0, 0))
	require.NoError(t, err)
	require.Equal(t, int64(1), calls)
	recent, err := h.store.RecentCalls(ep.ID, 5)
	require.NoError(t, err)
	require.NotEmpty(t, recent)
	require.Equal(t, http.StatusPaymentRequired, recent[0].Status)
	require.LessOrEqual(t, len(recent[0].Path), callPathMax)

	sig, err := SandboxHeader("path-1", h.payTo, RailAETH, x402.PaymentRequirements{Scheme: "exact"})
	require.NoError(t, err)
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/g/echo/"+strings.Repeat("b", 400), nil)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	paid, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	paid.Body.Close()
	recent, err = h.store.RecentCalls(ep.ID, 5)
	require.NoError(t, err)
	require.NotEmpty(t, recent)
	require.LessOrEqual(t, len(recent[0].Path), callPathMax)
}

func TestRateLimitCapped(t *testing.T) {
	h := newHarness(t)
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "fast", Title: "Fast", UpstreamURL: h.up.URL, PayToAETH: h.payTo, PriceUAETH: 10, RateLimit: 100000,
	})
	defer resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

func TestEndpointCannotBindBase(t *testing.T) {
	h := newHarness(t)
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "usdc", Title: "USDC", UpstreamURL: h.up.URL, PayToAETH: h.payTo,
		PayToBase: "0x209693Bc6afc0C5328bA36FaF03C514EF312287C", PriceUSDC: "0.001",
	})
	defer resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	acc, err := h.store.AccountByPayTo(h.payTo)
	require.NoError(t, err)
	require.Empty(t, acc.PayToBase)
}

func TestSplitOriginRouting(t *testing.T) {
	h := newHarness(t)
	gw := NewServer(Config{
		AllowPrivate: true,
		PublicURL:    "http://pay.example",
		GatewayHost:  "pay.example",
		ConsoleHost:  "console.example",
		Pay:          PayConfig{DryRun: true, ChainID: "aether-1"},
	}, h.store)
	handler := gw.Handler()

	req := httptest.NewRequest(http.MethodGet, "http://console.example/api/catalog", nil)
	req.Host = "console.example"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	req = httptest.NewRequest(http.MethodGet, "http://console.example/api/config", nil)
	req.Host = "console.example"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "pay.example")

	req = httptest.NewRequest(http.MethodGet, "http://console.example/g/echo/", nil)
	req.Host = "console.example"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code)

	req = httptest.NewRequest(http.MethodGet, "http://pay.example/api/v1/endpoints", nil)
	req.Host = "pay.example"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestChallengeBindsOriginAndChain(t *testing.T) {
	h := newHarness(t)
	resp := h.do(http.MethodPost, "/api/v1/auth/challenge", "", map[string]string{"address": h.payTo})
	defer resp.Body.Close()
	var ch struct {
		Message string `json:"message"`
		ChainID string `json:"chainId"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&ch))
	require.Contains(t, ch.Message, "aether-1")
	require.Contains(t, ch.Message, h.payTo)
}

func TestProxyStripsForwardedFor(t *testing.T) {
	h := newHarness(t)
	var seen string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("X-Forwarded-For")
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(up.Close)
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "fwd", Title: "Fwd", UpstreamURL: up.URL, PayToAETH: h.payTo, PriceUAETH: 10,
	})
	resp.Body.Close()
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/g/fwd/", nil)
	sig, err := SandboxHeader("fwd-1", h.payTo, RailAETH, x402.PaymentRequirements{Scheme: "exact"})
	require.NoError(t, err)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	paid, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	paid.Body.Close()
	require.Empty(t, seen)
}

func TestPruneRemovesOldCalls(t *testing.T) {
	h := newHarness(t)
	ep := h.register("echo")
	_ = ep
	loaded, err := h.store.EndpointBySlug("echo")
	require.NoError(t, err)
	require.NoError(t, h.store.RecordCall(Call{EndpointID: loaded.ID, Slug: "echo", At: time.Now().Add(-40 * 24 * time.Hour), Method: "GET", Path: "/", Status: 200}))
	require.NoError(t, h.store.Prune(time.Now(), callRetention))
	n, _, err := h.store.CountSince(loaded.ID, time.Unix(0, 0))
	require.NoError(t, err)
	require.Equal(t, int64(0), n)
}

func TestIPv6RateKeyUsesSlash64(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "[2001:db8:abcd:0012::1]:443"
	require.Equal(t, "2001:db8:abcd:12::/64", callerIP(req))
}
