package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/whoyoujoshin/aether/paywall"
)

// A receipt's time is in whole seconds. A buyer provokes a refusal (a
// 403 frees the escrow for another try), retries at once, is served in
// the same second, and then shows the arbiter the first try's receipt.
// The seller's record holds the served try: the buyer is not refunded on
// the record alone (release-desk review, item 1).
func TestCall_ASameSecondRetryIsNotRefundedOnItsFirstTry(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusServiceUnavailable} {
		w := newCallWorld(t)
		w.status = status
		id, o, failed, _ := w.call()
		w.status = 200
		// No time passes: both receipts carry the same second.
		pay, _ := paywall.EncodeEscrowPayment("aether-1", o.Invoice, id, "AB12")
		res, body := w.do(callBody, map[string]string{paywall.HeaderPayment: pay})
		if res.StatusCode != 200 {
			t.Fatalf("the retry answered %d: %s", res.StatusCode, body)
		}
		first, _ := paywall.DecodeReceipt(failed)
		second, _ := paywall.DecodeReceipt(res.Header.Get(paywall.HeaderReceipt))
		if first == nil || second == nil || first.At != second.At {
			t.Fatalf("the two tries should carry one second: %+v %+v", first, second)
		}
		_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id, Receipt: failed})
		wantRefusal(t, err, "no_grounds")
		if len(w.chain.sends) != 0 {
			t.Fatalf("a buyer served on its retry was refunded on the first try's %d", status)
		}
	}
}

// serving writes the seller's record of a call the paywall is serving
// right now, as the paywall does before it asks its upstream.
func (w *callWorld) serving(id uint64, o paywall.EscrowOffer) {
	w.t.Helper()
	e := w.chain.escrows[id]
	rec := paywall.CallRecord{EscrowID: id, Network: "aether-1", PayTo: e.Payee, Payer: e.Payer, Arbiter: e.Arbiter, Terms: e.Terms, ExpiresAt: e.ExpiresAt,
		Invoice: o.Invoice, Method: http.MethodPost, RequestHash: paywall.HashHex([]byte(callBody)), Serving: w.now.Unix()}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(w.callsDir, fmt.Sprintf("%d.json", id)), raw, 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// A call is disputed while the seller is serving it, and the seller's
// service drops out later. The grace is counted from the first read that
// failed, not from the ask that found the call being served, the
// arbiter's own reads cover it, and with no receipt the refund needs the
// buyer's signed claim (release-desk review, item 2).
func TestCall_ACallSeenBeingServedGetsTheWholeGraceWhenItsSellerDropsOut(t *testing.T) {
	w := newCallWorld(t)
	id, o := w.lock()
	w.serving(id, o)
	req := callRequest{EscrowID: id, Offer: o.SignedOffer, Method: http.MethodPost, RequestHash: paywall.HashHex([]byte(callBody))}
	_, _, err := w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "evidence_unavailable")
	if wait := w.svc.store.evidenceWait(callKey(id)); wait == nil || len(wait.URLs) == 0 || wait.Payee != w.seller.address || wait.ID != id {
		t.Fatalf("the serving wait doesn't say where the record is read again: %+v", wait)
	}

	// Twenty minutes on, the seller's service is down.
	w.now = w.now.Add(20 * time.Minute)
	w.down = true
	_, _, err = w.svc.ruleCall(context.Background(), req)
	r := wantRefusal(t, err, "evidence_unavailable")
	if r.Retry != w.now.Add(10*time.Minute).Format(time.RFC3339) {
		t.Fatalf("the grace didn't start at the first failed read: retry %s, now %s", r.Retry, w.now.Format(time.RFC3339))
	}
	// Three asks two minutes apart are not the grace.
	for i := 0; i < 2; i++ {
		w.now = w.now.Add(2 * time.Minute)
		_, _, err = w.svc.ruleCall(context.Background(), req)
		wantRefusal(t, err, "evidence_unavailable")
	}
	if len(w.chain.sends) != 0 {
		t.Fatal("refunded after a four-minute outage")
	}

	// Gone through the whole grace, by the arbiter's own reads.
	for i := 0; i < waitProbes; i++ {
		w.now = w.now.Add(2 * time.Minute)
		w.svc.probeWaits(context.Background())
	}
	// Even then, not without the buyer's claim: the buyer may hold the
	// response, and anyone with the offer can ask.
	_, _, err = w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "no_grounds")
	if _, err := w.svc.precheckCall(context.Background(), req); err == nil {
		t.Fatal("the free check would rule without a claim")
	}
	stranger := req
	stranger.Claim, stranger.Auth = paywall.ClaimNothing, w.claim(id, paywall.ClaimNothing, "", newTestKey(t))
	_, _, err = w.svc.ruleCall(context.Background(), stranger)
	wantRefusal(t, err, "not_buyer")
	if len(w.chain.sends) != 0 {
		t.Fatal("an unreachable seller was refunded against with no claim of the buyer's")
	}
	req.Claim, req.Auth = paywall.ClaimNothing, w.claim(id, paywall.ClaimNothing, "", w.buyer)
	rec, _ := w.wantRuling(req, methodNoReceipt, verdictRefund)
	if c := rec.ruling.Call; c.Record != "unreachable" || c.Claim != paywall.ClaimNothing || c.ClaimProof == "" {
		t.Fatalf("%+v", c)
	}
}

