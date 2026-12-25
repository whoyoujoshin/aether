package main

import (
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
