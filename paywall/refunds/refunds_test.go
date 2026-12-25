package refunds

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

func TestMain(m *testing.M) {
	app.SetAddressPrefixes()
	os.Exit(m.Run())
}

type fixture struct {
	t      *testing.T
	payee  *mldsa.PrivKey
	payTo  string
	payer  string
	ledger *memLookup
	now    time.Time
}

type memLookup struct {
	mu  sync.Mutex
	txs map[string]*wallet.TransactionDetail
}

func (l *memLookup) lookup(hash string) (*wallet.TransactionDetail, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := l.txs[hash]; d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("%w: %s", wallet.ErrTransactionNotFound, hash)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	sk, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	return &fixture{
		t:      t,
		payee:  sk,
		payTo:  sdk.AccAddress(sk.PubKey().Address()).String(),
		payer:  sdk.AccAddress([]byte("buyer_______________")).String(),
		ledger: &memLookup{txs: map[string]*wallet.TransactionDetail{}},
		now:    time.Now(),
	}
}

func (f *fixture) receipt(status int) *paywall.Receipt {
	f.t.Helper()
	p, err := paywall.New(paywall.Config{
		PayTo: f.payTo, Price: math.NewInt(10_000), Network: "aether-1",
		Lookup: f.ledger.lookup, Now: func() time.Time { return f.now },
		Receipts: &paywall.ReceiptConfig{Sign: func(msg []byte) ([]byte, []byte, error) {
			sig, err := f.payee.Sign(msg)
			return sig, f.payee.PubKey().Bytes(), err
		}},
	})
	require.NoError(f.t, err)
	srv := httptest.NewServer(p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if status != http.StatusOK {
			w.WriteHeader(status)
		}
		fmt.Fprint(w, "body")
	})))
	f.t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/weather")
	require.NoError(f.t, err)
	var pr paywall.PaymentRequired
	require.NoError(f.t, json.NewDecoder(resp.Body).Decode(&pr))
	resp.Body.Close()
	inv := pr.Accepts[0].Extra.Invoice
	hash := fmt.Sprintf("%064X", time.Now().UnixNano())
	f.ledger.mu.Lock()
	f.ledger.txs[hash] = &wallet.TransactionDetail{
		Hash: hash, Memo: paywall.MemoFor(inv),
		Transfers: []wallet.Transfer{{From: f.payer, To: f.payTo, Amount: "10000uaeth"}},
	}
	f.ledger.mu.Unlock()
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/weather", nil)
	require.NoError(f.t, err)
	proof, err := paywall.EncodeMemoPayment("aether-1", inv, hash)
	require.NoError(f.t, err)
	req.Header.Set(paywall.HeaderPayment, proof)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(f.t, err)
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	require.Equal(f.t, status, resp.StatusCode)
	rec, err := paywall.DecodeReceipt(resp.Header.Get(paywall.HeaderReceipt))
	require.NoError(f.t, err)
	return rec
}

func (f *fixture) engine(t *testing.T, mode string, sender Sender, ledgerPath string) *Engine {
	t.Helper()
	led, err := OpenLedger(ledgerPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = led.Close() })
	e, err := New(Config{
		Enabled: true, PayTo: f.payTo, Network: "aether-1",
		Window: DefaultWindow, MaxAmount: math.NewInt(50_000), Budget: math.NewInt(100_000),
		RateLimit: 10, RateWindow: time.Hour, Mode: mode, Ledger: led,
		Lookup: f.ledger.lookup, Sender: sender, Now: func() time.Time { return f.now },
	})
	require.NoError(t, err)
	return e
}

func rawReceipt(t *testing.T, r *paywall.Receipt) []byte {
	t.Helper()
	bz, err := json.Marshal(r)
	require.NoError(t, err)
	return bz
}

func TestRefund_Valid5xxAutoPaysOnce(t *testing.T) {
	f := newFixture(t)
	rec := f.receipt(http.StatusBadGateway)
	sender := &MockSender{}
	e := f.engine(t, ModeAuto, sender, filepath.Join(t.TempDir(), "refunds.json"))

	res := e.Refund(context.Background(), rawReceipt(t, rec))
	require.True(t, res.OK, res.Message)
	require.Equal(t, StatusPaid, res.Status)
	require.Equal(t, rec.Payment, res.Payment)
	require.Equal(t, 1, sender.Count())
	require.Equal(t, f.payer, sender.Sends[0].To)
	require.Equal(t, "10000", sender.Sends[0].Amount)
	require.Equal(t, paywall.RefundMemo(*rec), sender.Sends[0].Memo)

	again := e.Refund(context.Background(), rawReceipt(t, rec))
	require.True(t, again.OK, again.Message)
	require.Equal(t, StatusPaid, again.Status)
	require.Equal(t, 1, sender.Count(), "the same receipt is not paid twice")
}