// The arbiter's own reads cover a call first seen being served: a seller
// that answers one of them is not unreachable, and one that fails them
// has its window started by the read, with nobody asking.
func TestCall_ProbesCoverACallSeenBeingServed(t *testing.T) {
	w := newCallWorld(t)
	id, o := w.lock()
	w.serving(id, o)
	req := callRequest{EscrowID: id, Offer: o.SignedOffer, Method: http.MethodPost, RequestHash: paywall.HashHex([]byte(callBody))}
	_, _, err := w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "evidence_unavailable")
	key := callKey(id)
	seen := w.svc.store.evidenceWait(key).Serving

	// Reached, still serving: the wait stays, and so does its first sight.
	w.now = w.now.Add(2 * time.Minute)
	w.svc.probeWaits(context.Background())
	if wait := w.svc.store.evidenceWait(key); wait == nil || wait.Serving != seen || wait.Failed != 0 {
		t.Fatalf("%+v", wait)
	}
	// Down: the probe starts the unreachable window.
	w.down = true
	w.now = w.now.Add(2 * time.Minute)
	w.svc.probeWaits(context.Background())
	wait := w.svc.store.evidenceWait(key)
	if wait == nil || wait.Failed != 1 || wait.First != w.now.Format(time.RFC3339) || wait.Serving != seen {
		t.Fatalf("%+v", wait)
	}
	// Back, and the call has finished (the record is gone here): over.
	w.down = false
	_ = os.Remove(filepath.Join(w.callsDir, fmt.Sprintf("%d.json", id)))
	w.svc.probeWaits(context.Background())
	// Only the first sight of it being served stays, with nothing left to
	// read again.
	if wait := w.svc.store.evidenceWait(key); wait != nil && (len(wait.URLs) != 0 || wait.Failed != 0 || wait.Serving != seen) {
		t.Fatalf("the wait outlived a read that found the call finished: %+v", wait)
	}
}

// A seller can't renew the time its record may say "being served" by
// dropping out and coming back: the window runs from the arbiter's first
// sight of it.
func TestCall_DroppingOutDoesNotRenewTheServingWindow(t *testing.T) {
	w := newCallWorld(t)
	id, o := w.lock()
	w.serving(id, o)
	req := callRequest{EscrowID: id}
	_, _, err := w.svc.ruleCall(context.Background(), req)
	r := wantRefusal(t, err, "evidence_unavailable")
	until := w.now.Add(paywall.PaidRequestTimeout + servingSlack)
	if r.Retry != until.Format(time.RFC3339) {
		t.Fatalf("retry %s", r.Retry)
	}
	withOffer := callRequest{EscrowID: id, Offer: o.SignedOffer, Method: http.MethodPost, RequestHash: paywall.HashHex([]byte(callBody))}
	w.now = w.now.Add(3 * time.Minute)
	w.down = true
	_, _, err = w.svc.ruleCall(context.Background(), withOffer)
	wantRefusal(t, err, "evidence_unavailable")
	w.down = false
	w.now = w.now.Add(time.Minute)
	_, _, err = w.svc.ruleCall(context.Background(), req)
	r = wantRefusal(t, err, "evidence_unavailable")
	if r.Retry != until.Format(time.RFC3339) {
		t.Fatalf("the serving window moved: retry %s, want %s", r.Retry, until.Format(time.RFC3339))
	}
	w.now = until
	w.wantRuling(req, methodNoReceipt, verdictRefund)
}

