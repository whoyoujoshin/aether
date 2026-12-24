package x402gateway

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const maxLimiterCallers = 100_000

// limiter is a per-key token bucket: rate tokens a minute, burst the same.
type limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	now     func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
	rate   float64 // tokens per second
	burst  float64
}

func newLimiter() *limiter {
	return &limiter{buckets: map[string]*bucket{}, now: time.Now}
}

func callerIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		if fwd := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]); fwd != "" {
			host = fwd
			ip = net.ParseIP(host)
		}
	}
	if ip != nil && ip.To4() == nil {
		masked := ip.Mask(net.CIDRMask(64, 128))
		if masked != nil {
			return masked.String() + "/64"
		}
	}
	if host == "" {
		return "unknown"
	}
	return host
}

func (l *limiter) Prune(maxAge time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := l.now().Add(-maxAge)
	for k, b := range l.buckets {
		if b.last.Before(cutoff) {
			delete(l.buckets, k)
		}
	}
}

func (l *limiter) Allow(key string, perMinute int) bool {
	if perMinute <= 0 {
		perMinute = 60
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[key]
	rate := float64(perMinute) / 60
	if b == nil {
		if len(l.buckets) >= maxLimiterCallers {
			cutoff := now.Add(-15 * time.Minute)
			for k, old := range l.buckets {
				if old.last.Before(cutoff) {
					delete(l.buckets, k)
				}
			}
		}
		if len(l.buckets) >= maxLimiterCallers {
			return false
		}
		b = &bucket{tokens: float64(perMinute), last: now, rate: rate, burst: float64(perMinute)}
		l.buckets[key] = b
	}
	elapsed := now.Sub(b.last).Seconds()
	b.tokens += elapsed * b.rate
	if b.tokens > b.burst {
		b.tokens = b.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// gate is a counting semaphore for in-flight requests.
type gate struct {
	ch chan struct{}
}

func newGate(n int) *gate {
	if n <= 0 {
		n = defaultMaxConcurrent
	}
	return &gate{ch: make(chan struct{}, n)}
}

func (g *gate) acquire() bool {
	if g == nil {
		return true
	}
	select {
	case g.ch <- struct{}{}:
		return true
	default:
		return false
	}
}

func (g *gate) release() {
	if g == nil {
		return
	}
	select {
	case <-g.ch:
	default:
	}
}