func TestRefund_ConcurrentDoubleRefundPaysOnce(t *testing.T) {
	f := newFixture(t)
	rec := f.receipt(http.StatusInternalServerError)
	sender := &MockSender{}
	e := f.engine(t, ModeAuto, sender, filepath.Join(t.TempDir(), "refunds.json"))
	raw := rawReceipt(t, rec)

	var wg sync.WaitGroup
	var paid atomic.Int32
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := e.Refund(context.Background(), raw)
			if res.OK && res.Status == StatusPaid {
				paid.Add(1)
			}
		}()
	}
	wg.Wait()
	require.Equal(t, int32(32), paid.Load(), "every waiter sees the paid claim")
	require.Equal(t, 1, sender.Count())
}

func TestRefund_RestartDoesNotPayAgain(t *testing.T) {
	f := newFixture(t)
	rec := f.receipt(http.StatusBadGateway)
	path := filepath.Join(t.TempDir(), "refunds.json")
	sender := &MockSender{}
	e := f.engine(t, ModeAuto, sender, path)
	res := e.Refund(context.Background(), rawReceipt(t, rec))
	require.True(t, res.OK, res.Message)
	require.Equal(t, 1, sender.Count())

	sender2 := &MockSender{}
	e2 := f.engine(t, ModeAuto, sender2, path)
	again := e2.Refund(context.Background(), rawReceipt(t, rec))
	require.True(t, again.OK, again.Message)
	require.Equal(t, StatusPaid, again.Status)
	require.Equal(t, 0, sender2.Count(), "a restart must not pay the same receipt again")
}

func TestRefund_Non5xxRejected(t *testing.T) {
	f := newFixture(t)
	sender := &MockSender{}
	e := f.engine(t, ModeAuto, sender, "")
	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		rec := f.receipt(status)
		res := e.Refund(context.Background(), rawReceipt(t, rec))
		require.False(t, res.OK)
		require.Equal(t, CodeNotFailed, res.Code)
	}
	require.Equal(t, 0, sender.Count())
}

func TestRefund_TamperedAndForgedRejected(t *testing.T) {
	f := newFixture(t)
	rec := f.receipt(http.StatusBadGateway)
	sender := &MockSender{}
	e := f.engine(t, ModeAuto, sender, "")

	tampered := *rec
	tampered.Status = http.StatusOK
	res := e.Refund(context.Background(), rawReceipt(t, &tampered))
	require.False(t, res.OK)
	require.Equal(t, CodeBadSignature, res.Code)

	forged := *rec
	forged.Amount = "1"
	res = e.Refund(context.Background(), rawReceipt(t, &forged))
	require.False(t, res.OK)
	require.Equal(t, CodeBadSignature, res.Code)

	other := newFixture(t)
	foreign := other.receipt(http.StatusBadGateway)
	res = e.Refund(context.Background(), rawReceipt(t, foreign))
	require.False(t, res.OK)
	require.Equal(t, CodePayeeMismatch, res.Code, "a receipt signed by another seller is not this seller's")
	require.Equal(t, 0, sender.Count())
}

func TestRefund_PayeeMismatchWindowAndPayment(t *testing.T) {
	f := newFixture(t)
	rec := f.receipt(http.StatusBadGateway)
	sender := &MockSender{}
	e := f.engine(t, ModeAuto, sender, "")

	otherPayTo := newFixture(t)
	e.cfg.PayTo = otherPayTo.payTo
	res := e.Refund(context.Background(), rawReceipt(t, rec))
	require.Equal(t, CodePayeeMismatch, res.Code)
	e.cfg.PayTo = f.payTo

	f.now = f.now.Add(DefaultWindow + time.Hour)
	res = e.Refund(context.Background(), rawReceipt(t, rec))
	require.Equal(t, CodeWindowExpired, res.Code)
	f.now = time.Now()

	f.ledger.mu.Lock()
	delete(f.ledger.txs, rec.Payment)
	f.ledger.mu.Unlock()
	res = e.Refund(context.Background(), rawReceipt(t, rec))
	require.Equal(t, CodePayment, res.Code)
	require.Equal(t, 0, sender.Count())
}

