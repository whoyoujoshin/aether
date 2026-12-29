package paywall

import (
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
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// limitedBodyUpstream stands in for cmd/notary's notarize and the
// arbiter's ruleRequest: both read at most 4096 bytes of the body
// (io.ReadAll(io.LimitReader(r.Body, 4096))), so they start their work as
// soon as 4096 bytes have arrived, whatever Content-Length promised. The
// work is the product (a hash queued and fsynced, then anchored and
// served free at /receipt), and only then do they wait before answering.
type limitedBodyUpstream struct {
	mu   sync.Mutex
	work []string
	srv  *httptest.Server
}

func newLimitedBodyUpstream(t *testing.T, wait time.Duration) *limitedBodyUpstream {
	u := &limitedBodyUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		u.mu.Lock()
		u.work = append(u.work, strings.TrimSpace(string(body)))
		u.mu.Unlock()
		select {
		case <-time.After(wait):
		case <-r.Context().Done():
		}
		_, _ = w.Write([]byte(`{"status":"done"}`))
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *limitedBodyUpstream) done() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.work)
}

// truncatedPost sends a POST whose Content-Length promises more than it
// sends: the first 4096 bytes (the JSON and padding) arrive, the rest
// never does, and the connection is closed after d.
func truncatedPost(t *testing.T, target, header, value, payload string, d time.Duration) {
	u, err := url.Parse(target)
	require.NoError(t, err)
	conn, err := net.Dial("tcp", u.Host)
	require.NoError(t, err)
	defer conn.Close()
	first := payload + strings.Repeat(" ", 4096-len(payload))
	_, err = fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: %s\r\n%s: %s\r\nContent-Type: application/json\r\nContent-Length: 8192\r\n\r\n%s", u.Host, header, value, first)
	require.NoError(t, err)
	time.Sleep(d)
}

// One AETH payment buys any number of notarizations: the buyer promises a
// longer body than it sends, the upstream (which reads only the first
// 4096 bytes) does its work, the buyer closes the connection, the proxy's
// copy of the request body fails, it answers 502, and the paywall
// releases the payment as "not served".
func TestRedteam_TruncatedBodyReleasesAPaymentTheUpstreamWorkedFor_Memo(t *testing.T) {
	up := newLimitedBodyUpstream(t, time.Second)
	ledger := &fakeLedger{txs: map[string]*wallet.TransactionDetail{}}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	p, err := New(Config{
		PayTo: seller(), Price: math.NewInt(500), Network: "aether-1",
		Lookup: ledger.lookup, Now: func() time.Time { return now },
	})
	require.NoError(t, err)
	srv := httptest.NewServer(p.Middleware(proxyTo(t, up.srv.URL)))
	t.Cleanup(srv.Close)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/", strings.NewReader("{}"))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	var pr PaymentRequired
	require.NoError(t, jsonBody(resp, &pr))
	inv := pr.Accepts[0].Extra.Invoice
	ledger.pay("PAID", MemoFor(inv), seller(), 500, now, 0)
	payment, _ := EncodeMemoPayment("aether-1", inv, "PAID")

	for _, hash := range []string{"aa", "bb", "cc"} {
		truncatedPost(t, srv.URL, HeaderPayment, payment, `{"hash":"`+hash+`"}`, 300*time.Millisecond)
		time.Sleep(200 * time.Millisecond) // let the paywall see the proxy's 502
	}
	require.LessOrEqual(t, up.done(), 1, "one payment of 500 uaeth had the upstream do its work %d times (%v)", up.done(), up.work)
}

// The same with USDC on Base: the authorization is verified, the upstream
// does its work, the truncated body makes the proxy answer 502, and a
// status of 400 or more is "not charged": nothing is ever settled.
func TestRedteam_TruncatedBodyGetsWorkWithoutSettlement_EVM(t *testing.T) {
	up := newLimitedBodyUpstream(t, time.Second)
	h := newEVMHarness(t, false, nil)
	srv := httptest.NewServer(h.pw.Middleware(proxyTo(t, up.srv.URL)))
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/", strings.NewReader("{}"))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	var pr x402.PaymentRequired
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentRequired), &pr))

	header := h.sign(t, pr.Accepts[0]) // one authorization
	for _, hash := range []string{"aa", "bb", "cc"} {
		truncatedPost(t, srv.URL, HeaderPaymentSignature, header, `{"hash":"`+hash+`"}`, 300*time.Millisecond)
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(1500 * time.Millisecond)
	h.fac.mu.Lock()
	settled := h.fac.settled
	h.fac.mu.Unlock()
	require.Equal(t, up.done(), settled, "the upstream did its work %d times; %d payments were settled", up.done(), settled)
}
