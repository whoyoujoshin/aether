package paywall

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

func arbiterAddr() string { return sdk.AccAddress("arbiter_____________").String() }
func strangerAddr() string {
	return sdk.AccAddress("stranger____________").String()
}

// fakeEscrows is the chain's open escrows.
type fakeEscrows struct {
	mu   sync.Mutex
	open map[uint64]escrow.Escrow
	next uint64
}

func (f *fakeEscrows) lookup(_ context.Context, id uint64) (*escrow.Escrow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.open[id]
	if !ok {
		return nil, wallet.ErrEscrowNotFound
	}
	return &e, nil
}

func (f *fakeEscrows) add(e escrow.Escrow) uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	e.Id = f.next
	if f.open == nil {
		f.open = map[uint64]escrow.Escrow{}
	}
	f.open[e.Id] = e
	return e.Id
}

func (f *fakeEscrows) settle(id uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.open, id)
}

type fakeNotary struct {
	mu     sync.Mutex
	hashes []string
}

func (n *fakeNotary) Notarize(_ context.Context, hash string) (*notary.Receipt, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hashes = append(n.hashes, hash)
	return &notary.Receipt{Version: 1, Hash: hash, Notary: "notary"}, nil
}

type escrowHarness struct {
	t       *testing.T
	payee   agentKey
	buyer   agentKey
	escrows *fakeEscrows
	notary  *fakeNotary
	pw      *Paywall
	srv     *httptest.Server
	now     time.Time
	status  int
	answer  string
	served  int
	// upstream, if set, answers in place of status and answer.
	upstream http.HandlerFunc
}

func newEscrowHarness(t *testing.T, change func(*Config)) *escrowHarness {
	h := &escrowHarness{t: t, payee: newAgentKey(t), buyer: newAgentKey(t), escrows: &fakeEscrows{}, notary: &fakeNotary{},
		now: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC), status: 200, answer: `{"report":"fine"}`}
	calls, err := OpenCallStore(t.TempDir())
	require.NoError(t, err)
	cfg := Config{
		PayTo: h.payee.address, Price: math.NewInt(20_000_000), Network: "aether-rc-test",
		Lookup:   func(hash string) (*wallet.TransactionDetail, error) { return nil, wallet.ErrTransactionNotFound },
		Now:      func() time.Time { return h.now },
		Receipts: &ReceiptConfig{Sign: h.payee.sign},
		Escrow:   &EscrowConfig{Arbiters: []string{arbiterAddr()}, Lookup: h.escrows.lookup, Calls: calls, Notary: h.notary},
	}
	if change != nil {
		change(&cfg)
	}
	h.pw, err = New(cfg)
	require.NoError(t, err)
	paid := h.pw.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		h.served++
		if h.upstream != nil {
			h.upstream(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(h.status)
		fmt.Fprint(w, h.answer)
	}))
	mux := http.NewServeMux()
	mux.Handle(CallPathPrefix, h.pw.CallHandler())
	mux.Handle("/", paid)
	h.srv = httptest.NewServer(mux)
	t.Cleanup(h.srv.Close)
	return h
}

