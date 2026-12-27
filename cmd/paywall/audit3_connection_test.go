package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// audit3Request sends one GET with exactly these header lines.
func audit3Request(t *testing.T, srv *httptest.Server, target string, headers ...string) *http.Response {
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

// GW-3 in cmd/paywall, wired as main wires it: the upstream is told who
// paid, with which transaction, and whose mandate was checked, in headers
// the paywall sets. httputil.ReverseProxy removes whatever the buyer's
// Connection header lists after they are set.
func TestAudit3_BuyerStripsPaywallHeadersWithConnection(t *testing.T) {
	var mu sync.Mutex
	var seen []http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		mu.Unlock()
		fmt.Fprint(w, "data")
	}))
	defer upstream.Close()
	take := func() []http.Header {
		mu.Lock()
		defer mu.Unlock()
		out := seen
		seen = nil
		return out
	}
	target, _ := url.Parse(upstream.URL)

	payTo := sdk.AccAddress("seller______________").String()
	payer := sdk.AccAddress("buyer_______________").String()
	memos := map[string]string{} // tx hash → memo
	pw, err := paywall.New(paywall.Config{
		PayTo: payTo, Price: math.NewInt(5), Network: "n",
		Lookup: func(hash string) (*wallet.TransactionDetail, error) {
			mu.Lock()
			defer mu.Unlock()
			return &wallet.TransactionDetail{Hash: hash, Memo: memos[hash], Timestamp: time.Now().UTC().Format(time.RFC3339),
				Transfers: []wallet.Transfer{{From: payer, To: payTo, Amount: "5uaeth"}}}, nil
		},
	})
	require.NoError(t, err)
	proxy := newProxy(target)
	// The mandate owner is set the way MandatePayerCheck sets it: on the
	// request, after the payment is checked and before the proxy.
	withOwner := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set(paywall.HeaderMandateOwner, "aether1owner")
			next.ServeHTTP(w, r)
		})
	}
	srv := httptest.NewServer(newHandler(proxy, pw.Middleware(withOwner(withPayerHeaders(proxy))), []string{"/health"}, pw.ManifestHandler("Test", "d"), pw.WithdrawHandler(), nil, nil))
	defer srv.Close()

	n := 0
	paid := func() (line, hash string) {
		n++
		hash = fmt.Sprintf("AB%02X", n)
		resp, err := http.Get(srv.URL + "/api")
		require.NoError(t, err)
		var pr paywall.PaymentRequired
		require.NoError(t, jsonDecode(resp.Body, &pr))
		mu.Lock()
		memos[hash] = pr.Accepts[0].Extra.Memo
		mu.Unlock()
		proof, _ := paywall.EncodeMemoPayment("n", pr.Accepts[0].Extra.Invoice, hash)
		return paywall.HeaderPayment + ": " + proof, hash
	}

	cases := map[string][]string{
		"the payer":                 {"Connection: X-Aether-Payer"},
		"the payment":               {"Connection: X-Aether-Payment-Tx"},
		"the mandate owner":         {"Connection: X-Aether-Mandate-Owner"},
		"all three in a list":       {"Connection: X-Aether-Payer, X-Aether-Payment-Tx,X-Aether-Mandate-Owner"},
		"lower case":                {"connection: x-aether-payer, x-aether-payment-tx, x-aether-mandate-owner"},
		"padded":                    {"Connection:  X-Aether-Payer ,\t X-Aether-Mandate-Owner  "},
		"after close":               {"Connection: close, X-Aether-Payer, X-Aether-Mandate-Owner"},
		"two Connection headers":    {"Connection: keep-alive", "Connection: X-Aether-Payer", "Connection: X-Aether-Mandate-Owner"},
		"beside Upgrade":            {"Connection: Upgrade, X-Aether-Payer, X-Aether-Mandate-Owner", "Upgrade: websocket"},
		"Proxy-Connection":          {"Proxy-Connection: X-Aether-Payer, X-Aether-Mandate-Owner"},
		"Keep-Alive naming headers": {"Keep-Alive: X-Aether-Payer", "Connection: Keep-Alive"},
		"claimed values as well":    {"X-Aether-Payer: liar", "X-Aether-Payment-Tx: liar", "X-Aether-Mandate-Owner: liar", "Connection: X-Aether-Payer, X-Aether-Payment-Tx, X-Aether-Mandate-Owner"},
	}
	for name, lines := range cases {
		t.Run(name, func(t *testing.T) {
			proof, hash := paid()
			resp := audit3Request(t, srv, "/api", append([]string{proof}, lines...)...)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			got := take()
			require.Len(t, got, 1)
			require.Equal(t, payer, got[0].Get(headerPayer), "the buyer removed or replaced X-Aether-Payer")
			require.Equal(t, hash, got[0].Get(headerPaymentTx), "the buyer removed or replaced X-Aether-Payment-Tx")
			require.Equal(t, "aether1owner", got[0].Get(paywall.HeaderMandateOwner), "the buyer removed or replaced the mandate owner")
			require.Empty(t, got[0].Get(paywall.HeaderPayment), "the proof isn't forwarded")
			require.NotEmpty(t, resp.Header.Get(paywall.HeaderPaymentResponse), "the response keeps its settlement header")
		})
	}

	// What the buyer lists is still hop-by-hop: it stays behind.
	t.Run("the buyer's own listed header stays behind", func(t *testing.T) {
		proof, _ := paid()
		resp := audit3Request(t, srv, "/api", proof, "X-Buyer-Hop: 1", "X-Buyer-Kept: 2", "Connection: X-Buyer-Hop")
		require.Equal(t, http.StatusOK, resp.StatusCode)
		got := take()
		require.Len(t, got, 1)
		require.Empty(t, got[0].Get("X-Buyer-Hop"))
		require.Equal(t, "2", got[0].Get("X-Buyer-Kept"))
		require.Empty(t, got[0].Get("Connection"))
	})

	// A protocol upgrade is asked with Connection: Upgrade, and still is;
	// nothing else rides on it.
	t.Run("an upgrade request still names its upgrade", func(t *testing.T) {
		resp := audit3Request(t, srv, "/health", "Connection: keep-alive, Upgrade, X-Buyer-Hop", "Upgrade: websocket", "X-Buyer-Hop: 1")
		require.Equal(t, http.StatusOK, resp.StatusCode)
		got := take()
		require.Len(t, got, 1)
		require.Equal(t, "websocket", got[0].Get("Upgrade"))
		require.Equal(t, "Upgrade", got[0].Get("Connection"))
		require.Empty(t, got[0].Get("X-Buyer-Hop"))
	})
	t.Run("an Upgrade header nobody asked to honour is dropped", func(t *testing.T) {
		resp := audit3Request(t, srv, "/health", "Upgrade: websocket")
		require.Equal(t, http.StatusOK, resp.StatusCode)
		got := take()
		require.Len(t, got, 1)
		require.Empty(t, got[0].Get("Upgrade"))
	})

	// A listed payment header is no payment.
	t.Run("a listed payment header is no payment", func(t *testing.T) {
		proof, _ := paid()
		resp := audit3Request(t, srv, "/api", proof, "Connection: X-Payment")
		require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
		require.Empty(t, take())
	})
}
