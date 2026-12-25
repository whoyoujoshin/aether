package x402gateway

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

func TestMain(m *testing.M) {
	app.SetAddressPrefixes()
	os.Exit(m.Run())
}

func testPayTo() string { return sdk.AccAddress("gateway_test_payto____").String() }

type harness struct {
	t      *testing.T
	store  *Store
	gw     *Server
	srv    *httptest.Server
	apiKey string
	payTo  string
	up     *httptest.Server
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	secret := bytes.Repeat([]byte{7}, 32)
	store, err := OpenStore(filepath.Join(dir, "g.db"), secret)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Upstream-Auth") != "" && r.Header.Get("X-Upstream-Auth") != "secret-token" {
			http.Error(w, "bad upstream auth", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":    true,
			"path":  r.URL.Path,
			"payer": r.Header.Get(headerPayer),
			"auth":  r.Header.Get("X-Upstream-Auth"),
		})
	}))
	t.Cleanup(up.Close)

	gw := NewServer(Config{
		PublicURL:    "http://gateway.test",
		AllowPrivate: true,
		Pay:          PayConfig{ChainID: "aether-1", DryRun: true, BaseNetwork: x402.NetworkBase},
	}, store)
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)

	h := &harness{t: t, store: store, gw: gw, srv: srv, up: up}
	h.apiKey, h.payTo = h.signIn()
	return h
}

func (h *harness) signIn() (token, address string) {
	h.t.Helper()
	priv, err := mldsa.GenPrivKey()
	require.NoError(h.t, err)
	pub := priv.PubKey().(*mldsa.PubKey)
	address = sdk.AccAddress(pub.Address()).String()
	resp := h.do(http.MethodPost, "/api/v1/auth/challenge", "", map[string]string{"address": address})
	defer resp.Body.Close()
	require.Equal(h.t, http.StatusOK, resp.StatusCode)
	var ch struct {
		Nonce   string `json:"nonce"`
		Message string `json:"message"`
	}
	require.NoError(h.t, json.NewDecoder(resp.Body).Decode(&ch))
	sig, err := priv.Sign([]byte(ch.Message))
	require.NoError(h.t, err)
	resp = h.do(http.MethodPost, "/api/v1/auth/verify", "", map[string]string{
		"address": address, "nonce": ch.Nonce,
		"publicKey": hex.EncodeToString(pub.Bytes()),
		"signature": hex.EncodeToString(sig),
	})
	defer resp.Body.Close()
	require.Equal(h.t, http.StatusOK, resp.StatusCode)
	var out struct {
		Token  string `json:"token"`
		APIKey string `json:"apiKey"`
	}
	require.NoError(h.t, json.NewDecoder(resp.Body).Decode(&out))
	require.NotEmpty(h.t, out.APIKey)
	return out.APIKey, address
}

func (h *harness) do(method, path, key string, body any) *http.Response {
	h.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(h.t, err)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, h.srv.URL+path, rdr)
	require.NoError(h.t, err)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(h.t, err)
	return resp
}

func (h *harness) register(slug string) Endpoint {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug:        slug,
		Title:       "Echo",
		Description: "test upstream",
		Kind:        KindHTTP,
		UpstreamURL: h.up.URL,
		Methods:     []string{"GET", "POST"},
		PayToAETH:   h.payTo,
		PriceUAETH:  1000,
		AuthHeader:  "X-Upstream-Auth",
		AuthValue:   "secret-token",
	})
	defer resp.Body.Close()
	require.Equal(h.t, http.StatusCreated, resp.StatusCode)
	var ep Endpoint
	require.NoError(h.t, json.NewDecoder(resp.Body).Decode(&ep))
	require.Empty(h.t, ep.AuthValue)
	require.True(h.t, ep.AuthSet)
	return ep
}

