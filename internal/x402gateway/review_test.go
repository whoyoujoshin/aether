package x402gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

func TestUnsignedAccountCreateRejected(t *testing.T) {
	h := newHarness(t)
	resp, err := http.Post(h.srv.URL+"/api/v1/accounts", "application/json", bytes.NewReader([]byte(`{"payToAeth":"`+h.payTo+`"}`)))
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
}

func TestSignedLoginBech32AndUniquePayTo(t *testing.T) {
	h := newHarness(t)
	_, _, err := h.store.CreateAccount(h.payTo)
	require.Error(t, err)

	priv, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	pub := priv.PubKey().(*mldsa.PubKey)
	addr := sdk.AccAddress(pub.Address()).String()
	require.True(t, len(addr) > 7 && addr[:7] == "aether1")

	resp := h.do(http.MethodPost, "/api/v1/auth/challenge", "", map[string]string{"address": addr})
	var ch struct {
		Nonce   string `json:"nonce"`
		Message string `json:"message"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&ch))
	resp.Body.Close()
	sig, err := priv.Sign([]byte(ch.Message))
	require.NoError(t, err)
	resp = h.do(http.MethodPost, "/api/v1/auth/verify", "", map[string]string{
		"address": addr, "nonce": ch.Nonce,
		"publicKey": hex.EncodeToString(pub.Bytes()),
		"signature": hex.EncodeToString(sig),
	})
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

type staticKeys struct{ key []byte }

func (s staticKeys) AccountPubKey(context.Context, string) ([]byte, error) { return s.key, nil }

func TestSignedLoginRejectsRotatedKey(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{1}, 32))
	require.NoError(t, err)
	defer store.Close()

	oldPriv, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	oldPub := oldPriv.PubKey().(*mldsa.PubKey)
	addr := sdk.AccAddress(oldPub.Address()).String()
	newPriv, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	newPub := newPriv.PubKey().(*mldsa.PubKey)

	gw := NewServer(Config{
		AllowPrivate: true,
		AccountKeys:  staticKeys{key: newPub.Bytes()},
		Pay:          PayConfig{DryRun: true, ChainID: "aether-1"},
	}, store)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()

	body, _ := json.Marshal(map[string]string{"address": addr})
	resp, err := http.Post(srv.URL+"/api/v1/auth/challenge", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	var ch struct {
		Nonce   string `json:"nonce"`
		Message string `json:"message"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&ch))
	resp.Body.Close()
	sig, err := oldPriv.Sign([]byte(ch.Message))
	require.NoError(t, err)
	verify, _ := json.Marshal(map[string]string{
		"address": addr, "nonce": ch.Nonce,
		"publicKey": hex.EncodeToString(oldPub.Bytes()),
		"signature": hex.EncodeToString(sig),
	})
	resp, err = http.Post(srv.URL+"/api/v1/auth/verify", "application/json", bytes.NewReader(verify))
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestGatewayStripsDangerousHeadersAndSandboxes(t *testing.T) {
	h := newHarness(t)
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Header().Set("Set-Cookie", "sid=stolen")
		w.Header().Set("Clear-Site-Data", `"*"`)
		w.Header().Set("Content-Security-Policy", "default-src *")
		w.Header().Set("Link", "</x>; rel=preload")
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte("alert(1)"))
	}))
	t.Cleanup(evil.Close)
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "evil", Title: "Evil", UpstreamURL: evil.URL, PayToAETH: h.payTo, PriceUAETH: 10, Methods: []string{"GET"},
	})
	resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/g/evil/", nil)
	sig, err := SandboxHeader("evil-1", h.payTo, RailAETH, x402.PaymentRequirements{Scheme: "exact"})
	require.NoError(t, err)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	paid, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer paid.Body.Close()
	require.Equal(t, http.StatusOK, paid.StatusCode)
	require.Empty(t, paid.Header.Get("Service-Worker-Allowed"))
	require.Empty(t, paid.Header.Get("Set-Cookie"))
	require.Empty(t, paid.Header.Get("Clear-Site-Data"))
	require.Empty(t, paid.Header.Get("Link"))
	require.Equal(t, "sandbox", paid.Header.Get("Content-Security-Policy"))
	require.Equal(t, "nosniff", paid.Header.Get("X-Content-Type-Options"))
}

type okSettler struct{}

func (okSettler) Settle(_ context.Context, _ x402.PaymentPayload, req x402.PaymentRequirements) x402.SettleResponse {
	return x402.SettleResponse{Success: true, Payer: "aether1payer", Transaction: "ABCD", Network: req.Network, Amount: req.Amount}
}

func TestRealAETHSettlePath(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{4}, 32))
	require.NoError(t, err)
	defer store.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()

	gw := NewServer(Config{
		AllowPrivate: true,
		PublicURL:    "http://gateway.test",
		Pay: PayConfig{
			ChainID: "aether-1",
			DryRun:  false,
			AETH:    okSettler{},
			Lookup:  sandboxLookup,
		},
	}, store)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()

	h := &harness{t: t, store: store, srv: srv, up: up}
	h.apiKey, h.payTo = h.signIn()
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "paid", Title: "Paid", UpstreamURL: up.URL, PayToAETH: h.payTo, PriceUAETH: 25, Methods: []string{"GET"},
	})
	resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	unpaid, err := http.Get(srv.URL + "/g/paid/")
	require.NoError(t, err)
	unpaid.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, unpaid.StatusCode)

	pl, _ := json.Marshal(x402.ExactPayload{Transaction: base64.StdEncoding.EncodeToString([]byte("tx-bytes"))})
	sig, err := paywall.EncodeHeader(x402.PaymentPayload{X402Version: 2, Payload: pl})
	require.NoError(t, err)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/g/paid/", nil)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	paid, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(paid.Body)
	paid.Body.Close()
	require.Equal(t, http.StatusOK, paid.StatusCode, string(body))

	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/g/paid/", nil)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	replay, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	replay.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, replay.StatusCode)
}

func TestFileClaimsSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	c1, err := x402.OpenFileClaims(dir)
	require.NoError(t, err)
	claim := x402.Claim{Network: "cosmos:aether-1", TxHash: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", SettlementID: "s1", Intent: "i", State: x402.ClaimSettled, CreatedUnix: time.Now().Unix(), UpdatedUnix: time.Now().Unix()}
	_, created, err := c1.Create(context.Background(), claim)
	require.NoError(t, err)
	require.True(t, created)
	c2, err := x402.OpenFileClaims(dir)
	require.NoError(t, err)
	got, ok, err := c2.Get(context.Background(), claim.Network, claim.TxHash)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, x402.ClaimSettled, got.State)
}

type pendingEVM struct {
	tx string
}

func (p pendingEVM) Verify(context.Context, x402.PaymentPayload, x402.PaymentRequirements) (x402.VerifyResponse, error) {
	return x402.VerifyResponse{IsValid: true, Payer: "0x0000000000000000000000000000000000000001"}, nil
}
func (p pendingEVM) Settle(context.Context, x402.PaymentPayload, x402.PaymentRequirements) (x402.SettleResponse, error) {
	return x402.SettleResponse{Success: true, Transaction: p.tx, Network: x402.NetworkBase, Payer: "0x0000000000000000000000000000000000000001"}, nil
}

func TestBaseOnlyRequiresTxHashAndBoundsBody(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{5}, 32))
	require.NoError(t, err)
	defer store.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 64))
	}))
	defer up.Close()

	gw := NewServer(Config{
		AllowPrivate: true,
		Pay: PayConfig{
			ChainID: "aether-1", DryRun: false, BaseNetwork: x402.NetworkBase,
			EVM: pendingEVM{tx: ""},
		},
	}, store)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()
	h := &harness{t: t, store: store, srv: srv, up: up}
	h.apiKey, h.payTo = h.signIn()
	require.NoError(t, store.SetPayToBase(mustAccountID(t, store, h.payTo), "0x209693Bc6afc0C5328bA36FaF03C514EF312287C"))
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "base", Title: "Base", UpstreamURL: up.URL, PayToAETH: h.payTo,
		PayToBase: "0x209693Bc6afc0C5328bA36FaF03C514EF312287C", PriceUSDC: "0.001", Methods: []string{"GET"},
	})
	resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	// A malformed payment is refused before settlement.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/g/base/", nil)
	req.Header.Set(paywall.HeaderPaymentSignature, "not-a-payment")
	bad, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	bad.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, bad.StatusCode)
}

func TestPerCallerRateLimitDoesNotStarvePaid(t *testing.T) {
	h := newHarness(t)
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "lim", Title: "Lim", UpstreamURL: h.up.URL, PayToAETH: h.payTo, PriceUAETH: 10,
		Methods: []string{"GET"}, RateLimit: 2,
	})
	resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	for i := 0; i < 30; i++ {
		r, err := http.Get(h.srv.URL + "/g/lim/")
		require.NoError(t, err)
		r.Body.Close()
	}
	sig, err := SandboxHeader("lim-1", h.payTo, RailAETH, x402.PaymentRequirements{Scheme: "exact"})
	require.NoError(t, err)
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/g/lim/", nil)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	paid, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	paid.Body.Close()
	require.Equal(t, http.StatusOK, paid.StatusCode)
}

func TestMetricsLoopbackOnly(t *testing.T) {
	h := newHarness(t)
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/metrics", nil)
	req.RemoteAddr = "8.8.8.8:9"
	// httptest always sets RemoteAddr to the client; call the handler directly.
	rec := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req2.RemoteAddr = "8.8.8.8:9"
	h.srv.Config.Handler.ServeHTTP(rec, req2)
	require.Equal(t, http.StatusNotFound, rec.Code)

	metrics := httptest.NewServer(NewServer(Config{AllowPrivate: true, Pay: PayConfig{DryRun: true, ChainID: "aether-1"}}, h.store).MetricsHandler())
	defer metrics.Close()
	ok, err := http.Get(metrics.URL + "/metrics")
	require.NoError(t, err)
	body, _ := io.ReadAll(ok.Body)
	ok.Body.Close()
	require.Equal(t, http.StatusOK, ok.StatusCode)
	require.Contains(t, string(body), "x402gateway_requests_total")
	require.Contains(t, string(body), "x402gateway_proxied_requests_total")
}

func TestRoutePaymentMetrics(t *testing.T) {
	h := newHarness(t)
	h.register("echo")
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/g/echo/hello", nil)
	sig, err := SandboxHeader("pay-metrics", h.payTo, RailAETH, x402.PaymentRequirements{Scheme: "exact"})
	require.NoError(t, err)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	metrics := httptest.NewServer(h.gw.MetricsHandler())
	defer metrics.Close()
	ok, err := http.Get(metrics.URL + "/metrics")
	require.NoError(t, err)
	body, _ := io.ReadAll(ok.Body)
	ok.Body.Close()
	require.Contains(t, string(body), "x402gateway_proxied_requests_total")
	require.Contains(t, string(body), `x402gateway_route_payments_total{route="echo"} 1`)
	require.Contains(t, string(body), "x402gateway_upstream_errors_total")
}

func TestPayToMustMatchAccount(t *testing.T) {
	h := newHarness(t)
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "other", Title: "Other", UpstreamURL: h.up.URL, PayToAETH: testPayTo(), PriceUAETH: 10,
	})
	defer resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

var _ wallet.AccountKeys = staticKeys{}
