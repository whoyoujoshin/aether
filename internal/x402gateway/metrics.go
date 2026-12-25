package x402gateway

import (
	"fmt"
	"net"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"

	prommetrics "github.com/whoyoujoshin/aether/internal/metrics"
)

type metrics struct {
	requests   atomic.Int64
	challenges atomic.Int64
	paid       atomic.Int64
	rejected   atomic.Int64
	upstream   atomic.Int64

	routeMu   sync.Mutex
	routePaid map[string]int64
}

func (m *metrics) addRoutePaid(slug string) {
	slug = prommetrics.SanitizeLabel(slug, 64)
	m.routeMu.Lock()
	if m.routePaid == nil {
		m.routePaid = map[string]int64{}
	}
	m.routePaid[slug]++
	m.routeMu.Unlock()
}

func (m *metrics) routeSnapshot() []struct {
	slug string
	n    int64
} {
	m.routeMu.Lock()
	defer m.routeMu.Unlock()
	out := make([]struct {
		slug string
		n    int64
	}, 0, len(m.routePaid))
	for slug, n := range m.routePaid {
		out = append(out, struct {
			slug string
			n    int64
		}{slug, n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].slug < out[j].slug })
	return out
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
	fmt.Fprintf(w, "# HELP x402gateway_requests_total Proxied /g/ requests.\n")
	fmt.Fprintf(w, "# TYPE x402gateway_requests_total counter\n")
	fmt.Fprintf(w, "x402gateway_requests_total %d\n", s.metrics.requests.Load())
	fmt.Fprintf(w, "# HELP x402gateway_proxied_requests_total Proxied /g/ requests (same as x402gateway_requests_total).\n")
	fmt.Fprintf(w, "# TYPE x402gateway_proxied_requests_total counter\n")
	fmt.Fprintf(w, "x402gateway_proxied_requests_total %d\n", s.metrics.requests.Load())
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
	fmt.Fprintf(w, "# HELP x402gateway_route_payments_total Paid proxied requests by endpoint slug.\n")
	fmt.Fprintf(w, "# TYPE x402gateway_route_payments_total counter\n")
	for _, row := range s.metrics.routeSnapshot() {
		fmt.Fprintf(w, "x402gateway_route_payments_total{route=%q} %d\n", row.slug, row.n)
	}
}
