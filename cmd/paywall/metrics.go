package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/whoyoujoshin/aether/internal/metrics"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

type paywallMetrics struct {
	reg *metrics.Registry

	challenges *metrics.Counter
	payments   *metrics.CounterVec
	replays    *metrics.Counter
	receipts   *metrics.CounterVec
	upstream   *metrics.Counter
	up         *metrics.Gauge
}

func newPaywallMetrics() *paywallMetrics {
	r := metrics.New()
	m := &paywallMetrics{
		reg:        r,
		challenges: r.Counter("aether_paywall_challenges_total", "HTTP 402 payment challenges."),
		payments:   r.CounterVec("aether_paywall_payments_total", "Verified payments that reached the upstream, by scheme.", "scheme"),
		replays:    r.Counter("aether_paywall_replay_rejections_total", "Payments refused because the invoice or authorization was already used."),
		receipts:   r.CounterVec("aether_paywall_receipts_total", "Signed receipts issued on paid responses.", "alg"),
		upstream:   r.Counter("aether_paywall_upstream_5xx_total", "Upstream responses with status 5xx."),
		up:         r.Gauge("aether_paywall_up", "1 while the paywall process is serving."),
	}
	m.up.Set(1)
	return m
}

func (m *paywallMetrics) wrap(next http.Handler) http.Handler {
	if m == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &paywallCapture{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		m.observe(r, rec)
	})
}

func (m *paywallMetrics) observe(r *http.Request, rec *paywallCapture) {
	if rec.status == http.StatusPaymentRequired {
		m.challenges.Inc()
		if replayed(rec.body.Bytes()) {
			m.replays.Inc()
		}
		return
	}
	if rec.status >= 500 {
		m.upstream.Inc()
	}
	if rec.status > 0 && rec.status != http.StatusPaymentRequired && paidRequest(r) {
		m.payments.Inc(metrics.SanitizeLabel(schemeOfRequest(r), 32))
	}
	if rec.Header().Get(paywall.HeaderReceipt) != "" {
		m.receipts.Inc("mldsa44")
	}
	if rec.Header().Get(paywall.HeaderOfferReceiptKey) != "" || offerReceiptIssued(rec.Header()) {
		m.receipts.Inc("mldsa65")
	}
}

func paidRequest(r *http.Request) bool {
	return r.Header.Get(paywall.HeaderPayment) != "" || r.Header.Get(paywall.HeaderPaymentSignature) != ""
}

func schemeOfRequest(r *http.Request) string {
	if r.Header.Get(paywall.HeaderPaymentSignature) != "" {
		return x402.SchemeExact
	}
	var pay struct {
		Scheme string `json:"scheme"`
	}
	if err := paywall.DecodeHeader(r.Header.Get(paywall.HeaderPayment), &pay); err == nil && pay.Scheme != "" {
		return pay.Scheme
	}
	return paywall.Scheme
}

func replayed(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	var pr struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &pr); err == nil {
		return pr.Error == paywall.ErrAlreadyRedeemed
	}
	return bytes.Contains(body, []byte(paywall.ErrAlreadyRedeemed))
}

func offerReceiptIssued(h http.Header) bool {
	for _, name := range []string{paywall.HeaderPaymentResponse, paywall.HeaderPaymentResponseV2} {
		raw := h.Get(name)
		if raw == "" {
			continue
		}
		var obj map[string]any
		if err := paywall.DecodeHeader(raw, &obj); err != nil {
			continue
		}
		ext, _ := obj["extensions"].(map[string]any)
		if ext == nil {
			continue
		}
		if _, ok := ext[paywall.OfferReceiptExtension]; ok {
			return true
		}
		// Some encodings nest the artifact under info.
		if info, _ := ext["info"].(map[string]any); info != nil {
			if _, ok := info["receipt"]; ok {
				return true
			}
		}
	}
	return strings.Contains(h.Get(paywall.HeaderPaymentResponseV2), "offer-receipt")
}

// paywallCapture records status, a bounded 402 body, and still writes
// through to the client.
type paywallCapture struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
	wrote  bool
}

func (c *paywallCapture) WriteHeader(code int) {
	if !c.wrote {
		c.status = code
		c.wrote = true
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *paywallCapture) Write(p []byte) (int, error) {
	if !c.wrote {
		c.WriteHeader(http.StatusOK)
	}
	if c.status == http.StatusPaymentRequired && c.body.Len() < 8<<10 {
		remain := 8<<10 - c.body.Len()
		if len(p) > remain {
			c.body.Write(p[:remain])
		} else {
			c.body.Write(p)
		}
	}
	return c.ResponseWriter.Write(p)
}

func (c *paywallCapture) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func (c *paywallCapture) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
