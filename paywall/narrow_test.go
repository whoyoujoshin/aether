package paywall

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

// narrowRig is a paywall in front of an upstream the test steers, with a
// buyer that has a key: what the answer-promise and retrieval tests need.
type narrowRig struct {
	t      *testing.T
	ledger *fakeLedger
	payee  agentKey
	buyer  agentKey
	now    time.Time
	pw     *Paywall
	srv    *httptest.Server
	status int
	answer string
	served int
	n      int
}

func newNarrowRig(t *testing.T, change func(*Config)) *narrowRig {
	h := &narrowRig{t: t, ledger: &fakeLedger{txs: map[string]*wallet.TransactionDetail{}}, payee: newAgentKey(t), buyer: newAgentKey(t),
		now: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC), status: 200}
	h.answer = h.fresh()
	cfg := Config{
		PayTo: h.payee.address, Price: math.NewInt(10_000), Network: "aether-testnet-1",
		Lookup: h.ledger.lookup, Now: func() time.Time { return h.now },
		Receipts: &ReceiptConfig{Sign: h.payee.sign},
	}
	if change != nil {
		change(&cfg)
	}
	var err error
	h.pw, err = New(cfg)
	require.NoError(t, err)
	mux := http.NewServeMux()
	if ph := h.pw.PaidHandler(); ph != nil {
		mux.Handle(PaidPathPrefix, ph)
	}
	mux.Handle("/", h.pw.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		h.served++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(h.status)
		fmt.Fprint(w, h.answer)
	})))
	h.srv = httptest.NewServer(mux)
	t.Cleanup(h.srv.Close)
	return h
}

// fresh is an answer dated now; aged one dated d ago.
func (h *narrowRig) fresh() string { return h.aged(0) }
func (h *narrowRig) aged(d time.Duration) string {
	return fmt.Sprintf(`{"price":"1.25","asOf":%q}`, h.now.Add(-d).Format(time.RFC3339))
}

func (h *narrowRig) get(path string, hdr map[string]string) (*http.Response, []byte) {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodGet, h.srv.URL+path, nil)
	require.NoError(h.t, err)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(h.t, err)
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, b
}

func (h *narrowRig) offer(path string) *PaymentRequired {
	h.t.Helper()
	res, raw := h.get(path, nil)
	require.Equal(h.t, http.StatusPaymentRequired, res.StatusCode, string(raw))
	var pr PaymentRequired
	require.NoError(h.t, json.Unmarshal(raw, &pr))
	return &pr
}

// pay makes the buyer's payment for the 402's memo offer and returns
// the X-PAYMENT proof and the transaction hash.
func (h *narrowRig) pay(pr *PaymentRequired) (string, string) {
	h.t.Helper()
	inv := pr.Accepts[0].Extra.Invoice
	h.n++
	hash := fmt.Sprintf("TX%d", h.n)
	h.ledger.mu.Lock()
	h.ledger.txs[hash] = &wallet.TransactionDetail{Hash: hash, Memo: MemoFor(inv), Transfers: []wallet.Transfer{{From: h.buyer.address, To: h.payee.address, Amount: "10000uaeth"}}}
	h.ledger.mu.Unlock()
	return proof(inv, hash), hash
}

func (h *narrowRig) buy(path string) (*http.Response, []byte, string) {
	h.t.Helper()
	p, hash := h.pay(h.offer(path))
	res, body := h.get(path, map[string]string{HeaderPayment: p})
	return res, body, hash
}

func quotePromise() *AnswerPromise {
	return &AnswerPromise{NonEmpty: true, Fields: []string{"price"}, Freshness: &AnswerFreshness{Field: "asOf", MaxAgeSeconds: 60}}
}
