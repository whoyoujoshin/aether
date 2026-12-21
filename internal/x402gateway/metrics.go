package x402gateway

import (
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
)

type metrics struct {
	requests   atomic.Int64
	challenges atomic.Int64
	paid       atomic.Int64
	rejected   atomic.Int64
	upstream   atomic.Int64
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("format") == "json" {
		writeJSON(w, http.StatusOK, map[string]any{
			"requests":   s.metrics.requests.Load(),
			"challenges": s.metrics.challenges.Load(),
			"paid":       s.metrics.paid.Load(),
			"rejected":   s.metrics.rejected.Load(),
			"upstream":   s.metrics.upstream.Load(),
		})
		return
	}
	endpoints, calls, paid, _ := s.store.GlobalCounts()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	fmt.Fprintf(w, "# HELP x402gateway_requests_total Gateway requests.\n")
	fmt.Fprintf(w, "# TYPE x402gateway_requests_total counter\n")
	fmt.Fprintf(w, "x402gateway_requests_total %d\n", s.metrics.requests.Load())
	fmt.Fprintf(w, "# TYPE x402gateway_challenges_total counter\n")
	fmt.Fprintf(w, "x402gateway_challenges_total %d\n", s.metrics.challenges.Load())
	fmt.Fprintf(w, "# TYPE x402gateway_paid_total counter\n")
	fmt.Fprintf(w, "x402gateway_paid_total %d\n", s.metrics.paid.Load())
	fmt.Fprintf(w, "# TYPE x402gateway_rejected_total counter\n")
	fmt.Fprintf(w, "x402gateway_rejected_total %d\n", s.metrics.rejected.Load())
	fmt.Fprintf(w, "# TYPE x402gateway_upstream_errors_total counter\n")
	fmt.Fprintf(w, "x402gateway_upstream_errors_total %d\n", s.metrics.upstream.Load())
	fmt.Fprintf(w, "# TYPE x402gateway_endpoints gauge\n")
	fmt.Fprintf(w, "x402gateway_endpoints %d\n", endpoints)
	fmt.Fprintf(w, "# TYPE x402gateway_calls_total counter\n")
	fmt.Fprintf(w, "x402gateway_calls_total %d\n", calls)
	fmt.Fprintf(w, "# TYPE x402gateway_paid_calls_total counter\n")
	fmt.Fprintf(w, "x402gateway_paid_calls_total %d\n", paid)
}
