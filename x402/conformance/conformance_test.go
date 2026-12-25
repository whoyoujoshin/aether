package conformance

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

func TestAllowTarget_LoopbackAndLive(t *testing.T) {
	require.NoError(t, AllowTarget("http://127.0.0.1:8403/hello", false))
	require.NoError(t, AllowTarget("http://localhost:8403/", false))
	err := AllowTarget("https://explorer.aethchain.org/svc/hello/", false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "--live")
	require.NoError(t, AllowTarget("https://explorer.aethchain.org/svc/hello/", true))
}

func TestProbe_MockSeller(t *testing.T) {
	mock := startTestMock(t)
	rep := Probe(mock.SellerURL, ProbeOptions{Live: true, Client: Client(5 * time.Second)})
	require.True(t, rep.OK, failDetail(rep))
	require.Equal(t, 0, rep.Failed())
}

func TestProbe_RejectsMissingHeaderAndWrongNetwork(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"x402Version":2}`))
	}))
	t.Cleanup(srv.Close)
	rep := Probe(srv.URL, ProbeOptions{Client: Client(5 * time.Second)})
	require.False(t, rep.OK)
	require.Contains(t, failDetail(rep), "PAYMENT-REQUIRED")

	mock := startTestMock(t)
	rep = Probe(mock.SellerURL, ProbeOptions{Network: "cosmos:other-1", Live: true, Client: Client(5 * time.Second)})
	require.False(t, rep.OK)
}

func TestProbe_RemoteWithoutLive(t *testing.T) {
	rep := Probe("https://example.invalid/paid", ProbeOptions{})
	require.False(t, rep.OK)
	require.Contains(t, failDetail(rep), "--live")
}

func TestDiscovery_MockCatalog(t *testing.T) {
	mock := startTestMock(t)
	rep := Discovery(mock.DiscoveryURL, DiscoveryOptions{Live: true, Client: Client(5 * time.Second)})
	require.True(t, rep.OK, failDetail(rep))
}

func TestDiscovery_RejectsBrokenSchema(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"x402Version": 1, "items": []any{}})
	}))
	t.Cleanup(srv.Close)
	rep := Discovery(srv.URL, DiscoveryOptions{Client: Client(5 * time.Second)})
	require.False(t, rep.OK)
}

func TestReceipt_AetherAndOfferReceipt(t *testing.T) {
	mock := startTestMock(t)

	// Pay the mock once and verify both receipt formats from the response.
	probe, _, err := get(Client(5*time.Second), mock.SellerURL, nil)
	require.NoError(t, err)
	var pr x402.PaymentRequired
	require.NoError(t, paywall.DecodeHeader(probe.Header.Get(paywall.HeaderPaymentRequired), &pr))
	req, ok := pickExact(pr, x402.Network(mock.ChainID))
	require.True(t, ok)
	tx, err := signExact(mock.Signer(), req, req.PayTo, req.Amount, 20, 200000, "", 0)
	require.NoError(t, err)
	header, err := PaymentHeader(req, mock.SellerURL, tx)
	require.NoError(t, err)
	paid, _, err := get(Client(5*time.Second), mock.SellerURL, http.Header{paywall.HeaderPaymentSignature: {header}})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, paid.StatusCode)

	aether := Receipt(paid.Header.Get(paywall.HeaderReceipt), nil, ReceiptOptions{})
	require.True(t, aether.OK, failDetail(aether))

	var settle x402.SettleResponse
	require.NoError(t, paywall.DecodeHeader(paid.Header.Get(paywall.HeaderPaymentResponseV2), &settle))
	raw, err := json.Marshal(map[string]any{"extensions": settle.Extensions})
	require.NoError(t, err)
	offer := Receipt("", raw, ReceiptOptions{})
	require.True(t, offer.OK, failDetail(offer))

	tampered := paid.Header.Get(paywall.HeaderReceipt)
	require.NotEmpty(t, tampered)
	bad := Receipt(tampered[:len(tampered)-4]+"AAAA", nil, ReceiptOptions{})
	require.False(t, bad.OK)
}

func TestReceipt_SpecAppendixA(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "paywall", "testdata", "offer-receipt-vectors.json"))
	require.NoError(t, err)
	var v struct {
		Spec struct {
			JWK     json.RawMessage     `json:"jwk"`
			Receipt paywall.JWSArtifact `json:"receipt"`
		} `json:"specAppendixA"`
	}
	require.NoError(t, json.Unmarshal(raw, &v))
	dir := t.TempDir()
	path := filepath.Join(dir, "offer-receipt.json")
	bz, err := json.Marshal(v.Spec.Receipt)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, bz, 0o644))

	// Appendix A needs the published JWK: load it through Assess by
	// writing a combined check with the receipt command path.
	rep := Receipt(path, nil, ReceiptOptions{})
	// Without the pubkey and with no jwk in the vector header this fails;
	// receiptcheck documents that. Load pubkey via a tiny local verify.
	if !rep.OK {
		pubPath := filepath.Join(dir, "pub.jwk")
		require.NoError(t, os.WriteFile(pubPath, v.Spec.JWK, 0o644))
		pub, err := loadTestPub(pubPath)
		require.NoError(t, err)
		rep = Receipt(path, nil, ReceiptOptions{Pub: pub, Now: time.Unix(1703123456, 0)})
	}
	require.True(t, rep.OK, failDetail(rep))
}

func TestSuite_SelfTest(t *testing.T) {
	rep := Suite(SuiteOptions{SelfTest: true})
	require.True(t, rep.OK, failDetail(rep))
	require.GreaterOrEqual(t, len(rep.Checks), 40)
}

func TestSuite_ReadOnlyRemoteNeedsLive(t *testing.T) {
	rep := Suite(SuiteOptions{URL: "https://example.invalid/paid"})
	require.False(t, rep.OK)
}

func TestReport_JSONAndTable(t *testing.T) {
	rep := Report{Command: "probe", Target: "http://127.0.0.1/", Checks: []Check{{Name: "x", Status: Pass, Detail: "ok"}}}
	rep.Finish()
	require.True(t, rep.OK)
	var buf []byte
	w := &sliceWriter{b: &buf}
	require.NoError(t, rep.WriteJSON(w))
	require.Contains(t, string(buf), `"ok": true`)
	buf = nil
	require.NoError(t, rep.WriteTable(w))
	require.Contains(t, string(buf), "PASS")
}

func startTestMock(t *testing.T) *Mock {
	t.Helper()
	mock, err := StartMock(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(mock.Close)
	return mock
}

func failDetail(rep Report) string {
	var s string
	for _, c := range rep.Checks {
		if c.Status == Fail {
			s += c.Name + ": " + c.Detail + "\n"
		}
	}
	if s == "" {
		return "ok"
	}
	return s
}

type sliceWriter struct{ b *[]byte }

func (w *sliceWriter) Write(p []byte) (int, error) {
	*w.b = append(*w.b, p...)
	return len(p), nil
}

func loadTestPub(path string) (*mldsa65Public, error) {
	return parsePubFile(path)
}
