package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// pathHarness is the proxy as main wires it, in front of an upstream at
// /hello that records every request target it is sent. /help is free.
type pathHarness struct {
	t     *testing.T
	srv   *httptest.Server
	payTo string
	memo  string

	mu   sync.Mutex
	seen []string
}

func newPathHarness(t *testing.T) *pathHarness {
	h := &pathHarness{t: t, payTo: sdk.AccAddress("seller______________").String()}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.seen = append(h.seen, r.RequestURI)
		h.mu.Unlock()
		fmt.Fprint(w, "data")
	}))
	t.Cleanup(upstream.Close)
	target, _ := url.Parse(upstream.URL + "/hello")
	payer := sdk.AccAddress("buyer_______________").String()
	pw, err := paywall.New(paywall.Config{
		PayTo: h.payTo, Price: math.NewInt(5), Network: "n",
		Lookup: func(hash string) (*wallet.TransactionDetail, error) {
			return &wallet.TransactionDetail{Hash: hash, Memo: h.memo, Timestamp: time.Now().UTC().Format(time.RFC3339),
				Transfers: []wallet.Transfer{{From: payer, To: h.payTo, Amount: "5uaeth"}}}, nil
		},
	})
	require.NoError(t, err)
	proxy := newProxy(target)
	h.srv = httptest.NewServer(newHandler(proxy, pw.Middleware(withPayerHeaders(proxy)), []string{"/help"}, pw.ManifestHandler("Test", "d"), pw.WithdrawHandler(), nil, nil))
	t.Cleanup(h.srv.Close)
	return h
}

// raw sends one request with exactly this request target (an HTTP client
// would tidy some of them first) and returns the response.
func (h *pathHarness) raw(target string, headers map[string]string) *http.Response {
	h.t.Helper()
	conn, err := net.Dial("tcp", h.srv.Listener.Addr().String())
	require.NoError(h.t, err)
	defer conn.Close()
	req := "GET " + target + " HTTP/1.1\r\nHost: paywall.test\r\nConnection: close\r\n"
	for k, v := range headers {
		req += k + ": " + v + "\r\n"
	}
	_, err = conn.Write([]byte(req + "\r\n"))
	require.NoError(h.t, err)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(h.t, err)
	return resp
}

func (h *pathHarness) sent() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.seen...)
}

// A "." or ".." segment under a free prefix reached the upstream without
// payment: an upstream that resolves it serves a paid path for nothing.
func TestUpstreamPath_DotSegmentsUnderAFreePrefixAreRefused(t *testing.T) {
	for _, target := range []string{
		"/help/../report",
		"/help/../../address",
		"/help/%2e%2e/report",
		"/help/%2E%2E/report",
		"/help/.%2e/report",
		"/help/%252e%252e/report",
		"/help/%25252e%25252e/report",
		"/help/..%2freport",
		"/help/..%252freport",
		"/help%5c..%5creport",
		"/help/..%5creport",
		"/help/..;x/report",
		"/help/.../report",
		"/help/..%20/report",
		"/help/./report",
		"/help/..",
		"/help/%00/report",
	} {
		t.Run(target, func(t *testing.T) {
			h := newPathHarness(t)
			resp := h.raw(target, nil)
			require.Equal(t, http.StatusBadRequest, resp.StatusCode, "a dot segment under a free prefix must be refused, not served free")
			require.Empty(t, h.sent(), "the upstream must not be sent a path with a dot segment")
		})
	}
}

// Under the paid root the same segments are refused before a payment is
// asked for: no 402, no invoice for a path beside the upstream's own.
func TestUpstreamPath_DotSegmentsAreRefusedBeforePayment(t *testing.T) {
	for _, target := range []string{
		"/../address",
		"/%2e%2e/address",
		"/x/%252e%252e/%252e%252e/address",
		"/..%5caddress",
		"/a/..;/address",
	} {
		t.Run(target, func(t *testing.T) {
			h := newPathHarness(t)
			resp := h.raw(target, nil)
			require.Equal(t, http.StatusBadRequest, resp.StatusCode, "refused with 400 before any 402 is issued")
			require.Empty(t, resp.Header.Get(paywall.HeaderPaymentRequired))
			require.Empty(t, h.sent())
		})
	}
}

// A paid request for "/../address" was charged this paywall's price and
// sent to the upstream as "/hello/../address": the path beside the one
// --upstream names, at an upstream that resolves it.
func TestUpstreamPath_PaidRequestCannotLeaveTheUpstreamPath(t *testing.T) {
	h := newPathHarness(t)
	resp := h.raw("/../address", nil)
	if resp.StatusCode == http.StatusPaymentRequired {
		// The base: an invoice is issued for the path; pay it and present it.
		var pr paywall.PaymentRequired
		require.NoError(t, jsonDecode(resp.Body, &pr))
		invoice := pr.Accepts[0].Extra.Invoice
		h.memo = paywall.MemoFor(invoice)
		proof, _ := paywall.EncodeMemoPayment("n", invoice, "ABCD")
		resp = h.raw("/../address", map[string]string{paywall.HeaderPayment: proof})
	}
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "a path with a dot segment is refused, paid or not")
	require.Empty(t, h.sent(), "the upstream was sent a path outside --upstream's own")
}

// Paths without dot segments work as before, and the upstream is sent
// the path the paywall checked.
func TestUpstreamPath_OrdinaryPathsPass(t *testing.T) {
	h := newPathHarness(t)
	for target, want := range map[string]string{
		"/help":            "/hello/help",
		"/help/a.b":        "/hello/help/a.b",
		"/help/..hidden":   "/hello/help/..hidden",
		"/help/.well":      "/hello/help/.well",
		"/help/a%2Fb":      "/hello/help/a%2Fb", // an encoded slash inside a name stays encoded
		"/help/x?y=../../": "/hello/help/x?y=../../",
		"//help//x":        "/hello/help/x", // empty segments are dropped, then /help is free
	} {
		before := len(h.sent())
		resp := h.raw(target, nil)
		require.Equal(t, http.StatusOK, resp.StatusCode, target)
		sent := h.sent()
		require.Len(t, sent, before+1, target)
		require.Equal(t, want, sent[len(sent)-1], target)
	}
	// Paid paths still ask for payment, dots in names included.
	for _, target := range []string{"/", "/api", "/.well-known/x", "/v1.2/report"} {
		resp := h.raw(target, nil)
		require.Equal(t, http.StatusPaymentRequired, resp.StatusCode, target)
	}
}
