package x402gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/paywall"
)

const (
	headerPayer          = "X-Aether-Payer"
	headerPaymentTx      = "X-Aether-Payment-Tx"
	defaultMaxBody       = 1 << 20
	defaultTimeout       = 30 * time.Second
	defaultRate          = 60
	maxTimeout           = 120 * time.Second
	maxTimeoutMS         = 120_000
	maxRateLimit         = 600
	maxHeldBytes         = 256 << 20
	callPathMax          = 256
	callRetention        = 30 * 24 * time.Hour
	defaultMaxConcurrent = 64
	maxEndpointsAccount  = 25
	maxTitleLen          = 80
	maxDescriptionLen    = 500
	maxAuthValueLen      = 1024
	maxUpstreamURLLen    = 2048
	publicRatePerMin     = 60
	authRatePerMin       = 10
	facRatePerMin        = 30
	healthCacheTTL       = 5 * time.Second
)

type stripHopHeaders struct{ next http.RoundTripper }

func (s stripHopHeaders) RoundTrip(req *http.Request) (*http.Response, error) {
	r2 := req.Clone(req.Context())
	r2.Header.Del("X-Forwarded-For")
	r2.Header.Del("X-Forwarded-Host")
	r2.Header.Del("X-Forwarded-Proto")
	r2.Header.Del("X-Real-IP")
	r2.Header.Del("Forwarded")
	return s.next.RoundTrip(r2)
}

func (s *Server) proxyTo(ep Endpoint) http.Handler {
	target, err := url.Parse(ep.UpstreamURL)
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "invalid upstream", http.StatusBadGateway)
		})
	}
	timeout := time.Duration(ep.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	if timeout > maxTimeout {
		timeout = maxTimeout
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = stripHopHeaders{next: s.upstream}
	proxy.ModifyResponse = func(resp *http.Response) error {
		enforceGatewayResponsePolicy(resp.Header)
		if resp.ContentLength > maxUpstreamResponse {
			return io.ErrUnexpectedEOF
		}
		resp.Body = &cappedBody{ReadCloser: resp.Body, left: maxUpstreamResponse}
		return nil
	}
	original := proxy.Director
	proxy.Director = func(r *http.Request) {
		incoming := r.URL.Path
		original(r)
		// RawPath is cleared: the upstream is sent this path's own
		// encoding, never bytes left over from the buyer's request line.
		r.URL.Path, r.URL.RawPath = joinURLPath(target.Path, incoming), ""
		r.Host = target.Host
		r.Header.Del(paywall.HeaderPayment)
		r.Header.Del(paywall.HeaderPaymentSignature)
		r.Header.Del("X-Api-Key")
		r.Header.Del("X-Forwarded-For")
		r.Header.Del("X-Forwarded-Host")
		r.Header.Del("X-Forwarded-Proto")
		r.Header.Del("X-Real-IP")
		r.Header.Del("Forwarded")
		if ep.AuthHeader == "" || !strings.EqualFold(ep.AuthHeader, "Authorization") {
			r.Header.Del("Authorization")
		}
		if ep.AuthHeader != "" && ep.AuthValue != "" {
			r.Header.Set(ep.AuthHeader, ep.AuthValue)
		}
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// handleGateway has checked the path already; nothing reaches an
		// upstream past this check, whoever calls the proxy.
		if clean, ok := cleanRestPath(strings.TrimPrefix(r.URL.Path, "/")); !ok || clean != r.URL.Path {
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		proxy.ServeHTTP(w, r.WithContext(ctx))
	})
}

func stripClientPayment(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del(headerPayer)
		r.Header.Del(headerPaymentTx)
		next.ServeHTTP(w, r)
	})
}

func withPayerHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if payer, tx := paywall.Settlement(w.Header()); payer != "" || tx != "" {
			r.Header.Set(headerPayer, payer)
			r.Header.Set(headerPaymentTx, tx)
		}
		next.ServeHTTP(w, r)
	})
}

func limitBody(max int64, next http.Handler) http.Handler {
	if max <= 0 {
		max = defaultMaxBody
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > max {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, max)
		// A paid request's body is read whole before its payment is
		// looked at: a buyer that promises a longer body than it sends
		// has an upstream that works on a prefix do its work, then the
		// proxy's 502 for the cut-off body reads as "failed, not charged".
		if r.Body != http.NoBody && (r.Header.Get(paywall.HeaderPaymentSignature) != "" || r.Header.Get(paywall.HeaderPayment) != "") {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
					return
				}
				http.Error(w, "the request body did not arrive whole; nothing was charged", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			r.TransferEncoding = nil
		}
		next.ServeHTTP(w, r)
	})
}

func methodAllowed(ep Endpoint, method string) bool {
	if method == http.MethodHead {
		method = http.MethodGet
	}
	if len(ep.Methods) == 0 {
		return method == http.MethodGet || method == http.MethodPost
	}
	for _, m := range ep.Methods {
		if strings.EqualFold(m, method) {
			return true
		}
	}
	return false
}

// cleanRestPath checks the part of a gateway request's path that goes to
// the seller's upstream (already percent-decoded once by net/http) and
// returns it with a leading slash and no empty segments, or false for a
// path that could resolve outside the upstream path the seller configured.
// The rule is paywall.CleanUpstreamPath, which cmd/paywall applies too.
func cleanRestPath(rest string) (string, bool) {
	return paywall.CleanUpstreamPath(rest)
}

func joinURLPath(base, incoming string) string {
	if base == "" || base == "/" {
		if incoming == "" {
			return "/"
		}
		return incoming
	}
	if incoming == "" || incoming == "/" {
		return base
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(incoming, "/")
}

func copyLimited(dst io.Writer, src io.Reader, n int64) (int64, error) {
	return io.Copy(dst, io.LimitReader(src, n))
}
