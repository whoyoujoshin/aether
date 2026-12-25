package paywall

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// UptoConfig offers the standard x402 v2 `upto` scheme: a buyer grants
// a capped send allowance once, then pays each request with a signed
// voucher. The paywall verifies the voucher off chain and collects
// accrued amounts in batches. Opt-in; exact and aether-memo are unchanged.
type UptoConfig struct {
	Engine *x402.UptoEngine
}

func (p *Paywall) uptoRequirement() x402.PaymentRequirements {
	timeout := x402.UptoDefaultTimeout
	settle := x402.UptoDefaultSettleEvery
	if e := p.cfg.Upto.Engine; e != nil {
		if e.SettleEvery > 0 {
			settle = int(e.SettleEvery.Seconds())
		}
		return e.Offer(p.cfg.Price, timeout, settle)
	}
	return x402.PaymentRequirements{Scheme: x402.SchemeUpto}
}

func (p *Paywall) serveUpto(w http.ResponseWriter, r *http.Request, pay x402.PaymentPayload, next http.Handler) {
	refuse := func(code, msg string) { p.paymentRequired(w, r, code, msg, "") }
	body, err := io.ReadAll(io.LimitReader(r.Body, maxSignedBody+1))
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}
	if len(body) > maxSignedBody {
		refuse(ErrRequestTooLarge, fmt.Sprintf("signed requests' bodies are limited to %d bytes", maxSignedBody))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))

	eng := p.cfg.Upto.Engine
	req := p.uptoRequirement()
	s := eng.Accept(r.Context(), pay, req, x402.UptoRequest{Host: r.Host, Method: r.Method, Path: r.URL.Path, Body: body})
	if !s.Success {
		refuse(s.ErrorReason, "payment not accepted: "+s.ErrorReason)
		return
	}
	settlement, _ := EncodeHeader(s)
	w.Header().Set(HeaderPaymentResponseV2, settlement)
	bought := paidRequest{scheme: x402.SchemeUpto, payer: s.Payer, payment: s.Transaction, body: body}
	if status := p.serveReceipted(w, r, next, bought); status >= 500 {
		amt, _ := math.NewIntFromString(s.Amount)
		if err := eng.Refund(s.Payer, uptoRequestID(pay), amt); err != nil {
			log.Printf("paywall: refunding upto voucher for %s: %v", s.Payer, err)
		}
	}
}

func uptoRequestID(pay x402.PaymentPayload) string {
	var p x402.UptoPayload
	if json.Unmarshal(pay.Payload, &p) != nil {
		return ""
	}
	return p.RequestID
}

// UptoCollector adapts a pull Collector to x402.UptoCollector.
type UptoCollector struct {
	Inner Collector
}

func (c UptoCollector) SignCollect(from string, amount math.Int, memo string) ([]byte, uint64, error) {
	return c.Inner.SignCollect(from, amount, memo)
}

func (c UptoCollector) Submit(txBytes []byte, sequence uint64) (string, string, error) {
	st, err := c.Inner.Submit(txBytes, sequence)
	if err != nil {
		return "", "", err
	}
	switch st.Status {
	case PayoutConfirmed:
		return x402.UptoCollectConfirmed, st.Log, nil
	case PayoutPending, PayoutSequenceSpent:
		return x402.UptoCollectPending, st.Log, nil
	default:
		return x402.UptoCollectFailed, st.Log, nil
	}
}

// NewUptoEngine builds an engine for this paywall's price and payee.
func NewUptoEngine(chainID, payTo, asset, grantee string, price, maxAmount math.Int, store x402.UptoStore, grants func(string, string) (*wallet.SendGrant, error), keys wallet.AccountKeys, collector x402.UptoCollector, now func() time.Time, settleEvery time.Duration) *x402.UptoEngine {
	return &x402.UptoEngine{
		ChainID: chainID, Store: store, AccountKeys: keys, Grants: grants,
		Grantee: grantee, PayTo: payTo, Asset: asset, MaxAmount: maxAmount, Price: price,
		Now: now, Collector: collector, SettleEvery: settleEvery,
	}
}
