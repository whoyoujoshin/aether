package onramp

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/cosmos/cosmos-sdk/types/bech32"
)

func TestValidAetherAddress(t *testing.T) {
	good := mustAddr(t, 1)
	if !ValidAetherAddress(good) {
		t.Fatalf("rejected valid %s", good)
	}
	for _, bad := range []string{"", "cosmos1qqqq", good + "x", "AETHER1" + good[7:], "aether1notanaddress"} {
		if ValidAetherAddress(bad) {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestComputeQuoteAndFee(t *testing.T) {
	price := big.NewRat(1, 2) // 0.50 USDC per AETH
	cents, pay, aeth, fee, err := ComputeQuote(10, price, 150, 7)
	if err != nil {
		t.Fatal(err)
	}
	if cents != 1000 {
		t.Fatalf("cents %d", cents)
	}
	if fee != "0.15" {
		t.Fatalf("fee %s", fee)
	}
	// $9.85 / 0.50 = 19.7 AETH
	if aeth != 19_700_000 {
		t.Fatalf("aeth uaeth %d", aeth)
	}
	if pay != 10_000_000+7 {
		t.Fatalf("pay micros %d", pay)
	}
}

func TestPriceStalenessFallsBackToStatic(t *testing.T) {
	f := NewPriceFeed("0.42", time.Minute)
	f.fetch = func(context.Context) (string, error) { return "", context.DeadlineExceeded }
	f.now = func() time.Time { return time.Unix(1_700_000_000, 0) }
	p, err := f.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != "static" || p.USDCPerAETH != "0.42" {
		t.Fatalf("%+v", p)
	}
}

func TestPriceKeepsLastGoodUntilMaxAge(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := NewPriceFeed("0.42", 2*time.Minute)
	f.now = func() time.Time { return now }
	f.fetch = func(context.Context) (string, error) { return "0.55", nil }
	p, err := f.Current(context.Background())
	if err != nil || p.USDCPerAETH != "0.55" {
		t.Fatalf("%+v %v", p, err)
	}
	now = now.Add(45 * time.Second)
	f.fetch = func(context.Context) (string, error) { return "", context.DeadlineExceeded }
	p, err = f.Current(context.Background())
	if err != nil || p.Source != "osmosis" || !p.Stale {
		t.Fatalf("want stale last good, got %+v %v", p, err)
	}
}

func TestReplayProtection(t *testing.T) {
	st := openTestStore(t)
	if err := st.ClaimPayment("0xabc", "o1"); err != nil {
		t.Fatal(err)
	}
	if err := st.ClaimPayment("0xabc", "o1"); err != nil {
		t.Fatalf("same order should be idempotent: %v", err)
	}
	if err := st.ClaimPayment("0xabc", "o2"); err != ErrReplay {
		t.Fatalf("want replay, got %v", err)
	}
}

func TestCapsAndCircuitBreaker(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	caps := Caps{PerOrderUAETH: 100, PerAddressHourUAETH: 150, PerAddressDayUAETH: 200, GlobalDayUAETH: 250, ReserveUAETH: 50}
	if err := CheckCaps(caps, st, "a", 101, 10_000, now); err == nil {
		t.Fatal("per-order cap should trip")
	}
	if err := CheckCaps(caps, st, "a", 40, 80, now); err == nil {
		t.Fatal("reserve breaker should trip")
	}
	if err := CheckCaps(caps, st, "a", 40, 10_000, now); err != nil {
		t.Fatal(err)
	}
	insertCompleted(t, st, "a", 120, now)
	if err := CheckCaps(caps, st, "a", 40, 10_000, now); err == nil {
		t.Fatal("hourly cap should trip")
	}
}

func TestIdempotentStateMachine(t *testing.T) {
	st := openTestStore(t)
	o := Order{ID: "o1", QuoteID: "q1", Address: mustAddr(t, 2), Rail: "base", State: StateQuoted, CreatedAt: time.Now(), UpdatedAt: time.Now(), QuoteExpiresAt: time.Now().Add(time.Minute)}
	if err := st.InsertOrder(o); err != nil {
		t.Fatal(err)
	}
	got, err := st.Transition("o1", StateQuoted, StatePaymentDetected, Order{BaseTx: "0x1"})
	if err != nil || got.State != StatePaymentDetected {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = st.Transition("o1", StateQuoted, StatePaymentDetected, Order{})
	if err != nil || got.State != StatePaymentDetected {
		t.Fatalf("repeat transition: %+v %v", got, err)
	}
}

func TestWebhookSignatures(t *testing.T) {
	now := time.Now()
	body := []byte(`{"id":"evt_1"}`)
	stripe := SignStripe(body, "whsec_test", now)
	if err := VerifyStripeSignature(body, stripe, "whsec_test", now); err != nil {
		t.Fatal(err)
	}
	if err := VerifyStripeSignature(body, stripe, "wrong", now); err == nil {
		t.Fatal("wrong stripe secret accepted")
	}
	if err := VerifyStripeSignature(body, stripe, "whsec_test", now.Add(10*time.Minute)); err == nil {
		t.Fatal("stale stripe signature accepted")
	}
	cb := SignCoinbaseV0(body, "cbsec", now)
	if err := VerifyCoinbaseSignature(body, cb, http.Header{}, "cbsec", now); err != nil {
		t.Fatal(err)
	}
	if err := VerifyCoinbaseSignature([]byte(`{}`), cb, http.Header{}, "cbsec", now); err == nil {
		t.Fatal("tampered coinbase body accepted")
	}
}

func TestSandboxEndToEnd(t *testing.T) {
	svc, h := sandboxService(t)
	addr := mustAddr(t, 3)
	q := postJSON(t, h, "/api/quote", map[string]any{"address": addr, "usd": 10, "label": "My Agent"})
	quoteID, _ := q["id"].(string)
	if quoteID == "" || q["will_open_account"] != true {
		t.Fatalf("quote %+v", q)
	}
	o := postJSON(t, h, "/api/orders", map[string]any{"quote_id": quoteID, "rail": "sandbox"})
	orderID, _ := o["id"].(string)
	paid := postJSON(t, h, "/api/sandbox/pay", map[string]any{"order_id": orderID})
	if paid["state"] != StateCompleted {
		t.Fatalf("state %v body %+v", paid["state"], paid)
	}
	if paid["aether_tx"] == "" {
		t.Fatal("missing aether tx")
	}
	exists, err := svc.chain.AccountExists(context.Background(), addr)
	if err != nil || !exists {
		t.Fatalf("account not opened: %v %v", exists, err)
	}
	// Replay the same sandbox payment path: already completed, still completed.
	again := postJSON(t, h, "/api/sandbox/pay", map[string]any{"order_id": orderID})
	if again["state"] != StateCompleted {
		t.Fatalf("idempotent pay: %+v", again)
	}
}

func TestHTTPAddressAndStatus(t *testing.T) {
	_, h := sandboxService(t)
	st := getJSON(t, h, "/api/status")
	if st["sandbox"] != true {
		t.Fatalf("%+v", st)
	}
	if _, ok := st["treasury_aeth"]; !ok {
		t.Fatal("status missing treasury")
	}
	addr := mustAddr(t, 4)
	acc := getJSON(t, h, "/api/account?address="+addr)
	if acc["exists"] != false || acc["will_open"] != true {
		t.Fatalf("%+v", acc)
	}
	link := postJSON(t, h, "/api/fund-link", map[string]any{"address": addr, "usd": "10", "label": "My Agent"})
	if link["url"] == "" {
		t.Fatalf("%+v", link)
	}
}

func TestWebhookHTTP(t *testing.T) {
	svc, h := sandboxService(t)
	addr := mustAddr(t, 5)
	q := postJSON(t, h, "/api/quote", map[string]any{"address": addr, "usd": 12})
	o := postJSON(t, h, "/api/orders", map[string]any{"quote_id": q["id"], "rail": "stripe"})
	body, _ := json.Marshal(map[string]any{
		"id": "evt_sandbox", "type": "crypto.onramp_session.updated",
		"data": map[string]any{"object": map[string]any{
			"id": "cos_1", "status": "fulfillment_complete",
			"metadata": map[string]string{"order_id": o["id"].(string)},
		}},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/onramp/stripe/webhook", bytes.NewReader(body))
	req.Header.Set("Stripe-Signature", SignStripe(body, "sandbox-stripe-webhook", time.Now()))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("webhook %d %s", rec.Code, rec.Body.String())
	}
	got, err := svc.GetOrder(o["id"].(string))
	if err != nil || got.State != StateCompleted {
		t.Fatalf("order %+v %v", got, err)
	}

	bad := httptest.NewRequest(http.MethodPost, "/api/onramp/stripe/webhook", bytes.NewReader(body))
	bad.Header.Set("Stripe-Signature", "t=1,v1=00")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, bad)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad sig status %d", rec.Code)
	}
}

func sandboxService(t *testing.T) (*Service, http.Handler) {
	t.Helper()
	st := openTestStore(t)
	chain := NewSandboxChain(0)
	prices := NewPriceFeed("0.50", time.Minute)
	prices.fetch = func(context.Context) (string, error) { return "0.50", nil }
	ver := NewSandboxVerifier()
	rails := NewRails(RailConfig{Sandbox: true, BasePayTo: "0x0000000000000000000000000000000000000a37"})
	svc := NewService(st, chain, prices, ver, rails, QuoteConfig{FeeBps: 150, MinUSD: 5, MaxUSD: 500, TTL: 5 * time.Minute}, Caps{}, rails.cfg.BasePayTo, true)
	return svc, NewServer(svc, "", "http://onramp.test").Handler()
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func insertCompleted(t *testing.T, st *Store, addr string, uaeth int64, at time.Time) {
	t.Helper()
	o := Order{ID: newID("o"), QuoteID: newID("q"), Address: addr, Rail: "base", State: StateCompleted, AETHUaeth: uaeth, CreatedAt: at, UpdatedAt: at, QuoteExpiresAt: at}
	if err := st.InsertOrder(o); err != nil {
		t.Fatal(err)
	}
}

func mustAddr(t *testing.T, n byte) string {
	t.Helper()
	bz := make([]byte, 32)
	bz[31] = n
	s, err := bech32.ConvertAndEncode("aether", bz)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func postJSON(t *testing.T, h http.Handler, path string, body any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func getJSON(t *testing.T, h http.Handler, path string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