func TestRefund_BudgetAndRateLimit(t *testing.T) {
	f := newFixture(t)
	sender := &MockSender{}
	led, err := OpenLedger("")
	require.NoError(t, err)
	e, err := New(Config{
		Enabled: true, PayTo: f.payTo, Network: "aether-1",
		MaxAmount: math.NewInt(50_000), Budget: math.NewInt(15_000),
		RateLimit: 1, RateWindow: time.Hour, Mode: ModeAuto, Ledger: led,
		Lookup: f.ledger.lookup, Sender: sender, Now: func() time.Time { return f.now },
	})
	require.NoError(t, err)

	first := f.receipt(http.StatusBadGateway)
	res := e.Refund(context.Background(), rawReceipt(t, first))
	require.True(t, res.OK, res.Message)

	second := f.receipt(http.StatusBadGateway)
	res = e.Refund(context.Background(), rawReceipt(t, second))
	require.False(t, res.OK)
	require.Equal(t, CodeRateLimit, res.Code)

	e.cfg.RateLimit = 10
	res = e.Refund(context.Background(), rawReceipt(t, second))
	require.False(t, res.OK)
	require.Equal(t, CodeBudget, res.Code)

	over := f.receipt(http.StatusBadGateway)
	over.Amount = "60000"
	// Tampering the amount breaks the signature; cap is checked after verify.
	res = e.Refund(context.Background(), rawReceipt(t, over))
	require.Equal(t, CodeBadSignature, res.Code)

	e.cfg.MaxAmount = math.NewInt(5_000)
	third := f.receipt(http.StatusBadGateway)
	res = e.Refund(context.Background(), rawReceipt(t, third))
	require.Equal(t, CodeAmountCap, res.Code)
	require.Equal(t, 1, sender.Count())
}

func TestRefund_DryRunAndManualQueue(t *testing.T) {
	f := newFixture(t)
	rec := f.receipt(http.StatusBadGateway)
	sender := &MockSender{}
	dry := f.engine(t, ModeDryRun, sender, "")
	res := dry.Refund(context.Background(), rawReceipt(t, rec))
	require.True(t, res.OK, res.Message)
	require.Equal(t, StatusSimulated, res.Status)
	require.Equal(t, 0, sender.Count())

	f2 := newFixture(t)
	rec2 := f2.receipt(http.StatusBadGateway)
	manual := f2.engine(t, ModeManual, sender, "")
	res = manual.Refund(context.Background(), rawReceipt(t, rec2))
	require.True(t, res.OK, res.Message)
	require.Equal(t, StatusQueued, res.Status)
	require.Equal(t, 0, sender.Count())

	approved := manual.Approve(context.Background(), res.ReceiptID)
	require.True(t, approved.OK, approved.Message)
	require.Equal(t, StatusPaid, approved.Status)
	require.Equal(t, 1, sender.Count())
	again := manual.Approve(context.Background(), res.ReceiptID)
	require.True(t, again.OK)
	require.Equal(t, 1, sender.Count())
}

func TestHTTP_DisabledIs404AndEnabledPays(t *testing.T) {
	srv := httptest.NewServer(Handler(nil))
	t.Cleanup(srv.Close)
	resp, err := http.Post(srv.URL, "application/json", bytes.NewReader([]byte(`{}`)))
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)

	f := newFixture(t)
	rec := f.receipt(http.StatusBadGateway)
	sender := &MockSender{}
	e := f.engine(t, ModeAuto, sender, "")
	srv2 := httptest.NewServer(Handler(e))
	t.Cleanup(srv2.Close)
	body, _ := json.Marshal(map[string]any{"receipt": rec})
	resp, err = http.Post(srv2.URL, "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var out Result
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	require.True(t, out.OK)
	require.Equal(t, StatusPaid, out.Status)
}

func TestBundle_Roundtrip(t *testing.T) {
	f := newFixture(t)
	rec := f.receipt(http.StatusBadGateway)
	denial, _ := json.Marshal(Result{OK: false, Code: CodeBudget, Message: "exhausted"})
	b, err := MakeBundle(context.Background(), nil, rawReceipt(t, rec), denial)
	require.NoError(t, err)
	require.Equal(t, BundleKind, b.Kind)
	require.NotEmpty(t, b.BundleID)
	require.True(t, b.Report.FailedPaidCall)

	bz, err := json.Marshal(b)
	require.NoError(t, err)
	got, err := VerifyBundle(context.Background(), nil, bz)
	require.NoError(t, err)
	require.Equal(t, b.BundleID, got.BundleID)

	b2, err := MakeBundle(context.Background(), nil, rawReceipt(t, rec), denial)
	require.NoError(t, err)
	require.Equal(t, b.BundleID, b2.BundleID, "the packet is deterministic")

	ok := f.receipt(http.StatusOK)
	_, err = MakeBundle(context.Background(), nil, rawReceipt(t, ok), nil)
	require.Error(t, err)

	tampered := *b
	tampered.Receipt.Status = 200
	bad, _ := json.Marshal(tampered)
	_, err = VerifyBundle(context.Background(), nil, bad)
	require.Error(t, err)
}

func TestNew_RequiresCaps(t *testing.T) {
	_, err := New(Config{Enabled: true})
	require.Error(t, err)
	led, err := OpenLedger("")
	require.NoError(t, err)
	_, err = New(Config{Enabled: true, Ledger: led, PayTo: "x", Network: "aether-1", Lookup: func(string) (*wallet.TransactionDetail, error) { return nil, nil }})
	require.Error(t, err)
}
