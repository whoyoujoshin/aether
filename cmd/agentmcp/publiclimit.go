package main

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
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
	// publicMaxBuckets bounds the limiter's own table. Past it, new
	// callers share one bucket until idle ones are swept: limited
	// together rather than not at all.
	publicMaxBuckets = 20000
)

// publicOverflowKey is the bucket new callers share while the table is
// full.
const publicOverflowKey = "overflow"

// publicPerCallerInFlight is how many of the shared in-flight slots one
// caller may hold at once: a quarter, so no single caller shuts the
// others out.
func publicPerCallerInFlight(total int) int {
	return max(1, total/4)
}

// publicCallerKey is the limiter's key for a caller. An IPv6 caller is
// its /64: one subscriber or server holds a whole /64, and would
// otherwise have a fresh bucket for every address in it.
func publicCallerKey(ip string) string {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		if len(ip) > 64 {
			ip = ip[:64]
		}
		return ip
	}
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	p, _ := a.Prefix(64)
	return p.String()
}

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
	// held counts the in-flight slots each caller has, at most perCaller.
	held      map[string]int
	perCaller int
}

func newPublicLimiter(perMin, burst, inflight int) *publicLimiter {
	l := &publicLimiter{now: time.Now, perMin: float64(perMin), burst: float64(burst), buckets: map[string]*publicBucket{}, held: map[string]int{}}
	if inflight > 0 {
		l.slots = make(chan struct{}, inflight)
		l.perCaller = publicPerCallerInFlight(inflight)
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
	ip = publicCallerKey(ip)
	b := l.buckets[ip]
	if b == nil && len(l.buckets) >= publicMaxBuckets {
		ip = publicOverflowKey
		b = l.buckets[ip]
	}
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

// acquire takes an in-flight slot for caller, or says why not: busy
// (every slot is taken) or the caller already holds its share.
func (l *publicLimiter) acquire(caller string) (release func(), ok bool) {
	if l.slots == nil {
		return func() {}, true
	}
	l.mu.Lock()
	if l.held[caller] >= l.perCaller {
		l.mu.Unlock()
		return nil, false
	}
	l.held[caller]++
	l.mu.Unlock()
	drop := func() {
		l.mu.Lock()
		if l.held[caller]--; l.held[caller] <= 0 {
			delete(l.held, caller)
		}
		l.mu.Unlock()
	}
	select {
	case l.slots <- struct{}{}:
		return func() { <-l.slots; drop() }, true
	default:
		drop()
		return nil, false
	}
}

// limit wraps next: /healthz is never limited; everything else is
// rate-limited per caller, size-bounded and capped in flight. The body
// is read before a slot is taken, so a request that trickles in holds
// none (the server's ReadTimeout ends it), and a handler never sees
// more than publicMaxBody.
func (l *publicLimiter) limit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		caller := publicCallerKey(httpClientIP(r))
		if !l.allow(caller) {
			w.Header().Set("Retry-After", "10")
			http.Error(w, "rate limited: too many requests from this address; retry shortly", http.StatusTooManyRequests)
			return
		}
		if r.Body != nil && r.Body != http.NoBody {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, publicMaxBody))
			if err != nil {
				var tooBig *http.MaxBytesError
				if errors.As(err, &tooBig) {
					http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				} else {
					http.Error(w, "failed to read body", http.StatusBadRequest)
				}
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		release, ok := l.acquire(caller)
		if !ok {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "busy: too many requests in flight; retry shortly", http.StatusServiceUnavailable)
			return
		}
		defer release()
		next.ServeHTTP(w, r)
	})
}
