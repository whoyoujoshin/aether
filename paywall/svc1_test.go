package paywall

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// sideEffectUpstream stands in for the notary (cmd/notary's notarize) or
// the arbiter: it does its work as soon as the request arrives (the notary
// fsyncs the hash, which is then anchored and served free at /receipt),
// and only then waits before answering.
type sideEffectUpstream struct {
	mu   sync.Mutex
	work []string // one entry per piece of work done
	srv  *httptest.Server
}

func newSideEffectUpstream(t *testing.T, wait time.Duration) *sideEffectUpstream {
	u := &sideEffectUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.work = append(u.work, r.URL.Query().Get("hash"))
		u.mu.Unlock()
		select { // cmd/notary's wait(): for the anchor, the timer, or the client going away
		case <-time.After(wait):
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status":"pending"}`))
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *sideEffectUpstream) done() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.work)
}

// proxyTo is cmd/paywall's newProxy.
func proxyTo(t *testing.T, target string) http.Handler {
	u, err := url.Parse(target)
	require.NoError(t, err)
	return httputil.NewSingleHostReverseProxy(u)
}

// abandoned sends req and hangs up after d, as a buyer who doesn't wait
// for the answer.
func abandoned(t *testing.T, req *http.Request, d time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err == nil { // answered at once (a refusal): nothing to abandon
		resp.Body.Close()
	}
}

// One AETH payment (memo scheme; the exact scheme releases the same way)
// buys any number of notarizations: the buyer hangs up while the upstream
// waits, the proxy answers 502 to nobody, and the paywall releases the
// payment for another request.
func TestSVC1_OnePaymentBuysManySideEffects_Memo(t *testing.T) {
	up := newSideEffectUpstream(t, time.Second)
	ledger := &fakeLedger{txs: map[string]*wallet.TransactionDetail{}}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	p, err := New(Config{
		PayTo: seller(), Price: math.NewInt(500), Network: "aether-1",
		Lookup: ledger.lookup, Now: func() time.Time { return now },
	})
	require.NoError(t, err)
	srv := httptest.NewServer(p.Middleware(proxyTo(t, up.srv.URL)))
	t.Cleanup(srv.Close)

	// One invoice, paid once.
	resp, err := http.Get(srv.URL + "/")
	require.NoError(t, err)
	var pr PaymentRequired
	require.NoError(t, jsonBody(resp, &pr))
	inv := pr.Accepts[0].Extra.Invoice
	ledger.pay("PAID", MemoFor(inv), seller(), 500, now, 0)
	payment, _ := EncodeMemoPayment("aether-1", inv, "PAID")

	for _, hash := range []string{"aa", "bb", "cc"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/?hash="+hash, nil)
		req.Header.Set(HeaderPayment, payment)
		abandoned(t, req, 300*time.Millisecond)
		time.Sleep(200 * time.Millisecond) // let the paywall see the proxy's 502
	}
	require.LessOrEqual(t, up.done(), 1, "one payment of 500 uaeth had the upstream do its work %d times (%v)", up.done(), up.work)
}

// The same with USDC on Base: the buyer's authorization is verified, the
// upstream does its work, the buyer hangs up, and nothing is ever settled.
func TestSVC1_SideEffectWithoutSettlement_EVM(t *testing.T) {
	up := newSideEffectUpstream(t, time.Second)
	h := newEVMHarness(t, false, nil)
	srv := httptest.NewServer(h.pw.Middleware(proxyTo(t, up.srv.URL)))
	t.Cleanup(srv.Close)
	offer := func() x402.PaymentRequirements {
		resp, err := http.Get(srv.URL + "/")
		require.NoError(t, err)
		resp.Body.Close()
		var pr x402.PaymentRequired
		require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentRequired), &pr))
		return pr.Accepts[0]
	}()

	header := h.sign(t, offer) // one authorization
	for _, hash := range []string{"aa", "bb", "cc"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/?hash="+hash, nil)
		req.Header.Set(HeaderPaymentSignature, header)
		abandoned(t, req, 300*time.Millisecond)
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(1500 * time.Millisecond) // past the upstream's wait: anything served is settled by now
	require.NotZero(t, up.done())
	h.fac.mu.Lock()
	settled := h.fac.settled
	h.fac.mu.Unlock()
	require.Equal(t, up.done(), settled, "the upstream did its work %d times; %d payments were settled", up.done(), settled)
}

func jsonBody(resp *http.Response, v any) error {
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(v)
}
