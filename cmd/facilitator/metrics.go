package main

import (
	"context"
	"time"

	"github.com/whoyoujoshin/aether/internal/metrics"
	"github.com/whoyoujoshin/aether/x402"
)

// facilitatorMetrics is the facilitator's Prometheus series. A nil
// pointer is a no-op, so tests and a process started without
// --metrics-addr record nothing.
type facilitatorMetrics struct {
	reg *metrics.Registry

	verify    *metrics.CounterVec
	settle    *metrics.CounterVec
	settleDur *metrics.Histogram
	claims    *metrics.Counter
	sponsor   *metrics.Counter
	rateLimit *metrics.Counter
	up        *metrics.Gauge
}

func newFacilitatorMetrics() *facilitatorMetrics {
	r := metrics.New()
	m := &facilitatorMetrics{
		reg:       r,
		verify:    r.CounterVec("aether_facilitator_verify_total", "Verify calls by scheme and result.", "scheme", "result"),
		settle:    r.CounterVec("aether_facilitator_settle_total", "Settle calls by scheme and result.", "scheme", "result"),
		settleDur: r.Histogram("aether_facilitator_settle_duration_seconds", "Settle latency in seconds.", metrics.DefaultLatencyBuckets),
		claims:    r.Counter("aether_facilitator_claim_store_errors_total", "Settlement claim-store errors."),
		sponsor:   r.Counter("aether_facilitator_sponsored_fee_rejections_total", "Payments refused for a sponsored-fee check (fee or gas)."),
		rateLimit: r.Counter("aether_facilitator_rate_limit_hits_total", "Requests turned away by --rate-per-min."),
		up:        r.Gauge("aether_facilitator_up", "1 while the facilitator process is serving."),
	}
	m.up.Set(1)
	return m
}

func (m *facilitatorMetrics) observeVerify(scheme, result string) {
	if m == nil {
		return
	}
	m.verify.Inc(metrics.SanitizeLabel(scheme, 32), metrics.SanitizeLabel(result, 64))
	if sponsoredFeeReason(result) {
		m.sponsor.Inc()
	}
}

func (m *facilitatorMetrics) observeSettle(scheme, result string, d time.Duration) {
	if m == nil {
		return
	}
	m.settle.Inc(metrics.SanitizeLabel(scheme, 32), metrics.SanitizeLabel(result, 64))
	m.settleDur.Observe(d.Seconds())
	if sponsoredFeeReason(result) {
		m.sponsor.Inc()
	}
}

func (m *facilitatorMetrics) claimError() {
	if m == nil {
		return
	}
	m.claims.Inc()
}

func (m *facilitatorMetrics) rateLimited() {
	if m == nil {
		return
	}
	m.rateLimit.Inc()
}

func sponsoredFeeReason(reason string) bool {
	return reason == x402.ReasonFee || reason == x402.ReasonGas
}

func schemeOf(req x402.VerifyRequest) string {
	if s := req.PaymentRequirements.Scheme; s != "" {
		return s
	}
	if s := req.PaymentPayload.Accepted.Scheme; s != "" {
		return s
	}
	return x402.SchemeExact
}

func resultOfVerify(ok bool, reason string) string {
	if ok {
		return "ok"
	}
	if reason == "" {
		return "invalid"
	}
	return reason
}

func resultOfSettle(ok bool, reason string) string {
	if ok {
		return "ok"
	}
	if reason == "" {
		return "error"
	}
	return reason
}

// countingClaims wraps a ClaimStore and counts store errors.
type countingClaims struct {
	inner x402.ClaimStore
	m     *facilitatorMetrics
}

func (c countingClaims) Get(ctx context.Context, network, hash string) (x402.Claim, bool, error) {
	cl, found, err := c.inner.Get(ctx, network, hash)
	if err != nil {
		c.m.claimError()
	}
	return cl, found, err
}

func (c countingClaims) Create(ctx context.Context, claim x402.Claim) (x402.Claim, bool, error) {
	existing, created, err := c.inner.Create(ctx, claim)
	if err != nil {
		c.m.claimError()
	}
	return existing, created, err
}

func (c countingClaims) SetState(ctx context.Context, network, hash string, state x402.ClaimState, reason string) error {
	err := c.inner.SetState(ctx, network, hash, state, reason)
	if err != nil {
		c.m.claimError()
	}
	return err
}
