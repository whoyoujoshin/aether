package main

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Public HTTP limits. The public server holds no key, but every call is a
// gRPC query on the node behind it, so a hosted copy caps how fast one
// caller (and all callers together) can ask, and how big a request is.
// The reverse proxy (Caddy) has no rate-limit module here, so it is done
// in-process, keyed on the caller the proxy reports.

const publicMaxBody = 64 << 10 // an MCP request is a few hundred bytes

var (
	publicRatePerMin   = 120 // requests per caller per minute; 0 turns the limit off
	publicBurst        = 40
	publicMaxInFlight  = 64 // concurrent requests in all; 0 turns the cap off
	publicLimiterIdle  = 10 * time.Minute
	publicLimiterSweep = time.Minute
)

type publicBucket struct {
	tokens float64
	last   time.Time
}

type publicLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	perMin  float64
	burst   float64
	buckets map[string]*publicBucket
	swept   time.Time
	slots   chan struct{}
}

func newPublicLimiter(perMin, burst, inflight int) *publicLimiter {
	l := &publicLimiter{now: time.Now, perMin: float64(perMin), burst: float64(burst), buckets: map[string]*publicBucket{}}
	if inflight > 0 {
		l.slots = make(chan struct{}, inflight)
	}
	return l
}

// allow takes one token from ip's bucket.
func (l *publicLimiter) allow(ip string) bool {
	if l.perMin <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.swept) > publicLimiterSweep {
		for k, b := range l.buckets {
			if now.Sub(b.last) > publicLimiterIdle {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b := l.buckets[ip]
	if b == nil {
		b = &publicBucket{tokens: l.burst, last: now}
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

// httpClientIP is the caller as the reverse proxy reports it: the last
// X-Forwarded-For entry, which the proxy itself appended. The header is
// believed only from a loopback connection, the proxy on the same host:
// anyone reaching the port directly could otherwise name any address and
// get a fresh bucket each time. Otherwise, and without the header, the
// caller is the connection's own address.
func httpClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return host
	}
	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		parts := strings.Split(xff[len(xff)-1], ",")
		if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
			return ip
		}
	}
	return host
}

// limit wraps next: /healthz is never limited; everything else is
// rate-limited per caller, capped in flight and size-bounded.
func (l *publicLimiter) limit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if !l.allow(httpClientIP(r)) {
			w.Header().Set("Retry-After", "10")
			http.Error(w, "rate limited: too many requests from this address; retry shortly", http.StatusTooManyRequests)
			return
		}
		if l.slots != nil {
			select {
			case l.slots <- struct{}{}:
				defer func() { <-l.slots }()
			default:
				w.Header().Set("Retry-After", "5")
				http.Error(w, "busy: too many requests in flight; retry shortly", http.StatusServiceUnavailable)
				return
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, publicMaxBody)
		next.ServeHTTP(w, r)
	})
}
