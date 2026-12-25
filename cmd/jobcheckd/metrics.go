package main

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/whoyoujoshin/aether/internal/metrics"
	"github.com/whoyoujoshin/aether/jobcheck"
)

type jobcheckMetrics struct {
	reg *metrics.Registry

	runs     *metrics.CounterVec
	duration *metrics.Histogram
	up       *metrics.Gauge
}

func newJobcheckMetrics() *jobcheckMetrics {
	r := metrics.New()
	m := &jobcheckMetrics{
		reg:      r,
		runs:     r.CounterVec("aether_jobcheckd_runs_total", "Sandboxed job check runs by result.", "result"),
		duration: r.Histogram("aether_jobcheckd_duration_seconds", "Job check execution duration in seconds.", metrics.DefaultLatencyBuckets),
		up:       r.Gauge("aether_jobcheckd_up", "1 while jobcheckd is serving."),
	}
	m.up.Set(1)
	return m
}

func (m *jobcheckMetrics) wrap(next http.Handler) http.Handler {
	if m == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/run" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusCapture{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		m.duration.ObserveDuration(start)
		m.runs.Inc(jobcheckResult(rec.status, rec.body))
	})
}

func jobcheckResult(status int, body []byte) string {
	if status != http.StatusOK {
		return "error"
	}
	var signed jobcheck.SignedVerdict
	if err := json.Unmarshal(body, &signed); err != nil {
		return "error"
	}
	if signed.Verdict.TimedOut {
		return "timeout"
	}
	if signed.Verdict.Passed {
		return "pass"
	}
	return "fail"
}

type statusCapture struct {
	http.ResponseWriter
	status int
	body   []byte
	wrote  bool
}

func (c *statusCapture) WriteHeader(code int) {
	if !c.wrote {
		c.status = code
		c.wrote = true
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *statusCapture) Write(p []byte) (int, error) {
	if !c.wrote {
		c.WriteHeader(http.StatusOK)
	}
	if len(c.body) < 64<<10 {
		c.body = append(c.body, p...)
	}
	return c.ResponseWriter.Write(p)
}