func TestRegistryCRUDAndAuth(t *testing.T) {
	h := newHarness(t)

	resp := h.do(http.MethodGet, "/api/v1/endpoints", "", nil)
	resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	resp = h.do(http.MethodGet, "/api/v1/endpoints", "aethgw_deadbeef", nil)
	resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	ep := h.register("echo")
	require.Equal(t, "echo", ep.Slug)

	resp = h.do(http.MethodGet, "/api/v1/endpoints/echo", h.apiKey, nil)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var got Endpoint
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&got))
	require.Empty(t, got.AuthValue)
	require.Equal(t, h.up.URL, got.UpstreamURL)

	resp = h.do(http.MethodPost, "/api/v1/endpoints/echo/pause", h.apiKey, map[string]string{})
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	resp = h.do(http.MethodPost, "/api/v1/endpoints/echo/resume", h.apiKey, map[string]string{})
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	resp = h.do(http.MethodPost, "/api/v1/keys/rotate", h.apiKey, map[string]string{})
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var rot struct {
		APIKey string `json:"apiKey"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&rot))
	require.NotEqual(t, h.apiKey, rot.APIKey)

	resp = h.do(http.MethodGet, "/api/v1/endpoints", h.apiKey, nil)
	resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	resp = h.do(http.MethodGet, "/api/v1/endpoints", rot.APIKey, nil)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestAPIKeyHashedAtRest(t *testing.T) {
	h := newHarness(t)
	_, err := h.store.AccountByKeyHash(h.apiKey)
	require.Error(t, err)
	_, err = h.store.AccountByKeyHash(hashKey(h.apiKey))
	require.NoError(t, err)
}

func TestSSRFGuard(t *testing.T) {
	_, err := CheckUpstreamURL("http://127.0.0.1:9/api", false)
	require.Error(t, err)
	_, err = CheckUpstreamURL("http://localhost/api", false)
	require.Error(t, err)
	_, err = CheckUpstreamURL("http://10.0.0.1/api", false)
	require.Error(t, err)
	_, err = CheckUpstreamURL("http://169.254.169.254/latest", false)
	require.Error(t, err)
	_, err = CheckUpstreamURL("http://100.64.1.2/api", false)
	require.Error(t, err)
	_, err = CheckUpstreamURL("ftp://example.com/api", false)
	require.Error(t, err)
	_, err = CheckUpstreamURL("https://example.com/api", false)
	require.NoError(t, err)
	_, err = CheckUpstreamURL("http://127.0.0.1:9/api", true)
	require.NoError(t, err)

	h := newHarness(t)
	h2store := h.store
	gw := NewServer(Config{AllowPrivate: false, Pay: PayConfig{DryRun: true, ChainID: "aether-1"}}, h2store)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()
	body, _ := json.Marshal(EndpointInput{
		Slug: "bad", Title: "Bad", UpstreamURL: "http://127.0.0.1:9/", PayToAETH: testPayTo(), PriceUAETH: 1,
	})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/endpoints", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

func TestPaymentChallengePaidReplay(t *testing.T) {
	h := newHarness(t)
	h.register("echo")

	resp, err := http.Get(h.srv.URL + "/g/echo/hello")
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	require.NotEmpty(t, resp.Header.Get(paywall.HeaderPaymentRequired))
	require.Contains(t, string(body), "accepts")

	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/g/echo/hello", nil)
	sig, err := SandboxHeader("pay-1", h.payTo, RailAETH, x402.PaymentRequirements{Scheme: "exact"})
	require.NoError(t, err)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	paidBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, string(paidBody))
	require.Contains(t, string(paidBody), `"ok":true`)
	require.Contains(t, string(paidBody), `"auth":"secret-token"`)
	require.NotEmpty(t, resp.Header.Get(paywall.HeaderPaymentResponseV2))

	req, _ = http.NewRequest(http.MethodGet, h.srv.URL+"/g/echo/hello", nil)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	replayBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode, string(replayBody))
}

func TestCatalogOpenAPIAndMCP(t *testing.T) {
	h := newHarness(t)
	h.register("echo")

	resp, err := http.Get(h.srv.URL + "/api/catalog")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var cat struct {
		Services []PublicEndpoint `json:"services"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&cat))
	require.Len(t, cat.Services, 1)
	require.Equal(t, "echo", cat.Services[0].Slug)
	require.NotContains(t, cat.Services[0].GatewayURL, h.up.URL)

	resp, err = http.Get(h.srv.URL + "/openapi.json")
	require.NoError(t, err)
	defer resp.Body.Close()
	var spec map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&spec))
	require.Equal(t, "3.1.0", spec["openapi"])
	paths := spec["paths"].(map[string]any)
	require.Contains(t, paths, "/g/echo/")

	resp, err = http.Get(h.srv.URL + "/mcp/catalog.json")
	require.NoError(t, err)
	defer resp.Body.Close()
	var mcp map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&mcp))
	require.Equal(t, "aether-x402-gateway", mcp["name"])
}

