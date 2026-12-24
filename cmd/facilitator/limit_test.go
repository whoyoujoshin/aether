package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRateLimiterPerCaller(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newRateLimiter(60, 3, parseTrusted("127.0.0.1,::1"))
	l.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		require.True(t, l.allow("1.1.1.1"))
	}
	require.False(t, l.allow("1.1.1.1"), "burst spent")
	require.True(t, l.allow("2.2.2.2"), "another caller has its own bucket")
	now = now.Add(2 * time.Second) // 60/min = 1 a second
	require.True(t, l.allow("1.1.1.1"))
	require.True(t, l.allow("1.1.1.1"))
	require.False(t, l.allow("1.1.1.1"))
}

func TestRateLimiterOff(t *testing.T) {
	l := newRateLimiter(0, 0, nil)
	for i := 0; i < 1000; i++ {
		require.True(t, l.allow("x"))
	}
	h := limitRate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), l)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/verify", nil))
	require.Equal(t, 200, rec.Code)
}

func TestRateLimitHandler(t *testing.T) {
	l := newRateLimiter(60, 1, parseTrusted("127.0.0.1,::1"))
	h := limitRate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), l)
	do := func(path, remote, xff string) (int, map[string]any, string) {
		r := httptest.NewRequest("POST", path, strings.NewReader("{}"))
		if path == "/healthz" {
			r = httptest.NewRequest("GET", path, nil)
		}
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out map[string]any
		if w.Body.Len() > 0 && strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			_ = json.Unmarshal(w.Body.Bytes(), &out)
		}
		return w.Code, out, w.Header().Get("Retry-After")
	}
	code, _, _ := do("/verify", "127.0.0.1:40000", "9.9.9.9")
	require.Equal(t, 200, code)
	code, out, retry := do("/settle", "127.0.0.1:40000", "9.9.9.9")
	require.Equal(t, 429, code)
	require.Equal(t, "rate limited", out["error"])
	require.Equal(t, "10", retry)
	code, _, _ = do("/verify", "127.0.0.1:40000", "8.8.8.8")
	require.Equal(t, 200, code)
	code, _, _ = do("/healthz", "127.0.0.1:40000", "9.9.9.9")
	require.Equal(t, 200, code, "healthz is never limited")
	// A spoofed leading entry doesn't dodge the limit: the proxy's is last.
	code, _, _ = do("/verify", "127.0.0.1:40000", "1.2.3.4, 9.9.9.9")
	require.Equal(t, 429, code)
}

func TestRateLimitKey_IPv6Slash64(t *testing.T) {
	require.Equal(t, rateLimitKey("2001:db8:1:2::1"), rateLimitKey("2001:db8:1:2:ffff::9"))
	require.NotEqual(t, rateLimitKey("2001:db8:1:2::1"), rateLimitKey("2001:db8:1:3::1"))
	require.Equal(t, "1.2.3.4", rateLimitKey("1.2.3.4"))

	l := newRateLimiter(60, 1, nil)
	require.True(t, l.allow("2001:db8:1:2::1"))
	require.False(t, l.allow("2001:db8:1:2::abcd"), "another address in the same /64 shares the bucket")
	require.True(t, l.allow("2001:db8:1:3::1"), "a different /64 has its own bucket")
	require.True(t, l.allow("9.9.9.9"))
	require.False(t, l.allow("9.9.9.9"))
	require.True(t, l.allow("8.8.8.8"), "IPv4 stays per address")
}

func TestRateLimiterCapsTrackedCallers(t *testing.T) {
	l := newRateLimiter(60, 1, nil)
	l.maxCallers = 2
	require.True(t, l.allow("1.1.1.1"))
	require.True(t, l.allow("2.2.2.2"))
	require.False(t, l.allow("3.3.3.3"), "a new caller is refused once the table is full")
	require.False(t, l.allow("1.1.1.1"), "an existing caller still hits its own limit")
}

func TestClientIP_TrustsForwardedOnlyFromTrustedProxy(t *testing.T) {
	trusted := parseTrusted("127.0.0.1,::1")
	r := httptest.NewRequest("POST", "/verify", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("X-Forwarded-For", "1.2.3.4, 9.9.9.9")
	require.Equal(t, "9.9.9.9", clientIP(r, trusted))

	r.RemoteAddr = "[::1]:40000"
	require.Equal(t, "9.9.9.9", clientIP(r, trusted))

	r.RemoteAddr = "203.0.113.7:5555"
	require.Equal(t, "203.0.113.7", clientIP(r, trusted), "a direct caller is keyed by its own address")

	r = httptest.NewRequest("POST", "/verify", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	require.Equal(t, "127.0.0.1", clientIP(r, trusted), "no header: the connection")
}
