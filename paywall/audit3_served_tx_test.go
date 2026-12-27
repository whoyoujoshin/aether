package paywall

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"cosmossdk.io/math"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// a3Settler settles whatever it is shown, as a settler that doesn't share
// the other paywalls' claims does while a payment is still in the
// mempool ("already known" is its own broadcast, for all it can tell).
type a3Settler struct {
	mu    sync.Mutex
	calls int
}

func (s *a3Settler) Settle(_ context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) x402.SettleResponse {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	return x402.SettleResponse{Success: true, Payer: buyer(), Transaction: exactTxHash(p), Network: req.Network, Amount: req.Amount}
}

type a3Paywall struct {
	t       *testing.T
	name    string
	srv     *httptest.Server
	settler *a3Settler
	mu      sync.Mutex
	served  int
	status  int // what the upstream answers; 0 is 200
}

func (p *a3Paywall) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.served
}

func (p *a3Paywall) upstream(status int) {
	p.mu.Lock()
	p.status = status
	p.mu.Unlock()
}

// a3Start is a paywall named name, paid to seller(), 500 uaeth a request,
// offering aether-memo and exact; edit changes its config.
func a3Start(t *testing.T, name string, ledger *fakeLedger, edit func(*Config)) *a3Paywall {
	t.Helper()
	p := &a3Paywall{t: t, name: name, settler: &a3Settler{}}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cfg := Config{
		PayTo: seller(), Price: math.NewInt(500), Network: "aether-1",
		Lookup: ledger.lookup, Now: func() time.Time { return now },
		Exact: &ExactConfig{Settler: p.settler, Service: name},
	}
	if edit != nil {
		edit(&cfg)
	}
	pw, err := New(cfg)
	require.NoError(t, err)
	p.srv = httptest.NewServer(pw.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		status := p.status
		if status == 0 {
			p.served++
		}
		p.mu.Unlock()
		if status != 0 {
			http.Error(w, "not served", status)
			return
		}
		_, _ = w.Write([]byte(name))
	})))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *a3Paywall) invoice() Extra {
	p.t.Helper()
	resp, err := http.Get(p.srv.URL + "/")
	require.NoError(p.t, err)
	defer resp.Body.Close()
	var pr PaymentRequired
	require.NoError(p.t, json.NewDecoder(resp.Body).Decode(&pr))
	return pr.Accepts[0].Extra
}

func (p *a3Paywall) do(header, value string) (int, string) {
	p.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, p.srv.URL+"/", nil)
	req.Header.Set(header, value)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(p.t, err)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var pr PaymentRequired
	_ = json.Unmarshal(body, &pr)
	return resp.StatusCode, pr.Error
}

func (p *a3Paywall) exact(txBytes []byte) (int, string) {
	pl, _ := json.Marshal(x402.ExactPayload{Transaction: base64.StdEncoding.EncodeToString(txBytes)})
	h, _ := EncodeHeader(x402.PaymentPayload{X402Version: x402.Version, Payload: pl})
	return p.do(HeaderPaymentSignature, h)
}

func (p *a3Paywall) memo(invoice, hash string) (int, string) {
	proof, _ := EncodeMemoPayment("aether-1", invoice, hash)
	return p.do(HeaderPayment, proof)
}

// a3Tx is a transaction's bytes with memo in its body (unsigned: the
// settlers here don't verify), and its hash.
func a3Tx(t *testing.T, memo, salt string) ([]byte, string) {
	t.Helper()
	body, err := (&txtypes.TxBody{Memo: memo, TimeoutHeight: uint64(len(salt)) + 1}).Marshal()
	require.NoError(t, err)
	raw, err := (&txtypes.TxRaw{BodyBytes: body, AuthInfoBytes: []byte(salt)}).Marshal()
	require.NoError(t, err)
	return raw, x402.TxHash(raw)
}

// a3Land puts hash in a block, in both spellings of its hash (a node
// answers GetTx for either).
func a3Land(l *fakeLedger, hash, memo string, uaeth int64) {
	at := time.Date(2026, 12, 26, 11, 59, 0, 0, time.UTC)
	l.pay(strings.ToUpper(hash), memo, seller(), uaeth, at, 0)
	l.pay(strings.ToLower(hash), memo, seller(), uaeth, at, 0)
}

func a3Ledger() *fakeLedger { return &fakeLedger{txs: map[string]*wallet.TransactionDetail{}} }

