package x402gateway

import (
	"io"
	"net"
	"net/http"
	"strings"
)

const maxUpstreamResponse = 32 << 20

// Headers an upstream must not be able to set on the gateway origin:
// a seller could otherwise register a service worker, plant cookies, or
// relax the console's own policy.
var stripUpstreamHeaders = []string{
	"Service-Worker-Allowed",
	"Set-Cookie",
	"Set-Cookie2",
	"Clear-Site-Data",
	"Content-Security-Policy",
	"Content-Security-Policy-Report-Only",
	"Link",
	"Refresh",
	"Report-To",
	"NEL",
	"Origin-Agent-Cluster",
	"Cross-Origin-Opener-Policy",
	"Cross-Origin-Embedder-Policy",
	"Cross-Origin-Resource-Policy",
	"Permissions-Policy",
	"Feature-Policy",
}

func stripDangerousHeaders(h http.Header) {
	for _, k := range stripUpstreamHeaders {
		h.Del(k)
	}
}

func enforceGatewayResponsePolicy(h http.Header) {
	stripDangerousHeaders(h)
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
}

type gatewayResponseWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *gatewayResponseWriter) WriteHeader(code int) {
	if !w.wrote {
		enforceGatewayResponsePolicy(w.Header())
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *gatewayResponseWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func isolateGateway(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&gatewayResponseWriter{ResponseWriter: w}, r)
	})
}

type cappedBody struct {
	io.ReadCloser
	left int64
}

func (c *cappedBody) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.ReadCloser.Read(p)
	c.left -= int64(n)
	return n, err
}

func hostOnly(hostport string) string {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		return strings.ToLower(hostport)
	}
	return strings.ToLower(host)
}

func (s *Server) isolateHosts(next http.Handler) http.Handler {
	if s.cfg.GatewayHost == "" || s.cfg.ConsoleHost == "" {
		return next
	}
	gw := strings.ToLower(s.cfg.GatewayHost)
	console := strings.ToLower(s.cfg.ConsoleHost)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := hostOnly(r.Host)
		path := r.URL.Path
		onGateway := strings.HasPrefix(path, "/g/") || path == "/x402/refund" || path == "/x402/refund/approve"
		publicCatalog := path == "/api/catalog" || path == "/openapi.json" || path == "/api/openapi.json" || path == "/mcp/catalog.json" || path == "/healthz" || path == "/api/config" || path == "/discovery/resources" || path == "/discovery/search"
		if onGateway {
			if host != gw {
				http.NotFound(w, r)
				return
			}
		} else if publicCatalog {
			if host != gw && host != console {
				http.NotFound(w, r)
				return
			}
		} else if host != console {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