func (h *escrowHarness) do(method, path, body string, hdr map[string]string) (*http.Response, []byte) {
	h.t.Helper()
	req, err := http.NewRequest(method, h.srv.URL+path, bytes.NewReader([]byte(body)))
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

// offer asks for the 402 and returns its aether-escrow offer.
func (h *escrowHarness) offer(body string) EscrowOffer {
	h.t.Helper()
	res, raw := h.do(http.MethodPost, "/report", body, nil)
	require.Equal(h.t, http.StatusPaymentRequired, res.StatusCode)
	var pr PaymentRequired
	require.NoError(h.t, json.Unmarshal(raw, &pr))
	for _, a := range pr.Accepts {
		if a.Scheme == SchemeEscrow {
			o, err := ReadEscrowOffer(a)
			require.NoError(h.t, err)
			return o
		}
	}
	h.t.Fatal("no aether-escrow offer")
	return EscrowOffer{}
}

// lock makes the escrow a careful buyer would for o and body.
func (h *escrowHarness) lock(o EscrowOffer, body string, change func(*escrow.Escrow)) uint64 {
	e := escrow.Escrow{
		Payer: h.buyer.address, Payee: o.PayTo, Arbiter: o.Arbiters[0],
		Amount:    sdk.NewCoins(sdk.NewCoin(o.Denom, o.Price)),
		ExpiresAt: o.ExpiresAt(h.now).Unix(), OnExpiry: escrow.ON_EXPIRY_RELEASE,
		Terms: CallTerms(o.Invoice, http.MethodPost, HashHex([]byte(body))),
	}
	if change != nil {
		change(&e)
	}
	return h.escrows.add(e)
}

func (h *escrowHarness) present(o EscrowOffer, id uint64, body string) (*http.Response, []byte) {
	h.t.Helper()
	pay, err := EncodeEscrowPayment("aether-rc-test", o.Invoice, id, "AB12")
	require.NoError(h.t, err)
	return h.do(http.MethodPost, "/report", body, map[string]string{HeaderPayment: pay})
}

func reason(t *testing.T, raw []byte) (string, string) {
	var pr PaymentRequired
	require.NoError(t, json.Unmarshal(raw, &pr), string(raw))
	return pr.Error, pr.Message
}

func TestCallTerms(t *testing.T) {
	terms := CallTerms("x402-abc", "post", HashHex([]byte("{}")))
	require.Len(t, terms, 72)
	require.True(t, IsCallTerms(terms))
	require.Equal(t, terms, CallTerms("x402-abc", "POST", HashHex([]byte("{}"))))
	require.NotEqual(t, terms, CallTerms("x402-abd", "POST", HashHex([]byte("{}"))))
	require.NotEqual(t, terms, CallTerms("x402-abc", "GET", HashHex([]byte("{}"))))
	require.NotEqual(t, terms, CallTerms("x402-abc", "POST", HashHex([]byte("{ }"))))
	require.False(t, IsCallTerms("job:0123456789abcdef"))
	require.False(t, IsCallTerms("call:v1:xyz"))
}

func TestEscrow_ServesOnceAndKeepsTheCall(t *testing.T) {
	h := newEscrowHarness(t, nil)
	body := `{"q":"report"}`
	o := h.offer(body)
	require.Equal(t, []string{arbiterAddr()}, o.Arbiters)
	require.Equal(t, time.Hour, o.Window)
	require.Equal(t, 70*time.Minute, o.Max)
	id := h.lock(o, body, nil)

	res, got := h.present(o, id, body)
	require.Equal(t, http.StatusOK, res.StatusCode, string(got))
	require.Equal(t, h.answer, string(got))
	require.Equal(t, 1, h.served)

	// The receipt names the escrow as the payment and checks out.
	rec, err := DecodeReceipt(res.Header.Get(HeaderReceipt))
	require.NoError(t, err)
	require.NoError(t, CheckReceipt(rec, ReceiptExpectation{
		Network: "aether-rc-test", PayTo: h.payee.address, Payer: h.buyer.address, Scheme: SchemeEscrow, Payment: fmt.Sprint(id),
		Amount: "20000000", Method: http.MethodPost, Host: res.Request.URL.Host, Path: "/report",
		RequestBody: []byte(body), ResponseBody: got, Status: 200,
	}))
	var settled SettlementResponse
	require.NoError(t, DecodeHeader(res.Header.Get(HeaderPaymentResponse), &settled))
	require.Equal(t, id, settled.EscrowID)
	require.Equal(t, h.buyer.address, settled.Payer)

	// One escrow buys one response.
	res, raw := h.present(o, id, body)
	require.Equal(t, http.StatusPaymentRequired, res.StatusCode)
	code, _ := reason(t, raw)
	require.Equal(t, ErrAlreadyRedeemed, code)
	require.Equal(t, 1, h.served)

	// Anyone reads the record; only the buyer or the arbiter the response.
	res, raw = h.do(http.MethodGet, fmt.Sprintf("%s%d", CallPathPrefix, id), "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	var view CallView
	require.NoError(t, json.Unmarshal(raw, &view))
	require.Nil(t, view.Response)
	require.Equal(t, CallTerms(view.Invoice, view.Method, view.RequestHash), view.Terms)
	require.Equal(t, HashHex(got), view.ResponseHash)
	require.Equal(t, ReceiptHeaderHash(view.Receipt), view.ReceiptHash)
	require.Equal(t, rec.ResponseHash, view.ResponseHash)

	auth, err := EncodeCallAuth("aether-rc-test", h.payee.address, id, h.buyer.address, h.now.Unix(), h.buyer.sign)
	require.NoError(t, err)
	_, raw = h.do(http.MethodGet, fmt.Sprintf("%s%d", CallPathPrefix, id), "", map[string]string{HeaderCallAuth: auth})
	require.NoError(t, json.Unmarshal(raw, &view))
	require.NotNil(t, view.Response)
	stored, _ := base64.StdEncoding.DecodeString(*view.Response)
	require.Equal(t, h.answer, string(stored))

	// A stranger's signature, or the buyer's for another escrow, gets no response.
	other := newAgentKey(t)
	for _, auth := range []string{
		must(EncodeCallAuth("aether-rc-test", h.payee.address, id, other.address, h.now.Unix(), other.sign)),
		must(EncodeCallAuth("aether-rc-test", h.payee.address, id+1, h.buyer.address, h.now.Unix(), h.buyer.sign)),
		must(EncodeCallAuth("aether-rc-test", h.payee.address, id, h.buyer.address, h.now.Add(-time.Hour).Unix(), h.buyer.sign)),
	} {
		view = CallView{}
		_, raw = h.do(http.MethodGet, fmt.Sprintf("%s%d", CallPathPrefix, id), "", map[string]string{HeaderCallAuth: auth})
		require.NoError(t, json.Unmarshal(raw, &view))
		require.Nil(t, view.Response)
	}

	res, _ = h.do(http.MethodGet, CallPathPrefix+"999", "", nil)
	require.Equal(t, http.StatusNotFound, res.StatusCode)

	// The receipt's hash goes to the notary; the response goes once the
	// escrow has settled and its deadline passed.
	h.pw.TendCalls(context.Background())
	require.Equal(t, []string{view.ReceiptHash}, h.notary.hashes)
	stored2, err := h.pw.cfg.Escrow.Calls.Get(id)
	require.NoError(t, err)
	require.NotNil(t, stored2.Notarization)
	require.True(t, stored2.ResponseStored)
	h.now = h.now.Add(2 * time.Hour)
	h.pw.TendCalls(context.Background())
	stored2, _ = h.pw.cfg.Escrow.Calls.Get(id)
	require.True(t, stored2.ResponseStored, "the escrow is still open: the response is kept")
	h.escrows.settle(id)
	h.pw.TendCalls(context.Background())
	stored2, _ = h.pw.cfg.Escrow.Calls.Get(id)
	require.False(t, stored2.ResponseStored)
	require.NotEmpty(t, stored2.Receipt)
}

func must(s string, err error) string {
	if err != nil {
		panic(err)
	}
	return s
}

func TestEscrow_RefusesAnEscrowThatIsNotTheOffer(t *testing.T) {
	body := `{"q":"report"}`
	for name, tc := range map[string]struct {
		change func(*escrow.Escrow)
		code   string
	}{
		"wrong arbiter":     {func(e *escrow.Escrow) { e.Arbiter = strangerAddr() }, ErrEscrowMismatch},
		"no arbiter":        {func(e *escrow.Escrow) { e.Arbiter = "" }, ErrEscrowMismatch},
		"another payee":     {func(e *escrow.Escrow) { e.Payee = strangerAddr() }, ErrEscrowMismatch},
		"too little":        {func(e *escrow.Escrow) { e.Amount = sdk.NewCoins(sdk.NewInt64Coin("uaeth", 19_999_999)) }, ErrEscrowMismatch},
		"another denom":     {func(e *escrow.Escrow) { e.Amount = sdk.NewCoins(sdk.NewInt64Coin("ufoo", 20_000_000)) }, ErrEscrowMismatch},
		"refunds at expiry": {func(e *escrow.Escrow) { e.OnExpiry = escrow.ON_EXPIRY_REFUND }, ErrEscrowMismatch},
		"too short":         {func(e *escrow.Escrow) { e.ExpiresAt -= 600 }, ErrEscrowMismatch},
		"too long":          {func(e *escrow.Escrow) { e.ExpiresAt += 3600 }, ErrEscrowMismatch},
		"other terms":       {func(e *escrow.Escrow) { e.Terms = CallTerms("x402-other", "POST", HashHex([]byte(body))) }, ErrEscrowMismatch},
		"job terms":         {func(e *escrow.Escrow) { e.Terms = "job:0123456789abcdef" }, ErrEscrowMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			h := newEscrowHarness(t, nil)
			o := h.offer(body)
			id := h.lock(o, body, tc.change)
			res, raw := h.present(o, id, body)
			require.Equal(t, http.StatusPaymentRequired, res.StatusCode)
			code, msg := reason(t, raw)
			require.Equal(t, tc.code, code, msg)
			require.Zero(t, h.served)
			// Refused, not used up: nothing is stored for it.
			rec, err := h.pw.cfg.Escrow.Calls.Get(id)
			require.NoError(t, err)
			require.Nil(t, rec)
		})
	}

	t.Run("another body", func(t *testing.T) {
		h := newEscrowHarness(t, nil)
		o := h.offer(body)
		id := h.lock(o, body, nil)
		res, raw := h.present(o, id, `{"q":"something else"}`)
		require.Equal(t, http.StatusPaymentRequired, res.StatusCode)
		code, _ := reason(t, raw)
		require.Equal(t, ErrEscrowMismatch, code)
	})
	t.Run("settled or never made", func(t *testing.T) {
		h := newEscrowHarness(t, nil)
		o := h.offer(body)
		res, raw := h.present(o, 77, body)
		require.Equal(t, http.StatusPaymentRequired, res.StatusCode)
		code, _ := reason(t, raw)
		require.Equal(t, ErrEscrowNotOpen, code)
	})
	t.Run("an escrow can't pay two invoices", func(t *testing.T) {
		h := newEscrowHarness(t, nil)
		o := h.offer(body)
		id := h.lock(o, body, nil)
		res, _ := h.present(o, id, body)
		require.Equal(t, http.StatusOK, res.StatusCode)
		o2 := h.offer(body)
		res, raw := h.present(o2, id, body)
		require.Equal(t, http.StatusPaymentRequired, res.StatusCode)
		code, _ := reason(t, raw)
		require.Equal(t, ErrEscrowMismatch, code, "the escrow's terms name the first invoice")
		require.Equal(t, 1, h.served)
	})
}

func TestEscrow_AServerErrorIsRecordedAndMayBeRetried(t *testing.T) {
	h := newEscrowHarness(t, nil)
	body := `{}`
	o := h.offer(body)
	id := h.lock(o, body, nil)
	h.status, h.answer = http.StatusBadGateway, "upstream broke"
	res, _ := h.present(o, id, body)
	require.Equal(t, http.StatusBadGateway, res.StatusCode)
	failed, err := DecodeReceipt(res.Header.Get(HeaderReceipt))
	require.NoError(t, err)
	require.Equal(t, 502, failed.Status)
	rec, _ := h.pw.cfg.Escrow.Calls.Get(id)
	require.Equal(t, 502, rec.Status)
	require.Equal(t, ReceiptHeaderHash(res.Header.Get(HeaderReceipt)), rec.ReceiptHash)

	// Later, with less than the window left, the same escrow still buys
	// the answer.
	h.now = h.now.Add(20 * time.Minute)
	h.status, h.answer = 200, `{"ok":true}`
	res, got := h.present(o, id, body)
	require.Equal(t, http.StatusOK, res.StatusCode, string(got))
	rec, _ = h.pw.cfg.Escrow.Calls.Get(id)
	require.Equal(t, 200, rec.Status)
	require.Equal(t, HashHex(got), rec.ResponseHash)
}

func TestEscrow_Config(t *testing.T) {
	base := func() Config {
		calls, _ := OpenCallStore(t.TempDir())
		k := newAgentKey(t)
		return Config{
			PayTo: k.address, Price: math.NewInt(1000), Network: "n",
			Lookup:   func(string) (*wallet.TransactionDetail, error) { return nil, wallet.ErrTransactionNotFound },
			Receipts: &ReceiptConfig{Sign: k.sign},
			Escrow:   &EscrowConfig{Arbiters: []string{arbiterAddr()}, Lookup: (&fakeEscrows{}).lookup, Calls: calls},
		}
	}
	for name, change := range map[string]func(*Config){
		"no arbiters":        func(c *Config) { c.Escrow.Arbiters = nil },
		"three arbiters":     func(c *Config) { c.Escrow.Arbiters = []string{arbiterAddr(), strangerAddr(), buyer()} },
		"the payee":          func(c *Config) { c.Escrow.Arbiters = []string{c.PayTo} },
		"twice":              func(c *Config) { c.Escrow.Arbiters = []string{arbiterAddr(), arbiterAddr()} },
		"a short window":     func(c *Config) { c.Escrow.Window = 5 * time.Minute },
		"below the floor":    func(c *Config) { c.Escrow.Floor = math.NewInt(1001) },
		"no receipt key":     func(c *Config) { c.Receipts = nil },
		"no call store":      func(c *Config) { c.Escrow.Calls = nil },
		"not an address":     func(c *Config) { c.Escrow.Arbiters = []string{"aether1nope"} },
		"no escrow lookup":   func(c *Config) { c.Escrow.Lookup = nil },
		"window over a year": func(c *Config) { c.Escrow.Window = 366 * 24 * time.Hour },
	} {
		cfg := base()
		change(&cfg)
		_, err := New(cfg)
		require.Error(t, err, name)
	}
	for name, change := range map[string]func(*Config){
		"as it is":                func(*Config) {},
		"two arbiters":            func(c *Config) { c.Escrow.Arbiters = []string{arbiterAddr(), strangerAddr()} },
		"at the floor":            func(c *Config) { c.Escrow.Floor = math.NewInt(1000) },
		"a devnet's short window": func(c *Config) { c.Escrow.Window, c.Escrow.MinWindow = 2*time.Minute, time.Minute },
		"unsigned":                func(c *Config) { c.Receipts, c.Escrow.Unsigned = nil, true },
	} {
		cfg := base()
		change(&cfg)
		_, err := New(cfg)
		require.NoError(t, err, name)
	}
}

// The scheme is opt-in and adds only to the v1 body and the manifest: the
// PAYMENT-REQUIRED header a standard client reads is the same bytes with
// it on or off.
func TestEscrow_LeavesTheStandardOffersAlone(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	k := newAgentKey(t)
	build := func(withEscrow bool) *Paywall {
		cfg := Config{
			PayTo: k.address, Price: math.NewInt(20_000_000), Network: "aether-rc-test", Description: "a report",
			Lookup:   func(string) (*wallet.TransactionDetail, error) { return nil, wallet.ErrTransactionNotFound },
			Now:      func() time.Time { return now },
			Receipts: &ReceiptConfig{Sign: k.sign},
			Exact:    &ExactConfig{Settler: &fakeSettler{}, Service: "report"},
			Secret:   []byte("0123456789abcdef0123456789abcdef"),
		}
		if withEscrow {
			calls, err := OpenCallStore(t.TempDir())
			require.NoError(t, err)
			cfg.Escrow = &EscrowConfig{Arbiters: []string{arbiterAddr()}, Lookup: (&fakeEscrows{}).lookup, Calls: calls}
		}
		p, err := New(cfg)
		require.NoError(t, err)
		return p
	}
	ask := func(p *Paywall) (string, PaymentRequired) {
		w := httptest.NewRecorder()
		p.Middleware(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://svc.example/report", nil))
		require.Equal(t, http.StatusPaymentRequired, w.Code)
		var pr PaymentRequired
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &pr))
		return w.Header().Get(HeaderPaymentRequired), pr
	}
	offHeader, off := ask(build(false))
	onHeader, on := ask(build(true))
	require.NotEmpty(t, offHeader)
	require.Equal(t, offHeader, onHeader)
	require.Len(t, on.Accepts, len(off.Accepts)+1)
	require.Equal(t, SchemeEscrow, on.Accepts[len(on.Accepts)-1].Scheme)
	// The memo offer is untouched too, and shares the escrow offer's invoice.
	require.Equal(t, Scheme, on.Accepts[0].Scheme)
	require.Empty(t, on.Accepts[0].Extra.Arbiters)
	require.Equal(t, on.Accepts[0].Extra.Invoice, on.Accepts[len(on.Accepts)-1].Extra.Invoice)

	m := build(true).Manifest("report", "a report")
	require.Contains(t, m.Schemes, SchemeEscrow)
	require.Equal(t, []string{arbiterAddr()}, m.Escrow.Arbiters)
	require.Equal(t, int64(3600), m.Escrow.DisputeWindowSeconds)
	require.Nil(t, build(false).Manifest("report", "a report").Escrow)
	require.NotContains(t, build(false).Manifest("report", "a report").Schemes, SchemeEscrow)
}

