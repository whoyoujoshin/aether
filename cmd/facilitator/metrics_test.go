package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/internal/metrics"
	"github.com/whoyoujoshin/aether/x402"
)

func TestMetricsOffByDefaultHandlerUnchanged(t *testing.T) {
	h := newHandler(x402.NewFacilitator("aether-testnet-1", downChain{}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestFacilitatorMetricsRecordsVerifyAndSettle(t *testing.T) {
	fm := newFacilitatorMetrics()
	s := newServer(x402.NewFacilitator("aether-testnet-1", downChain{}), serverConfig{})
	s.metrics = fm
	h := s.handler()

	code, _ := do(t, h, "POST", "/verify", "{not json")
	require.Equal(t, 400, code)

	v1 := `{"x402Version":1,"paymentPayload":{"x402Version":1,"accepted":{"scheme":"exact"},"payload":{}},"paymentRequirements":{"scheme":"exact"}}`
	code, _ = do(t, h, "POST", "/verify", v1)
	require.Equal(t, 200, code)
	code, _ = do(t, h, "POST", "/settle", v1)
	require.Equal(t, 200, code)

	text := fm.reg.Gather()
	require.Contains(t, text, `aether_facilitator_verify_total{scheme="exact",result="invalid_payload"}`)
	require.Contains(t, text, `aether_facilitator_verify_total{scheme="exact",result="invalid_x402_version"}`)
	require.Contains(t, text, `aether_facilitator_settle_total{scheme="exact",result="invalid_x402_version"}`)
	require.Contains(t, text, "aether_facilitator_settle_duration_seconds_count")
	require.Contains(t, text, "aether_facilitator_up 1")
}

func TestFacilitatorRateLimitMetric(t *testing.T) {
	fm := newFacilitatorMetrics()
	lim := newRateLimiter(60, 1, nil)
	lim.onReject = fm.rateLimited
	h := limitRate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), lim)
	req := httptest.NewRequest("POST", "/verify", nil)
	req.RemoteAddr = "1.1.1.1:9"
	h.ServeHTTP(httptest.NewRecorder(), req)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Contains(t, fm.reg.Gather(), "aether_facilitator_rate_limit_hits_total 1")
}

type errClaims struct{}

func (errClaims) Get(context.Context, string, string) (x402.Claim, bool, error) {
	return x402.Claim{}, false, errors.New("disk")
}
func (errClaims) Create(context.Context, x402.Claim) (x402.Claim, bool, error) {
	return x402.Claim{}, false, errors.New("disk")
}
func (errClaims) SetState(context.Context, string, string, x402.ClaimState, string) error {
	return errors.New("disk")
}

func TestCountingClaimsRecordsStoreErrors(t *testing.T) {
	fm := newFacilitatorMetrics()
	c := countingClaims{inner: errClaims{}, m: fm}
	_, _, err := c.Get(context.Background(), "n", "h")
	require.Error(t, err)
	_, _, err = c.Create(context.Background(), x402.Claim{})
	require.Error(t, err)
	require.Error(t, c.SetState(context.Background(), "n", "h", "failed", "x"))
	require.Contains(t, fm.reg.Gather(), "aether_facilitator_claim_store_errors_total 3")
}

func TestSponsoredFeeRejectionMetric(t *testing.T) {
	fm := newFacilitatorMetrics()
	fm.observeVerify("exact", x402.ReasonFee)
	fm.observeSettle("exact", x402.ReasonGas, 0)
	text := fm.reg.Gather()
	require.Contains(t, text, "aether_facilitator_sponsored_fee_rejections_total 2")
}

func TestMetricsStartLoopbackOnly(t *testing.T) {
	_, err := metrics.Start("0.0.0.0:19130", http.NotFoundHandler())
	require.Error(t, err)
}

func TestMetricsHandlerText(t *testing.T) {
	fm := newFacilitatorMetrics()
	srv := httptest.NewServer(fm.reg.Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/metrics")
	require.NoError(t, err)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	require.Equal(t, 200, resp.StatusCode)
	require.True(t, strings.Contains(string(body), "aether_facilitator_up"))
}