// A wait cleared between two steps of a ruling (a probe reached the
// seller) is started again by the failed read, never missing: the ruling
// used to dereference nil there (release-desk review, item 5).
func TestCall_AFailedReadOfAClearedWaitStartsItAgain(t *testing.T) {
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	at := callWait{URLs: []string{"http://seller.example/x402/call/7"}, Payee: "aether1seller", ID: 7}
	w, err := st.failedRead("call-7", at, now, 2*time.Minute)
	if err != nil || w == nil || w.Failed != 1 {
		t.Fatalf("%+v %v", w, err)
	}
	st.clearEvidenceWait("call-7")
	later := now.Add(3 * time.Minute)
	w, err = st.failedRead("call-7", at, later, 2*time.Minute)
	if err != nil || w == nil {
		t.Fatalf("a failed read of a cleared wait gave no wait: %+v %v", w, err)
	}
	if w.Failed != 1 || !w.first().Equal(later) || len(w.URLs) != 1 {
		t.Fatalf("%+v", w)
	}

	// And through the ruling itself, with a probe clearing the wait as
	// fast as it can.
	cw := newCallWorld(t)
	id, o, receipt, _ := cw.call()
	cw.down = true
	req := callRequest{EscrowID: id, Receipt: receipt, Offer: o.SignedOffer}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				cw.svc.store.clearEvidenceWait(callKey(id))
			}
		}
	}()
	for i := 0; i < 200; i++ {
		_, _, err := cw.svc.ruleCall(context.Background(), req)
		wantRefusal(t, err, "evidence_unavailable")
	}
	close(stop)
	wg.Wait()
}

// A receipt's time is in whole seconds; the paywall checked the answer's
// freshness against its own clock a moment earlier. An answer dated just
// inside what the paywall allows is not refunded on that rounding
// (release-desk review, item 6).
func TestCall_APromiseKeptAtThePaywallIsKeptAtTheArbiter(t *testing.T) {
	promise := &paywall.AnswerPromise{Fields: []string{"report"}, Freshness: &paywall.AnswerFreshness{Field: "asOf", MaxAgeSeconds: 60}}
	for name, offset := range map[string]time.Duration{
		// 299.6 s ahead of the paywall's clock: within the 5 minutes a
		// clock may be ahead.
		"dated just inside the future bound": 299600 * time.Millisecond,
	} {
		w := newCallWorld(t, func(c *paywall.Config) { c.Promise = promise })
		w.now = w.now.Add(900 * time.Millisecond)
		w.answer = fmt.Sprintf(`{"report":"all good","asOf":%q}`, w.now.Add(offset).UTC().Format(time.RFC3339Nano))
		id, o, receipt, body := w.call()
		if string(body) != w.answer {
			t.Fatalf("%s: the paywall didn't serve it: %s", name, body)
		}
		_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id, Receipt: receipt, Offer: o.SignedOffer})
		wantRefusal(t, err, "no_grounds")
		if len(w.chain.sends) != 0 {
			t.Fatalf("%s: an answer the paywall rightly served was refunded", name)
		}
	}
}

// A seller whose record says "not serving" to one of the arbiter's reads
// and "serving" to the next doesn't get a new serving window: the first
// sight is kept when a read finds the call not being served.
func TestCall_ANotServingReadDoesNotRenewTheServingWindow(t *testing.T) {
	w := newCallWorld(t)
	id, o := w.lock()
	w.serving(id, o)
	req := callRequest{EscrowID: id}
	_, _, err := w.svc.ruleCall(context.Background(), req)
	r := wantRefusal(t, err, "evidence_unavailable")
	until := w.now.Add(paywall.PaidRequestTimeout + servingSlack)
	if r.Retry != until.Format(time.RFC3339) {
		t.Fatalf("retry %s", r.Retry)
	}
	// A probe finds the record no longer saying "being served".
	record := filepath.Join(w.callsDir, fmt.Sprintf("%d.json", id))
	_ = os.Remove(record)
	w.now = w.now.Add(4 * time.Minute)
	w.svc.probeWaits(context.Background())
	// The record says "being served" again, with a fresh time.
	w.now = w.now.Add(4 * time.Minute)
	w.serving(id, o)
	_, _, err = w.svc.ruleCall(context.Background(), req)
	r = wantRefusal(t, err, "evidence_unavailable")
	if r.Retry != until.Format(time.RFC3339) {
		t.Fatalf("the serving window moved: retry %s, want %s", r.Retry, until.Format(time.RFC3339))
	}
}
