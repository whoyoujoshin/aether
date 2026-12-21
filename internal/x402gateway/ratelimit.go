package x402gateway

import (
	"sync"
	"time"
)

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