func TestSQLitePersistence(t *testing.T) {
	dir := t.TempDir()
	secret := bytes.Repeat([]byte{9}, 32)
	path := filepath.Join(dir, "g.db")
	store, err := OpenStore(path, secret)
	require.NoError(t, err)
	acc, key, err := store.CreateAccount(testPayTo())
	require.NoError(t, err)
	ep := Endpoint{
		ID: "e1", AccountID: acc.ID, Slug: "persist", Title: "P", Kind: KindHTTP,
		UpstreamURL: "https://example.com", Methods: []string{"GET"}, PayToAETH: testPayTo(),
		PriceUAETH: 5, TimeoutMS: 1000, RateLimit: 10, Status: StatusActive,
		InvoiceKey: bytes.Repeat([]byte{1}, 32), CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		AuthHeader: "Authorization", AuthValue: "Bearer upstream",
	}
	require.NoError(t, store.InsertEndpoint(ep))
	require.NoError(t, store.RecordCall(Call{EndpointID: "e1", Slug: "persist", At: time.Now().UTC(), Method: "GET", Path: "/", Status: 402}))
	require.NoError(t, store.Close())

	store, err = OpenStore(path, secret)
	require.NoError(t, err)
	defer store.Close()
	got, err := store.AccountByKeyHash(hashKey(key))
	require.NoError(t, err)
	require.Equal(t, acc.ID, got.ID)
	loaded, err := store.EndpointBySlug("persist")
	require.NoError(t, err)
	require.Equal(t, "Bearer upstream", loaded.AuthValue)
	calls, _, err := store.CountSince("e1", time.Unix(0, 0))
	require.NoError(t, err)
	require.Equal(t, int64(1), calls)
}

func TestProxyKeepsUpstreamPathPrefix(t *testing.T) {
	h := newHarness(t)
	prefixed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"path": r.URL.Path})
	}))
	t.Cleanup(prefixed.Close)
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "prefixed", Title: "Prefixed", UpstreamURL: prefixed.URL + "/v1/echo",
		PayToAETH: h.payTo, PriceUAETH: 10, Methods: []string{"GET"},
	})
	resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/g/prefixed/city", nil)
	sig, err := SandboxHeader("prefix-1", h.payTo, RailAETH, x402.PaymentRequirements{Scheme: "exact"})
	require.NoError(t, err)
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	paid, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer paid.Body.Close()
	body, _ := io.ReadAll(paid.Body)
	require.Equal(t, http.StatusOK, paid.StatusCode, string(body))
	require.Contains(t, string(body), `"/v1/echo/city"`)
}

func TestHealthAndMetrics(t *testing.T) {
	h := newHarness(t)
	resp, err := http.Get(h.srv.URL + "/healthz")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	resp, err = http.Get(h.srv.URL + "/metrics")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
}

func TestSignedChallengeRejectsBadSig(t *testing.T) {
	h := newHarness(t)
	resp := h.do(http.MethodPost, "/api/v1/auth/challenge", "", map[string]string{"address": testPayTo()})
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var ch struct {
		Nonce string `json:"nonce"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&ch))
	resp = h.do(http.MethodPost, "/api/v1/auth/verify", "", map[string]string{
		"address": testPayTo(), "nonce": ch.Nonce, "publicKey": "00", "signature": "00",
	})
	resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestAdminListsAll(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{3}, 32))
	require.NoError(t, err)
	defer store.Close()
	gw := NewServer(Config{AllowPrivate: true, AdminKey: "operator-secret", Pay: PayConfig{DryRun: true, ChainID: "aether-1"}}, store)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/endpoints", nil)
	req.Header.Set("Authorization", "Bearer operator-secret")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestRedeemOnce(t *testing.T) {
	h := newHarness(t)
	until := time.Now().Add(time.Hour)
	require.True(t, h.store.Redeem("k", until))
	require.False(t, h.store.Redeem("k", until))
}
