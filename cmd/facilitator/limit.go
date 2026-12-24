package main

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Per-caller limits for a public, unauthenticated facilitator. Each
// /verify and /settle is work on the node (simulation, and for settle a
// wait for the block), so one caller must not be able to flood it.
// /healthz is never limited: monitoring has to reach it under load.

const (
	defaultRatePerMin = 120
	defaultBurst      = 40
	limiterIdle       = 10 * time.Minute
	limiterSweep      = time.Minute
)

type bucket struct {
	tokens float64
	last   time.Time
}

type rateLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	perMin  float64
	burst   float64
	buckets map[string]*bucket
	swept   time.Time
	trusted map[string]bool
}

func newRateLimiter(perMin, burst int, trusted map[string]bool) *rateLimiter {
	if trusted == nil {
		trusted = map[string]bool{}
	}
	return &rateLimiter{
		now:     time.Now,
		perMin:  float64(perMin),
		burst:   float64(burst),
		buckets: map[string]*bucket{},
		trusted: trusted,
	}
}

func (l *rateLimiter) allow(ip string) bool {
	if l == nil || l.perMin <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.swept) > limiterSweep {
		for k, b := range l.buckets {
			if now.Sub(b.last) > limiterIdle {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b := l.buckets[ip]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[ip] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.perMin / 60
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// clientIP is who's asking: the connection's address, or, when that's a
// trusted reverse proxy, the nearest address in X-Forwarded-For that
// isn't one. Headers from anyone else are ignored, so a direct caller
// can't pick its own identity.
func clientIP(r *http.Request, trusted map[string]bool) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !trusted[host] {
		return host
	}
	hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		if hop == "" {
			continue
		}
		if net.ParseIP(hop) == nil {
			break
		}
		if !trusted[hop] {
			return hop
		}
	}
	return host
}

func parseTrusted(list string) map[string]bool {
	out := map[string]bool{}
	for _, s := range strings.Split(list, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out[s] = true
		}
	}
	return out
}

// limitRate answers 429 when this caller is over --rate-per-min.
// GET /healthz is never limited.
func limitRate(next http.Handler, lim *rateLimiter) http.Handler {
	if lim == nil || lim.perMin <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if !lim.allow(clientIP(r, lim.trusted)) {
			w.Header().Set("Retry-After", "10")
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate limited"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// limit answers 503 to POSTs beyond max at once, so a flood can't queue
// unbounded work on the node.
func limit(next http.Handler, max int) http.Handler {
	if max <= 0 {
		return next
	}
	slots := make(chan struct{}, max)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
			next.ServeHTTP(w, r)
		default:
			w.Header().Set("Retry-After", "1")
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "busy"})
		}
	})
}
