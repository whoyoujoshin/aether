package main

import (
	"errors"
	"time"

	"github.com/whoyoujoshin/aether/internal/metrics"
	"github.com/whoyoujoshin/aether/jobs"
)

type arbiterMetrics struct {
	reg *metrics.Registry

	checks   *metrics.CounterVec
	duration *metrics.Histogram
	rulings  *metrics.CounterVec
	up       *metrics.Gauge

	modelAsks      *metrics.CounterVec
	settleFailures *metrics.Counter
	unsettled      *metrics.Gauge
}

func newArbiterMetrics() *arbiterMetrics {
	r := metrics.New()
	m := &arbiterMetrics{
		reg:      r,
		checks:   r.CounterVec("aether_arbiter_check_runs_total", "Sandboxed job check runs by result.", "result"),
		duration: r.Histogram("aether_arbiter_check_duration_seconds", "Job check execution duration in seconds.", metrics.DefaultLatencyBuckets),
		rulings:  r.CounterVec("aether_arbiter_rulings_total", "Rulings made, by verdict and method.", "verdict", "method"),
		up:       r.Gauge("aether_arbiter_up", "1 while the arbiter is serving."),
	}
	m.modelAsks = r.CounterVec("aether_arbiter_model_asks_total", "Times the model was asked, by how it ended (ruled, declined, error).", "result")
	m.settleFailures = r.Counter("aether_arbiter_settlement_failures_total", "Settling transactions that failed in their block (each is signed again while the escrow is open).")
	m.unsettled = r.Gauge("aether_arbiter_unsettled_rulings", "Rulings whose settlement failed in a block and whose escrow is still open. Alert when this stays above 0.")
	m.unsettled.Set(0)
	m.up.Set(1)
	return m
}

func (m *arbiterMetrics) observeCheck(res jobs.CheckResult, err error, d time.Duration) {
	if m == nil {
		return
	}
	m.duration.Observe(d.Seconds())
	switch {
	case err != nil:
		m.checks.Inc("error")
	case res.TimedOut:
		m.checks.Inc("timeout")
	case res.Passed:
		m.checks.Inc("pass")
	default:
		m.checks.Inc("fail")
	}
}

func (m *arbiterMetrics) observeRuling(verdict, method string) {
	if m == nil {
		return
	}
	m.rulings.Inc(metrics.SanitizeLabel(verdict, 32), metrics.SanitizeLabel(method, 32))
}

func (m *arbiterMetrics) observeSettlementFailure() {
	if m == nil {
		return
	}
	m.settleFailures.Inc()
}

func (m *arbiterMetrics) setUnsettled(n int) {
	if m == nil {
		return
	}
	m.unsettled.Set(float64(n))
}

func (m *arbiterMetrics) observeModelAsk(err error) {
	if m == nil {
		return
	}
	switch {
	case err == nil:
		m.modelAsks.Inc("ruled")
	case errors.Is(err, errDeclined):
		m.modelAsks.Inc("declined")
	default:
		m.modelAsks.Inc("error")
	}
}
