package conformance

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultTimeout = 20 * time.Second
	maxBody        = 1 << 20
	maxHeader      = 64 << 10
)

// Client is the HTTP client conformance checks use. Redirects are not
// followed: a 402 must be observed as a 402.
func Client(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func get(client *http.Client, rawURL string, hdr http.Header) (*http.Response, []byte, error) {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, err
	}
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return resp, nil, err
	}
	if len(body) > maxBody {
		return resp, nil, fmt.Errorf("response body larger than %d bytes", maxBody)
	}
	return resp, body, nil
}

func postJSON(client *http.Client, rawURL string, body []byte) (*http.Response, []byte, error) {
	req, err := http.NewRequest(http.MethodPost, rawURL, strings.NewReader(string(body)))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return resp, nil, err
	}
	if len(out) > maxBody {
		return resp, nil, fmt.Errorf("response body larger than %d bytes", maxBody)
	}
	return resp, out, nil
}

// IsLoopback reports whether rawURL's host is localhost or a loopback IP.
func IsLoopback(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// AllowTarget refuses a non-loopback URL unless live is set. Self-test
// never calls this: it stays in-process.
func AllowTarget(rawURL string, live bool) error {
	if rawURL == "" {
		return fmt.Errorf("missing URL")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("URL %q is not an absolute http(s) URL", rawURL)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("URL %q: scheme must be http or https", rawURL)
	}
	if IsLoopback(rawURL) || live {
		return nil
	}
	return fmt.Errorf("%s is not loopback: pass --live to check a remote host (read-only unless --broadcast is also set)", rawURL)
}

func joinURL(base, path string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(strings.TrimRight(u.Path, "/"), path) {
		return u.String(), nil
	}
	rel, err := url.Parse(path)
	if err != nil {
		return "", err
	}
	return u.ResolveReference(rel).String(), nil
}