func TestReadEscrowOffer(t *testing.T) {
	good := PaymentRequirements{
		Scheme: SchemeEscrow, Network: "n", MaxAmountRequired: "1000", Asset: "uaeth", PayTo: seller(),
		Extra: Extra{Invoice: "x402-abc", Arbiters: []string{arbiterAddr()}, DisputeWindowSeconds: 3600, MaxEscrowSeconds: 4200, OnExpiry: "release"},
	}
	o, err := ReadEscrowOffer(good)
	require.NoError(t, err)
	require.Equal(t, 5*time.Minute, o.EscrowMargin())
	now := time.Unix(1_800_000_000, 0)
	require.Equal(t, now.Add(65*time.Minute), o.ExpiresAt(now))
	for name, change := range map[string]func(*PaymentRequirements){
		"scheme":       func(r *PaymentRequirements) { r.Scheme = Scheme },
		"price":        func(r *PaymentRequirements) { r.MaxAmountRequired = "0" },
		"payTo":        func(r *PaymentRequirements) { r.PayTo = "nope" },
		"no invoice":   func(r *PaymentRequirements) { r.Extra.Invoice = "" },
		"no arbiter":   func(r *PaymentRequirements) { r.Extra.Arbiters = nil },
		"payee judges": func(r *PaymentRequirements) { r.Extra.Arbiters = []string{seller()} },
		"three":        func(r *PaymentRequirements) { r.Extra.Arbiters = []string{arbiterAddr(), buyer(), strangerAddr()} },
		"no window":    func(r *PaymentRequirements) { r.Extra.DisputeWindowSeconds = 0 },
		"max<=window":  func(r *PaymentRequirements) { r.Extra.MaxEscrowSeconds = 3600 },
		"onExpiry":     func(r *PaymentRequirements) { r.Extra.OnExpiry = "refund" },
	} {
		bad := good
		bad.Extra.Arbiters = append([]string(nil), good.Extra.Arbiters...)
		change(&bad)
		_, err := ReadEscrowOffer(bad)
		require.Error(t, err, name)
	}
}
