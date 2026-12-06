package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPublicLimiterPerCaller(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newPublicLimiter(60, 3, 0)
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

func TestPublicLimiterOff(t *testing.T) {
	l := newPublicLimiter(0, 0, 0)
	for i := 0; i < 1000; i++ {
		require.True(t, l.allow("x"))
	}
}

func TestPublicLimitHandler(t *testing.T) {
	l := newPublicLimiter(60, 1, 0)
	h := l.limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := r.Body.Read(make([]byte, 1<<20))
		if err != nil && err.Error() != "EOF" {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	do := func(path, xff string, body string) int {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:40000" // the proxy, on the same host
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	require.Equal(t, 200, do("/mcp", "9.9.9.9", "{}"))
	require.Equal(t, 429, do("/mcp", "9.9.9.9", "{}"))
	require.Equal(t, 200, do("/mcp", "8.8.8.8", "{}"))
	require.Equal(t, 200, do("/healthz", "9.9.9.9", ""), "healthz is never limited")
	// A spoofed leading entry doesn't dodge the limit: the proxy's is last.
	require.Equal(t, 429, do("/mcp", "1.2.3.4, 9.9.9.9", "{}"))
	require.Equal(t, 413, do("/mcp", "7.7.7.7", strings.Repeat("a", publicMaxBody+10)))
}

func TestPublicLimiterInFlight(t *testing.T) {
	l := newPublicLimiter(0, 0, 1)
	release := make(chan struct{})
	entered := make(chan struct{})
	h := l.limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
	}))
	go h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/mcp", nil))
	<-entered
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/mcp", nil))
	require.Equal(t, 503, w.Code)
	close(release)
}

// X-Forwarded-For is believed only from the proxy on loopback: a caller
// reaching the port directly can't name a fresh address per request.
func TestHTTPClientIP_TrustsForwardedOnlyFromLoopback(t *testing.T) {
	r := httptest.NewRequest("POST", "/mcp", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("X-Forwarded-For", "1.2.3.4, 9.9.9.9")
	require.Equal(t, "9.9.9.9", httpClientIP(r))

	r.RemoteAddr = "[::1]:40000"
	require.Equal(t, "9.9.9.9", httpClientIP(r))

	r.RemoteAddr = "203.0.113.7:5555"
	require.Equal(t, "203.0.113.7", httpClientIP(r), "a direct caller is keyed by its own address")

	r = httptest.NewRequest("POST", "/mcp", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	require.Equal(t, "127.0.0.1", httpClientIP(r), "no header: the connection")
}