// Two paywalls paid to one address, each with its own settler (so the
// settlers' claims don't stop the second), sharing the store of served
// payments: the same signed exact payment is shown to both. Their own
// keys, exact:<service>:<hash>, differ, so each served it.
func TestAudit3_OneExactPaymentServedOnceAcrossPaywalls(t *testing.T) {
	for _, shared := range []string{"Exact.Redeemed", "Store"} {
		t.Run("shared "+shared, func(t *testing.T) {
			ledger, store := a3Ledger(), newPermanentStore()
			edit := func(c *Config) {
				if shared == "Store" {
					c.Store = store
					return
				}
				exact := *c.Exact
				exact.Redeemed = store
				c.Exact = &exact
			}
			a, b := a3Start(t, "pulse", ledger, edit), a3Start(t, "miners", ledger, edit)
			tx, _ := a3Tx(t, "", "one")

			sa, _ := a.exact(tx)
			sb, eb := b.exact(tx)
			require.Equal(t, http.StatusOK, sa)
			require.Equal(t, 1, a.count()+b.count(), "one payment bought %d responses (pulse %d, miners %d; miners answered %d %s)",
				a.count()+b.count(), a.count(), b.count(), sb, eb)
			require.Equal(t, http.StatusPaymentRequired, sb)
			require.Equal(t, ErrAlreadyRedeemed, eb)
		})
	}
}

// One send honoured under two schemes, in either order and with the hash
// in either case. The transaction here carries the invoice's memo on
// chain while the exact scheme's own reading of the payload finds none
// (the bytes shown differ from what the ledger reports): whatever lets a
// send satisfy both schemes, the shared record stops the second.
func TestAudit3_OneSendServedOnceUnderExactAndMemo(t *testing.T) {
	orders := map[string][]string{
		"exact then memo":                        {"exact", "memo"},
		"exact then memo, lower-case hash":       {"exact", "memo-lower"},
		"memo then exact":                        {"memo", "exact"},
		"memo with a lower-case hash then exact": {"memo-lower", "exact"},
		"memo, lower then upper":                 {"memo-lower", "memo"},
	}
	for name, order := range orders {
		for _, where := range []string{"one paywall", "two paywalls sharing a store"} {
			if where != "one paywall" && !strings.Contains(name, "exact") {
				continue // an invoice is one paywall's: memo twice is a one-paywall case
			}
			t.Run(name+", "+where, func(t *testing.T) {
				ledger, store := a3Ledger(), newPermanentStore()
				edit := func(c *Config) { c.Store = store }
				first := a3Start(t, "pulse", ledger, edit)
				second := first
				if where != "one paywall" {
					second = a3Start(t, "miners", ledger, edit)
				}
				// The memo scheme is used at whichever paywall the order
				// puts it; its invoice names the memo the send carries.
				memoAt := second
				if strings.HasPrefix(order[0], "memo") {
					memoAt = first
				}
				inv := memoAt.invoice()
				tx, hash := a3Tx(t, "", name+where)
				a3Land(ledger, hash, inv.Memo, 500)

				pay := func(p *a3Paywall, scheme string) (int, string) {
					switch scheme {
					case "exact":
						return p.exact(tx)
					case "memo-lower":
						return p.memo(inv.Invoice, strings.ToLower(hash))
					}
					return p.memo(inv.Invoice, hash)
				}
				s1, _ := pay(first, order[0])
				s2, e2 := pay(second, order[1])
				total := first.count()
				if second != first {
					total += second.count()
				}
				require.Equal(t, http.StatusOK, s1)
				require.Equal(t, 1, total, "one send bought %d responses (%s answered %d, then %s answered %d %s)", total, order[0], s1, order[1], s2, e2)
				require.Equal(t, http.StatusPaymentRequired, s2)
				require.Equal(t, ErrAlreadyRedeemed, e2)
			})
		}
	}
}

// A response that wasn't served gives the payment back, under either
// scheme: the scheme's own record and the shared one go together, and the
// retry buys exactly one response.
func TestAudit3_UnservedResponseReleasesTheSharedRecord(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusForbidden} {
		for _, scheme := range []string{"exact", "memo"} {
			t.Run(scheme+" "+http.StatusText(status), func(t *testing.T) {
				ledger, store := a3Ledger(), newPermanentStore()
				p := a3Start(t, "pulse", ledger, func(c *Config) { c.Store = store })
				inv := p.invoice()
				tx, hash := a3Tx(t, "", scheme)
				a3Land(ledger, hash, inv.Memo, 500)
				pay := func() (int, string) {
					if scheme == "exact" {
						return p.exact(tx)
					}
					return p.memo(inv.Invoice, hash)
				}

				p.upstream(status)
				s, _ := pay()
				require.Equal(t, status, s)
				require.True(t, store.Redeem("served-tx:"+hash, time.Time{}), "an unserved response must release the transaction's record")
				store.Release("served-tx:" + hash)

				p.upstream(0)
				s, _ = pay()
				require.Equal(t, http.StatusOK, s, "the same payment must be accepted after an unserved response")
				require.False(t, store.Redeem("served-tx:"+hash, time.Time{}), "a served response must hold the transaction's record")
				s, e := pay()
				require.Equal(t, http.StatusPaymentRequired, s)
				require.Equal(t, ErrAlreadyRedeemed, e)
				require.Equal(t, 1, p.count())
			})
		}
	}
}

