package x402gateway

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

// audit3Upstream is a seller's host: /v1/echo is what the seller put
// behind the gateway, everything else on it is not for sale. It records
// the request line's path exactly as the gateway sent it, and whether the
// seller's credential came with it.
type audit3Upstream struct {
	srv  *httptest.Server
	mu   sync.Mutex
	seen []audit3Hit
}

type audit3Hit struct {
	raw    string // the request target as sent
	header http.Header
}

func newAudit3Upstream(t *testing.T) *audit3Upstream {
	u := &audit3Upstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.seen = append(u.seen, audit3Hit{raw: r.RequestURI, header: r.Header.Clone()})
		u.mu.Unlock()
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *audit3Upstream) take() []audit3Hit {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := u.seen
	u.seen = nil
	return out
}

// audit3Resolve is where a lenient origin would land for a request
// target: percent-decoded as often as it still changes, backslashes as
// slashes, ";params" dropped, dot segments resolved.
func audit3Resolve(raw string) string {
	p, _, _ := strings.Cut(raw, "?")
	for i := 0; i < 4; i++ {
		d, err := url.PathUnescape(p)
		if err != nil || d == p {
			break
		}
		p = d
	}
	p = strings.ReplaceAll(p, `\`, "/")
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i], _, _ = strings.Cut(s, ";")
	}
	return path.Clean("/" + strings.Join(segs, "/"))
}

// audit3Raw sends one request with exactly this request target and these
// header lines, and returns the response.
func audit3Raw(t *testing.T, srv *httptest.Server, target string, headers ...string) *http.Response {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\nHost: %s\r\n", target, srv.Listener.Addr().String())
	for _, h := range headers {
		b.WriteString(h + "\r\n")
	}
	b.WriteString("\r\n")
	_, err = io.WriteString(conn, b.String())
	require.NoError(t, err)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	resp.Body = io.NopCloser(strings.NewReader(string(body)))
	return resp
}

var audit3PayID int

// audit3Paid is a PAYMENT-SIGNATURE line the dry-run gateway accepts once.
func audit3Paid(t *testing.T, h *harness) string {
	t.Helper()
	audit3PayID++
	sig, err := SandboxHeader(fmt.Sprintf("audit3-path-%d", audit3PayID), h.payTo, RailAETH, x402.PaymentRequirements{Scheme: "exact"})
	require.NoError(t, err)
	return paywall.HeaderPaymentSignature + ": " + sig
}

func (h *harness) audit3Endpoint(slug, upstream string) {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: slug, Title: slug, UpstreamURL: upstream, PayToAETH: h.payTo, PriceUAETH: 10,
		Methods: []string{"GET"}, AuthHeader: "X-Upstream-Auth", AuthValue: "secret-token", RateLimit: 600,
	})
	resp.Body.Close()
	require.Equal(h.t, http.StatusCreated, resp.StatusCode)
}

// GW-2: for the price of one call a buyer reaches any path on the
// seller's upstream host, with the seller's credential attached. Every
// spelling of a dot segment in the rest of the path must be refused, and
// the upstream must never be sent a path that resolves outside the
// prefix the seller configured.
func TestAudit3_BuyerEscapesTheUpstreamPathPrefix(t *testing.T) {
	h := newHarness(t)
	up := newAudit3Upstream(t)
	h.audit3Endpoint("echo", up.srv.URL+"/v1/echo")

	escapes := []string{
		`..%2f..%2fadmin/keys`, // the report's
		`%2e%2e/%2e%2e/admin/keys`,
		`%2E%2e/%2e%2E/admin/keys`,
		`.%2e/.%2E/admin`,
		`%2e./%2E./admin`,
		`%2e%2e%2f%2e%2e%2fadmin`,
		`x/%2e%2e/%2e%2e/%2e%2e/admin`,
		`x%2f..%2f..%2f..%2fadmin`,
		`%2f..%2f..%2fadmin`,
		`%2f%2e%2e%2f%2e%2e%2fadmin`,
		`..%5c..%5cadmin`,
		`..%5C..%5Cadmin%5ckeys`,
		`%2e%2e%5c%2e%2e%5cadmin`,
		`..\..\admin`,
		`x\..\..\..\admin`,
		`%252e%252e/%252e%252e/admin`,
		`%252e%252e%252f%252e%252e%252fadmin`,
		`%25252e%25252e/%25252e%25252e/admin`,
		`..%252f..%252fadmin`,
		`..%255c..%255cadmin`,
		`..;/..;/admin`,
		`..;x=1/..;y/admin`,
		`%2e%2e;/%2e%2e;/admin`,
		`..%3b/..%3b/admin`,
		`%2e%2e`,
		`%2e%2e/`,
		`x/%2e%2e/%2e%2e`,
		`x/y/..%2f..%2f..`,
		`x/%2e%2e/%2e%2e/`,
		`%2e%2e/echo-private`,
		`%2e%2e%20/%2e%2e%20/admin`, // Windows drops a name's trailing spaces and dots
		`%2e%2e./%2e%2e./admin`,
		`%2e%2e%00/admin`,    // a NUL ends the segment for some origins
		`%c0%ae%c0%ae/admin`, // overlong "."
		`../../admin`,        // sent as written: the mux may redirect it instead
		`x/../../admin`,      // "
		`x/../..`,            // "
	}
	for _, rest := range escapes {
		t.Run(rest, func(t *testing.T) {
			resp := audit3Raw(t, h.srv, "/g/echo/"+rest, audit3Paid(t, h), "Connection: close")
			for _, hit := range up.take() {
				at := audit3Resolve(hit.raw)
				require.Truef(t, at == "/v1/echo" || strings.HasPrefix(at, "/v1/echo/"),
					"the upstream was sent %q, which resolves to %q, outside /v1/echo, with X-Upstream-Auth %q (the gateway answered %d)",
					hit.raw, at, hit.header.Get("X-Upstream-Auth"), resp.StatusCode)
				t.Fatalf("a path with a dot segment went upstream as %q (the gateway answered %d)", hit.raw, resp.StatusCode)
			}
			if resp.StatusCode != http.StatusBadRequest {
				// Only the mux's own clean-path redirect is another acceptable answer.
				require.Truef(t, resp.StatusCode >= 300 && resp.StatusCode < 400, "answered %d", resp.StatusCode)
				require.False(t, strings.Contains(rest, "%"), "an encoded dot segment answered %d, not 400", resp.StatusCode)
			}
		})
	}

	// A dot segment that is only ever one segment's dots is a traversal;
	// dots inside a name are not, and those paths still go through, under
	// the prefix.
	served := map[string]string{
		`city`:               "/v1/echo/city",
		`a.b/c..d/x...`:      "/v1/echo/a.b/c..d/x...",
		`.well-known/x.json`: "/v1/echo/.well-known/x.json",
		`..hidden/file..`:    "/v1/echo/..hidden/file..",
		`a%20b/c`:            "/v1/echo/a%20b/c",
		`a;v=1/b`:            "/v1/echo/a;v=1/b",
		``:                   "/v1/echo",
	}
	for rest, want := range served {
		t.Run("served "+rest, func(t *testing.T) {
			resp := audit3Raw(t, h.srv, "/g/echo/"+rest, audit3Paid(t, h), "Connection: close")
			require.Equal(t, http.StatusOK, resp.StatusCode)
			hits := up.take()
			require.Len(t, hits, 1)
			require.Equal(t, want, hits[0].raw)
			require.Equal(t, "secret-token", hits[0].header.Get("X-Upstream-Auth"))
		})
	}
}

// Empty segments don't leave the prefix, but with no prefix at all a
// leading "//host" is a network-path reference to some origins: the
// upstream is sent single slashes.
func TestAudit3_EmptySegmentsAreCollapsed(t *testing.T) {
	h := newHarness(t)
	up := newAudit3Upstream(t)
	h.audit3Endpoint("bare", up.srv.URL)
	h.audit3Endpoint("echo", up.srv.URL+"/v1/echo")
	for target, want := range map[string]string{
		"/g/bare/%2f%2fevil.example/x":  "/evil.example/x",
		"/g/bare/%2fevil.example/x":     "/evil.example/x",
		"/g/bare/%5c%5cevil.example/x":  "/%5C%5Cevil.example/x",
		"/g/echo/a%2f%2fb":              "/v1/echo/a/b",
		"/g/echo/%2f%2f%2fa%2f%2f%2fb/": "/v1/echo/a/b/",
		"/g/echo/%2f%2fevil.example/x":  "/v1/echo/evil.example/x",
	} {
		t.Run(target, func(t *testing.T) {
			resp := audit3Raw(t, h.srv, target, audit3Paid(t, h), "Connection: close")
			require.Equal(t, http.StatusOK, resp.StatusCode)
			hits := up.take()
			require.Len(t, hits, 1)
			require.Equal(t, want, hits[0].raw)
		})
	}
}

// The path check itself, spelling by spelling.
func TestAudit3_RestPathCheck(t *testing.T) {
	for _, bad := range []string{
		"..", ".", "../x", "x/..", "x/../y", "x/./y", "./x", "x/.",
		`..\x`, `x\..`, `x\..\y`, `x/..\y`, `.\x`,
		"%2e%2e/x", "%2E%2E", "x/%2e", "%2e%2e%2fx", "..%2fx", "x%5c..", "%252e%252e", "..%252fx",
		"..;/x", "..;a=b/x", ".;/x", "x/..;", "%2e%2e;/x",
		"x/\x00/..", "..\x00", "...", ".. ", ". .", "x/.../y", "x/.. /y", "%2e%2e%20", "x\ty",
		"%25252525252525252525252e", // nested deeper than the check decodes
		"\xc0\xae\xc0\xae/x", "x/\xff",
	} {
		_, ok := cleanRestPath(bad)
		require.Falsef(t, ok, "%q was let through", bad)
	}
	for in, want := range map[string]string{
		"": "/", "/": "/", "x": "/x", "x/": "/x/", "//x//y//": "/x/y/", "a.b/..c/d..": "/a.b/..c/d..",
		"x...": "/x...", "x;y=1/z": "/x;y=1/z", "100%": "/100%", "%zz": "/%zz",
	} {
		got, ok := cleanRestPath(in)
		require.Truef(t, ok, "%q was refused", in)
		require.Equal(t, want, got, in)
	}
}
