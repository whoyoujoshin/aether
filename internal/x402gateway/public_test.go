package x402gateway

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

func TestLoginDoesNotRotateAPIKey(t *testing.T) {
	h := newHarness(t)
	priv, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	pub := priv.PubKey().(*mldsa.PubKey)
	addr := sdk.AccAddress(pub.Address()).String()

	login := func() (token, apiKey string) {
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
		var out struct {
			Token  string `json:"token"`
			APIKey string `json:"apiKey"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
		require.NotEmpty(t, out.Token)
		return out.Token, out.APIKey
	}

	_, firstKey := login()
	require.NotEmpty(t, firstKey)
	_, secondKey := login()
	require.Empty(t, secondKey, "a later login must not rotate the API key")

	resp := h.do(http.MethodGet, "/api/v1/endpoints", firstKey, nil)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestHealthFailsClosed(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{2}, 32))
	require.NoError(t, err)
	defer store.Close()

	gw := NewServer(Config{
		AllowPrivate: true,
		Pay:          PayConfig{DryRun: true, ChainID: "aether-1"},
		NodePing:     func() error { return errors.New("down") },
	}, store)
	rec := httptest.NewRecorder()
	gw.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), "node unreachable")

	require.NoError(t, store.Close())
	gw.health.at = time.Time{}
	rec = httptest.NewRecorder()
	gw.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), "store unreadable")
}

func TestHealthzIsNotRateLimited(t *testing.T) {
	h := newHarness(t)
	for i := 0; i < publicRatePerMin+5; i++ {
		resp, err := http.Get(h.srv.URL + "/healthz")
		require.NoError(t, err)
		resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
	}
}

func TestCatalogRateLimited(t *testing.T) {
	h := newHarness(t)
	var last int
	for i := 0; i < publicRatePerMin+1; i++ {
		resp, err := http.Get(h.srv.URL + "/api/catalog")
		require.NoError(t, err)
		last = resp.StatusCode
		resp.Body.Close()
	}
	require.Equal(t, http.StatusTooManyRequests, last)
}

func TestDiscoveryResourcesShape(t *testing.T) {
	h := newHarness(t)
	h.register("echo")
	resp, err := http.Get(h.srv.URL + "/discovery/resources")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var out discoveryListResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	require.Equal(t, 2, out.X402Version)
	require.Len(t, out.Items, 1)
	require.Equal(t, "http://gateway.test/g/echo/", out.Items[0].Resource)
	require.Equal(t, "http", out.Items[0].Type)
	require.NotEmpty(t, out.Items[0].Accepts)
	require.Equal(t, "exact", out.Items[0].Accepts[0].Scheme)
	require.Equal(t, 1, out.Pagination.Total)

	resp, err = http.Get(h.srv.URL + "/discovery/search?query=echo")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, _ := io.ReadAll(resp.Body)
	require.Contains(t, string(body), `"resources"`)

	resp, err = http.Get(h.srv.URL + "/discovery/search")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

func TestSSRFBlocksCGNATAndIPv6Mapped(t *testing.T) {
	_, err := CheckUpstreamURL("http://100.64.0.1/api", false)
	require.Error(t, err)
	_, err = CheckUpstreamURL("http://[::ffff:127.0.0.1]/api", false)
	require.Error(t, err)
	_, err = CheckUpstreamURL("http://[fc00::1]/api", false)
	require.Error(t, err)
}

func TestAuthHeaderRejected(t *testing.T) {
	h := newHarness(t)
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "badhdr", Title: "Bad", UpstreamURL: h.up.URL, PayToAETH: h.payTo, PriceUAETH: 10,
		AuthHeader: "Host", AuthValue: "evil.example",
	})
	defer resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

func TestEndpointCapAndTitleLimit(t *testing.T) {
	h := newHarness(t)
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "long", Title: strings.Repeat("a", maxTitleLen+1), UpstreamURL: h.up.URL, PayToAETH: h.payTo, PriceUAETH: 10,
	})
	resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)

	for i := 0; i < maxEndpointsAccount; i++ {
		slug := "ep" + strings.Repeat("x", 0) + itoa(i)
		resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
			Slug: slug, Title: "T", UpstreamURL: h.up.URL, PayToAETH: h.payTo, PriceUAETH: 10,
		})
		resp.Body.Close()
		require.Equal(t, http.StatusCreated, resp.StatusCode, slug)
	}
	resp = h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "overflow", Title: "T", UpstreamURL: h.up.URL, PayToAETH: h.payTo, PriceUAETH: 10,
	})
	resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

func TestGatewayConcurrencyCap(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{1}, 32))
	require.NoError(t, err)
	defer store.Close()
	started := make(chan struct{})
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		_, _ = w.Write([]byte("ok"))
	}))
	defer up.Close()

	gw := NewServer(Config{
		AllowPrivate:  true,
		MaxConcurrent: 1,
		Pay:           PayConfig{DryRun: true, ChainID: "aether-1"},
	}, store)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()
	h := &harness{t: t, store: store, srv: srv, up: up}
	h.apiKey, h.payTo = h.signIn()
	h.register("slow")

	pay := func(id string) *http.Request {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/g/slow/", nil)
		sig, err := SandboxHeader(id, h.payTo, RailAETH, x402.PaymentRequirements{Scheme: "exact"})
		require.NoError(t, err)
		req.Header.Set(paywall.HeaderPaymentSignature, sig)
		return req
	}

	done := make(chan int)
	go func() {
		resp, err := http.DefaultClient.Do(pay("slow-1"))
		if err != nil {
			done <- 0
			return
		}
		resp.Body.Close()
		done <- resp.StatusCode
	}()
	<-started
	busy, err := http.DefaultClient.Do(pay("slow-2"))
	require.NoError(t, err)
	busy.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, busy.StatusCode)
	close(release)
	require.Equal(t, http.StatusOK, <-done)
}

func TestOversizedBodyRejected(t *testing.T) {
	h := newHarness(t)
	h.register("echo")
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/g/echo/", strings.NewReader(strings.Repeat("x", defaultMaxBody+10)))
	req.ContentLength = int64(defaultMaxBody + 10)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