// A memo payment refused because its transaction was already served
// elsewhere doesn't use up the invoice or disturb the other's record.
func TestAudit3_RefusedMemoKeepsTheInvoiceAndTheOthersRecord(t *testing.T) {
	ledger, store := a3Ledger(), newPermanentStore()
	p := a3Start(t, "pulse", ledger, func(c *Config) { c.Store = store })
	inv := p.invoice()
	_, hash := a3Tx(t, "", "held")
	a3Land(ledger, hash, inv.Memo, 500)

	require.True(t, store.Redeem("served-tx:"+hash, time.Time{})) // served at another paywall
	s, e := p.memo(inv.Invoice, hash)
	require.Equal(t, http.StatusPaymentRequired, s)
	require.Equal(t, ErrAlreadyRedeemed, e)
	require.Equal(t, 0, p.count())
	require.False(t, store.Redeem("served-tx:"+hash, time.Time{}), "a refused request must not release a record it didn't make")
	require.True(t, store.Redeem(inv.Invoice, time.Time{}), "a refused request must not use up the invoice")
}

// The record outlives the invoice TTL even in a store that forgets: an
// in-memory Store prunes what is past its until, and a transaction is on
// chain for ever.
func TestAudit3_SharedRecordIsNotForgottenAfterTheInvoiceTTL(t *testing.T) {
	ledger, store := a3Ledger(), NewMemoryStore()
	clock := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return clock }
	p := a3Start(t, "pulse", ledger, func(c *Config) { c.Store = store })
	inv := p.invoice()
	_, hash := a3Tx(t, "", "old")
	a3Land(ledger, hash, inv.Memo, 500)
	s, _ := p.memo(inv.Invoice, hash)
	require.Equal(t, http.StatusOK, s)

	clock = clock.Add(50 * 365 * 24 * time.Hour)
	require.True(t, store.Redeem("anything else", clock.Add(time.Hour))) // prunes
	require.False(t, store.Redeem("served-tx:"+hash, clock.Add(time.Hour)), "the record of a served transaction was forgotten")
}

// A prepaid deposit and a per-request payment can't be the same send: a
// deposit's memo ("prepaid:<service>:<address>") is neither an invoice's
// memo nor the empty memo an exact payment must have, and the ledger
// credits a deposit once per hash, in either case.
func TestAudit3_DepositIsNeverAlsoAPerRequestPayment(t *testing.T) {
	h := newPrepaidHarness(t, seller(), "")
	agent := newAgentKey(t)
	const dep = "ABCDEF0123"
	h.deposit(dep, agent.address, 50_000)
	h.deposit(strings.ToLower(dep), agent.address, 50_000) // the same transaction, as a node answers for it

	// As a memo payment: the memo isn't the invoice's.
	inv := h.invoice2()
	resp, body := h.get("/api/x", proof(inv, dep))
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode, body)
	require.Contains(t, body, ErrMemoMismatch)

	// As a deposit, twice, the second time with the hash in lower case:
	// credited once.
	resp, body = h.do(signedReq{key: agent, path: "/api/x", requestID: "r1", deposit: dep})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, "40000", balanceOf(t, resp))
	resp, body = h.do(signedReq{key: agent, path: "/api/x", requestID: "r2", deposit: strings.ToLower(dep)})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, "30000", balanceOf(t, resp), "one deposit was credited twice")

	// A payment for an invoice, shown as a deposit: not a deposit.
	h.ledger2().pay("PAID", MemoFor(inv), seller(), 50_000, h.now, 0)
	h.refused(signedReq{key: agent, path: "/api/x", requestID: "r3", deposit: "PAID"}, ErrInvalidDeposit)

	// A send carrying a deposit's memo, shown as an exact payment: refused
	// before any settler sees it.
	ledger := a3Ledger()
	p := a3Start(t, "weather", ledger, nil)
	tx, _ := a3Tx(t, DepositMemo("weather", agent.address), "dep")
	s, e := p.exact(tx)
	require.Equal(t, http.StatusPaymentRequired, s)
	require.Equal(t, x402.ReasonTransaction, e)
	require.Equal(t, 0, p.settler.calls)
	require.Equal(t, 0, p.count())
}

func (h *prepaidHarness) invoice2() string {
	h.t.Helper()
	_, body := h.get("/api/x", "")
	var pr PaymentRequired
	require.NoError(h.t, json.Unmarshal([]byte(body), &pr))
	return pr.Accepts[0].Extra.Invoice
}
