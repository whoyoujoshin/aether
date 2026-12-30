package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

type testKey struct {
	sk      *mldsa.PrivKey
	address string
}

func newTestKey(t *testing.T) testKey {
	t.Helper()
	sk, err := mldsa.GenPrivKey()
	if err != nil {
		t.Fatal(err)
	}
	return testKey{sk: sk, address: sdk.AccAddress(sk.PubKey().Address()).String()}
}

func (k testKey) sign(msg []byte) ([]byte, []byte, error) {
	sig, err := k.sk.Sign(msg)
	return sig, k.sk.PubKey().Bytes(), err
}

// callWorld is a real paywall selling escrowed calls, the chain's
// escrows, and an arbiter that reads the paywall's records over HTTP.
type callWorld struct {
	t                      *testing.T
	seller, buyer, arbiter testKey
	chain                  *fakeChain
	judge                  *fakeJudge
	svc                    *service
	srv                    *httptest.Server
	callsDir               string
	now                    time.Time
	status                 int
	answer                 string
	listed                 bool
	down                   bool // the seller's service can't be reached
	notarized              bool // the fake notary's receipts check out
	next                   uint64
}

const callBody = `{"address":"aether1example"}`

func newCallWorld(t *testing.T, change ...func(*paywall.Config)) *callWorld {
	t.Helper()
	w := &callWorld{t: t, seller: newTestKey(t), buyer: newTestKey(t), arbiter: newTestKey(t), chain: newFakeChain(),
		now: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC), status: 200, answer: `{"report":"all good"}`, listed: true, notarized: true,
		judge: &fakeJudge{j: Judgment{Verdict: verdictRefund, Reasons: "The response is not a report.", Model: "claude-opus-5-5"}}}
	w.chain.addr = w.arbiter.address
	w.callsDir = t.TempDir()
	calls, err := paywall.OpenCallStore(w.callsDir)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	w.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if w.down {
			http.Error(rw, "bad gateway", http.StatusBadGateway)
			return
		}
		mux.ServeHTTP(rw, r)
	}))
	cfg := paywall.Config{
		PublicURL: "http://" + w.srv.Listener.Addr().String(),
		PayTo:     w.seller.address, Price: math.NewInt(20_000_000), Network: "aether-1",
		Lookup:   func(string) (*wallet.TransactionDetail, error) { return nil, wallet.ErrTransactionNotFound },
		Now:      func() time.Time { return w.now },
		Receipts: &paywall.ReceiptConfig{Sign: w.seller.sign},
		Escrow: &paywall.EscrowConfig{Arbiters: []string{w.arbiter.address}, Calls: calls, Notary: fakeCallNotary{},
			Lookup: func(ctx context.Context, id uint64) (*escrow.Escrow, error) { return w.chain.Escrow(ctx, id) }},
	}
	for _, c := range change {
		c(&cfg)
	}
	pw, err := paywall.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	paid := pw.Middleware(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(w.status)
		fmt.Fprint(rw, w.answer)
	}))
	mux.Handle(paywall.CallPathPrefix, pw.CallHandler())
	mux.Handle(paywall.ManifestPath, pw.ManifestHandler("Address report", "A report on an Aether address: its balance and history."))
	mux.Handle("/", paid)
	w.srv.Start()
	t.Cleanup(w.srv.Close)
	pwTend := func() { pw.TendCalls(context.Background()) }

	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w.svc = &service{chain: w.chain, store: st, judge: w.judge, now: func() time.Time { return w.now }, maxJudgeBytes: 64 << 10, confirmWait: time.Second}
	w.svc.calls = &callDeps{
		keys: nil, grace: 10 * time.Minute, notarizeWithin: 15 * time.Minute,
		listings: func(ctx context.Context) ([]directory.Listing, error) {
			if !w.listed || w.down {
				return nil, nil
			}
			var m paywall.Manifest
			res, err := http.Get(w.srv.URL + paywall.ManifestPath)
			if err != nil {
				return nil, err
			}
			defer res.Body.Close()
			if err := json.NewDecoder(res.Body).Decode(&m); err != nil {
				return nil, err
			}
			return []directory.Listing{{Announcement: directory.Announcement{URL: w.srv.URL, Announcer: w.seller.address}, Manifest: m}}, nil
		},
		notarized: func(r notary.Receipt) notary.Result {
			return notary.Result{Valid: w.notarized, Time: w.now.Add(10 * time.Second).Format(time.RFC3339)}
		},
		read: func(ctx context.Context, callURL, payTo string, id uint64) (*paywall.CallView, error) {
			pwTend() // the paywall's own loop would have notarized by now
			auth, err := paywall.EncodeCallAuth("aether-1", payTo, id, w.arbiter.address, w.now.Unix(), w.arbiter.sign)
			if err != nil {
				return nil, err
			}
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, callURL, nil)
			req.Header.Set(paywall.HeaderCallAuth, auth)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				return nil, err
			}
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			switch res.StatusCode {
			case http.StatusOK:
				var v paywall.CallView
				return &v, json.Unmarshal(b, &v)
			case http.StatusNotFound:
				if strings.Contains(string(b), "no_call") {
					return nil, nil
				}
			}
			return nil, fmt.Errorf("HTTP %d", res.StatusCode)
		},
	}
	return w
}

type fakeCallNotary struct{}

func (fakeCallNotary) Notarize(_ context.Context, hash string) (*notary.Receipt, error) {
	return &notary.Receipt{Version: 1, Hash: hash, Notary: "notary", TxHash: "AA"}, nil
}

func (w *callWorld) do(body string, hdr map[string]string) (*http.Response, []byte) {
	w.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, w.srv.URL+"/report", bytes.NewReader([]byte(body)))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, b
}

// lock asks for the offer and opens the escrow a careful buyer would.
func (w *callWorld) lock() (uint64, paywall.EscrowOffer) {
	w.t.Helper()
	res, raw := w.do(callBody, nil)
	if res.StatusCode != http.StatusPaymentRequired {
		w.t.Fatalf("want a 402, got %d", res.StatusCode)
	}
	var pr paywall.PaymentRequired
	if err := json.Unmarshal(raw, &pr); err != nil {
		w.t.Fatal(err)
	}
	for _, a := range pr.Accepts {
		if a.Scheme != paywall.SchemeEscrow {
			continue
		}
		o, err := paywall.ReadEscrowOffer(a)
		if err != nil {
			w.t.Fatal(err)
		}
		w.next++
		id := 40 + w.next
		w.chain.escrows[id] = &escrow.Escrow{Id: id, Payer: w.buyer.address, Payee: o.PayTo, Arbiter: o.Arbiters[0],
			Amount: sdk.NewCoins(sdk.NewCoin(o.Denom, o.Price)), ExpiresAt: o.ExpiresAt(w.now).Unix(), OnExpiry: escrow.ON_EXPIRY_RELEASE,
			Terms: paywall.CallTerms(o.Invoice, http.MethodPost, paywall.HashHex([]byte(callBody)))}
		return id, o
	}
	w.t.Fatal("no aether-escrow offer")
	return 0, paywall.EscrowOffer{}
}

// call locks an escrow and presents it: the receipt header and the body
// the buyer got.
func (w *callWorld) call() (id uint64, o paywall.EscrowOffer, receipt string, body []byte) {
	w.t.Helper()
	id, o = w.lock()
	pay, err := paywall.EncodeEscrowPayment("aether-1", o.Invoice, id, "AB12")
	if err != nil {
		w.t.Fatal(err)
	}
	res, body := w.do(callBody, map[string]string{paywall.HeaderPayment: pay})
	if res.StatusCode != w.status {
		w.t.Fatalf("the paid call answered %d: %s", res.StatusCode, body)
	}
	return id, o, res.Header.Get(paywall.HeaderReceipt), body
}

func (w *callWorld) claim(id uint64, claim, detail string, by testKey) string {
	w.t.Helper()
	auth, err := paywall.EncodeCallClaim("aether-1", w.arbiter.address, id, by.address, claim, detail, w.now.Unix(), by.sign)
	if err != nil {
		w.t.Fatal(err)
	}
	return auth
}

func wantRefusal(t *testing.T, err error, code string) *refusal {
	t.Helper()
	var r *refusal
	if !errors.As(err, &r) || r.Code != code {
		t.Fatalf("want refusal %s, got %v", code, err)
	}
	return r
}

func (w *callWorld) wantRuling(req callRequest, method, verdict string) (*record, *callAnswer) {
	w.t.Helper()
	rec, ans, err := w.svc.ruleCall(context.Background(), req)
	if err != nil {
		w.t.Fatalf("want a %s (%s), got %v", verdict, method, err)
	}
	if rec.ruling.Method != method || rec.ruling.Verdict != verdict {
		w.t.Fatalf("want a %s (%s), got %s (%s): %s", verdict, method, rec.ruling.Verdict, rec.ruling.Method, rec.ruling.Reasons)
	}
	sent := w.chain.sends[len(w.chain.sends)-1]
	if sent.release != (verdict == verdictRelease) || sent.memo != memoFor(callKey(req.EscrowID), rec.Hash) {
		w.t.Fatalf("the settlement sent was %+v", sent)
	}
	if w.judge.calls != 0 && method != methodModel {
		w.t.Fatalf("the model was asked for a %s ruling", method)
	}
	return rec, ans
}

func TestCall_AnHonestCallIsNotRefundedOnTheRecord(t *testing.T) {
	w := newCallWorld(t)
	id, _, _, _ := w.call()
	_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id})
	wantRefusal(t, err, "no_grounds")
	if len(w.chain.sends) != 0 {
		t.Fatal("something was settled")
	}
	if m, err := w.svc.precheckCall(context.Background(), callRequest{EscrowID: id, Claim: paywall.ClaimNothing, Auth: w.claim(id, paywall.ClaimNothing, "", w.buyer)}); err != nil || m != methodDelivered {
		t.Fatalf("precheck: %s, %v", m, err)
	}
}

func TestCall_GotNothingIsReleasedAndTheResponseHandedOver(t *testing.T) {
	// Pinned by the notary: the buyer shows no receipt at all.
	w := newCallWorld(t)
	id, _, _, body := w.call()
	rec, ans := w.wantRuling(callRequest{EscrowID: id, Claim: paywall.ClaimNothing, Auth: w.claim(id, paywall.ClaimNothing, "", w.buyer)}, methodDelivered, verdictRelease)
	got, _ := base64.StdEncoding.DecodeString(ans.Response)
	if string(got) != string(body) || rec.ruling.Call.Pinned != pinnedByNotary || rec.ruling.JobID != callKey(id) {
		t.Fatalf("handed over %q, pinned by %q", got, rec.ruling.Call.Pinned)
	}
	// One ruling a call.
	_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id})
	wantRefusal(t, err, "already_ruled")

	// Pinned by the buyer's own copy, where nothing was notarized.
	w = newCallWorld(t)
	w.notarized = false
	id, _, receipt, _ := w.call()
	rec, _ = w.wantRuling(callRequest{EscrowID: id, Receipt: receipt, Claim: paywall.ClaimNothing, Auth: w.claim(id, paywall.ClaimNothing, "", w.buyer)}, methodDelivered, verdictRelease)
	if rec.ruling.Call.Pinned != pinnedByBuyer {
		t.Fatalf("pinned by %q", rec.ruling.Call.Pinned)
	}

	// Pinned by nothing: the seller's record is its word alone.
	w = newCallWorld(t)
	w.notarized = false
	id, _, _, _ = w.call()
	w.wantRuling(callRequest{EscrowID: id, Claim: paywall.ClaimNothing, Auth: w.claim(id, paywall.ClaimNothing, "", w.buyer)}, methodUnpinned, verdictRefund)
}

func TestCall_AClaimIsTheBuyersAlone(t *testing.T) {
	w := newCallWorld(t)
	id, _, _, _ := w.call()
	stranger := newTestKey(t)
	for name, auth := range map[string]string{
		"unsigned":         "",
		"a stranger's":     w.claim(id, paywall.ClaimNothing, "", stranger),
		"the seller's":     w.claim(id, paywall.ClaimNothing, "", w.seller),
		"another claim":    w.claim(id, paywall.ClaimBad, "", w.buyer),
		"another escrow's": w.claim(id+1, paywall.ClaimNothing, "", w.buyer),
	} {
		_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id, Claim: paywall.ClaimNothing, Auth: auth})
		if r := wantRefusal(t, err, "not_buyer"); r.HTTP != http.StatusForbidden {
			t.Fatalf("%s: %v", name, r)
		}
	}
	// A signed read of the seller's record is not a claim.
	read, _ := paywall.EncodeCallAuth("aether-1", w.seller.address, id, w.buyer.address, w.now.Unix(), w.buyer.sign)
	_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id, Claim: paywall.ClaimNothing, Auth: read})
	wantRefusal(t, err, "not_buyer")
	if len(w.chain.sends) != 0 {
		t.Fatal("something was settled")
	}
}

func TestCall_AServerErrorIsRefunded(t *testing.T) {
	w := newCallWorld(t)
	w.status = 503
	id, _, _, _ := w.call()
	rec, _ := w.wantRuling(callRequest{EscrowID: id}, methodServerError, verdictRefund)
	if rec.ruling.Call.Status != 503 || rec.ruling.Call.Consent != consentReceipt {
		t.Fatalf("%+v", rec.ruling.Call)
	}
}

func TestCall_ATamperedOrDroppedResponseIsRefunded(t *testing.T) {
	w := newCallWorld(t)
	id, _, _, _ := w.call()
	if err := os.WriteFile(filepath.Join(w.callsDir, fmt.Sprintf("%d.body", id)), []byte(`{"report":"a better answer, written later"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, _ := w.wantRuling(callRequest{EscrowID: id}, methodHashMismatch, verdictRefund)
	if rec.ruling.Call.StoredHash == rec.ruling.Call.ResponseHash {
		t.Fatal("the hashes match")
	}

	w = newCallWorld(t)
	id, _, _, _ = w.call()
	if err := os.Remove(filepath.Join(w.callsDir, fmt.Sprintf("%d.body", id))); err != nil {
		t.Fatal(err)
	}
	w.wantRuling(callRequest{EscrowID: id}, methodNoResponse, verdictRefund)
}

func TestCall_NoReceiptIsRefundedOnlyWhereTheSellerAgreed(t *testing.T) {
	// Listed with this arbiter, never served, and nothing signed for the
	// escrow: a listing alone is no consent (anyone can open an escrow
	// to a listed seller). With the seller's signed offer it is refunded.
	w := newCallWorld(t)
	id, lo := w.lock()
	_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id})
	wantRefusal(t, err, "call_unchecked")
	rec, _ := w.wantRuling(callRequest{EscrowID: id, Offer: lo.SignedOffer, Method: http.MethodPost, RequestHash: paywall.HashHex([]byte(callBody))}, methodNoReceipt, verdictRefund)
	if rec.ruling.Call.Consent != consentOffer || rec.ruling.Call.Record != "none" {
		t.Fatalf("%+v", rec.ruling.Call)
	}

	// Not listed, and nothing signed: anyone can open an escrow that pays
	// a seller and names this arbiter.
	w = newCallWorld(t)
	w.listed = false
	id, o := w.lock()
	_, _, err = w.svc.ruleCall(context.Background(), callRequest{EscrowID: id})
	wantRefusal(t, err, "call_unchecked")
	// The seller's signed offer is for another request: still nothing.
	_, _, err = w.svc.ruleCall(context.Background(), callRequest{EscrowID: id, Offer: o.SignedOffer, Method: http.MethodPost, Request: `{"address":"another"}`})
	wantRefusal(t, err, "call_unchecked")
	// Tied to this escrow by the request it names, the offer is consent.
	rec, _ = w.wantRuling(callRequest{EscrowID: id, Offer: o.SignedOffer, Method: http.MethodPost, RequestHash: paywall.HashHex([]byte(callBody))}, methodNoReceipt, verdictRefund)
	if rec.ruling.Call.Consent != consentOffer {
		t.Fatalf("%+v", rec.ruling.Call)
	}

	// An escrow someone made up, paying a seller that sells no escrowed
	// calls to anyone.
	w = newCallWorld(t)
	w.listed = false
	w.chain.escrows[9] = &escrow.Escrow{Id: 9, Payer: w.buyer.address, Payee: w.seller.address, Arbiter: w.arbiter.address,
		Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)), Terms: paywall.CallTerms("made-up", "GET", paywall.HashHex(nil))}
	_, _, err = w.svc.ruleCall(context.Background(), callRequest{EscrowID: 9, Claim: paywall.ClaimNothing, Auth: w.claim(9, paywall.ClaimNothing, "", w.buyer)})
	wantRefusal(t, err, "call_unchecked")
	// Another seller's offer is no consent of this one.
	other := newCallWorld(t)
	_, oo := other.lock()
	_, _, err = w.svc.ruleCall(context.Background(), callRequest{EscrowID: 9, Offer: oo.SignedOffer})
	wantRefusal(t, err, "bad_offer")
	if len(w.chain.sends) != 0 {
		t.Fatal("something was settled")
	}
}

func TestCall_ABadAnswerGoesToTheModel(t *testing.T) {
	w := newCallWorld(t)
	w.answer = `{"report":"lorem ipsum"}`
	id, _, receipt, _ := w.call()
	req := callRequest{EscrowID: id, Receipt: receipt, Claim: paywall.ClaimBad, Detail: "it is filler, not a report", Request: callBody}
	req.Auth = w.claim(id, paywall.ClaimBad, req.Detail, w.buyer)
	if m, err := w.svc.precheckCall(context.Background(), req); err != nil || m != methodModel || w.judge.calls != 0 {
		t.Fatalf("precheck: %s, %v, %d asks", m, err, w.judge.calls)
	}
	rec, _ := w.wantRuling(req, methodModel, verdictRefund)
	if w.judge.calls != 1 || rec.ruling.Model == "" || rec.ruling.Call.Claim != paywall.ClaimBad {
		t.Fatalf("%d asks, %+v", w.judge.calls, rec.ruling)
	}

	// A good answer a nuisance buyer disputes: the model releases it.
	w = newCallWorld(t)
	w.judge.j = Judgment{Verdict: verdictRelease, Reasons: "It is the report the listing describes.", Model: "claude-opus-5-5"}
	id, _, receipt, _ = w.call()
	req = callRequest{EscrowID: id, Receipt: receipt, Claim: paywall.ClaimBad, Detail: "I wanted more"}
	req.Auth = w.claim(id, paywall.ClaimBad, req.Detail, w.buyer)
	w.wantRuling(req, methodModel, verdictRelease)

	// The request body, if given, is the one the receipt commits to.
	w = newCallWorld(t)
	id, _, receipt, _ = w.call()
	req = callRequest{EscrowID: id, Receipt: receipt, Claim: paywall.ClaimBad, Request: `{"address":"not what was sent"}`}
	req.Auth = w.claim(id, paywall.ClaimBad, "", w.buyer)
	_, _, err := w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "bad_request")
}

func TestCall_AnUnreachableSellerGetsAWhile(t *testing.T) {
	w := newCallWorld(t)
	id, o, receipt, _ := w.call()
	w.down = true
	// The offer says where the record is, so the arbiter can read it again.
	req := callRequest{EscrowID: id, Receipt: receipt, Offer: o.SignedOffer}
	_, _, err := w.svc.ruleCall(context.Background(), req)
	r := wantRefusal(t, err, "evidence_unavailable")
	if r.Retry != w.now.Add(10*time.Minute).Format(time.RFC3339) {
		t.Fatalf("retry %s", r.Retry)
	}
	w.now = w.now.Add(9 * time.Minute)
	_, _, err = w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "evidence_unavailable")
	// Back in time: its record decides (here, nothing to refund).
	w.down = false
	_, _, err = w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "no_grounds")

	// Down again two minutes later. It was up in between, so being down
	// at the two ends of the grace is not being unreachable: the grace
	// starts over (review finding 2).
	w.down = true
	w.now = w.now.Add(2 * time.Minute)
	claimed := req
	claimed.Claim = paywall.ClaimNothing
	claimed.Auth = w.claim(id, paywall.ClaimNothing, "", w.buyer)
	_, _, err = w.svc.ruleCall(context.Background(), claimed)
	r = wantRefusal(t, err, "evidence_unavailable")
	if r.Retry != w.now.Add(10*time.Minute).Format(time.RFC3339) {
		t.Fatalf("the grace didn't start over: retry %s", r.Retry)
	}

	// Gone for good: the arbiter's own reads through the grace all fail.
	for i := 0; i < waitProbes; i++ {
		w.now = w.now.Add(2 * time.Minute)
		w.svc.probeWaits(context.Background())
	}
	w.now = w.now.Add(time.Minute)
	// The seller signed that it served the call. That its record can't
	// be read refunds nothing by itself: anyone can ask for a ruling.
	_, _, err = w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "no_grounds")
	if len(w.chain.sends) != 0 {
		t.Fatal("an unreachable seller was refunded against with no claim")
	}
	// On the buyer's signed claim, it is: the seller can't show what it
	// answered.
	claimed.Auth = w.claim(id, paywall.ClaimNothing, "", w.buyer)
	rec, _ := w.wantRuling(claimed, methodNoResponse, verdictRefund)
	if rec.ruling.Call.Record != "unreachable" || rec.ruling.Call.ReceiptFrom != "buyer" || rec.ruling.Call.Claim != paywall.ClaimNothing {
		t.Fatalf("%+v", rec.ruling.Call)
	}
}

// A seller that was down at the first ask and is down again when the
// grace ends, but answered the arbiter's reads in between, is not ruled
// against (review finding 2).
func TestCall_DownAtBothEndsOfTheGraceIsNotUnreachable(t *testing.T) {
	w := newCallWorld(t)
	id, o, receipt, _ := w.call()
	req := callRequest{EscrowID: id, Receipt: receipt, Offer: o.SignedOffer, Claim: paywall.ClaimNothing}
	sign := func() { req.Auth = w.claim(id, paywall.ClaimNothing, "", w.buyer) }
	w.down = true
	sign()
	_, _, err := w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "evidence_unavailable")
	w.down = false
	w.now = w.now.Add(4 * time.Minute)
	w.svc.probeWaits(context.Background()) // the arbiter's read works
	w.down = true
	w.now = w.now.Add(7 * time.Minute)
	sign()
	_, _, err = w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "evidence_unavailable")
	if len(w.chain.sends) != 0 {
		t.Fatal("ruled against a seller that was reachable during the grace")
	}

	// Past the grace, but the arbiter's own reads didn't happen (it was
	// down itself): two asks are not enough.
	w = newCallWorld(t)
	id, o, receipt, _ = w.call()
	req = callRequest{EscrowID: id, Receipt: receipt, Offer: o.SignedOffer, Claim: paywall.ClaimNothing}
	w.down = true
	sign()
	_, _, err = w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "evidence_unavailable")
	w.now = w.now.Add(11 * time.Minute)
	sign()
	_, _, err = w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "evidence_unavailable")
	// The waits survive a restart, with their counts.
	st, err := openStore(w.svc.store.dir)
	if err != nil || st.evidenceWait(callKey(id)) == nil || st.evidenceWait(callKey(id)).Failed != 2 {
		t.Fatalf("reload: %v, %+v", err, st.evidenceWait(callKey(id)))
	}
}

// resign replaces the receipt in the seller's record of call id with one
// the seller signs now for another response: what a seller that wants a
// better answer judged would do.
func (w *callWorld) resign(id uint64, status int, response string) string {
	w.t.Helper()
	path := filepath.Join(w.callsDir, fmt.Sprintf("%d.json", id))
	raw, err := os.ReadFile(path)
	if err != nil {
		w.t.Fatal(err)
	}
	var rec paywall.CallRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		w.t.Fatal(err)
	}
	old, err := paywall.DecodeReceipt(rec.Receipt)
	if err != nil {
		w.t.Fatal(err)
	}
	r := *old
	r.Status, r.ResponseHash, r.At = status, paywall.HashHex([]byte(response)), w.now.Unix()
	sig, pub, err := w.seller.sign(paywall.ReceiptSigningMessage(r))
	if err != nil {
		w.t.Fatal(err)
	}
	r.Signer, r.Signature = base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(sig)
	header, err := paywall.EncodeHeader(r)
	if err != nil {
		w.t.Fatal(err)
	}
	rec.Receipt, rec.ReceiptHash, rec.Status, rec.ResponseHash, rec.Notarization = header, paywall.ReceiptHeaderHash(header), status, r.ResponseHash, nil
	out, _ := json.Marshal(rec)
	if err := os.WriteFile(path, out, 0o600); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.callsDir, fmt.Sprintf("%d.body", id)), []byte(response), 0o600); err != nil {
		w.t.Fatal(err)
	}
	return header
}

// A seller can sign a second receipt for an escrow whenever it likes,
// with a better response, and have it notarized at once. The buyer's
// receipt for the response it got is the one ruled on (review finding 1).
func TestCall_ASellersLaterReceiptDoesNotReplaceTheBuyers(t *testing.T) {
	w := newCallWorld(t)
	w.judge.j = Judgment{Verdict: verdictRelease, Reasons: "It is the report the listing describes.", Model: "claude-opus-5-5"}
	w.answer = `{"report":"lorem ipsum"}`
	id, _, receipt, _ := w.call()
	w.now = w.now.Add(time.Minute)
	w.resign(id, 200, `{"report":"a full and careful report, written after the complaint"}`)
	req := callRequest{EscrowID: id, Receipt: receipt, Claim: paywall.ClaimBad, Detail: "it is filler, not a report"}
	req.Auth = w.claim(id, paywall.ClaimBad, req.Detail, w.buyer)
	rec, _ := w.wantRuling(req, methodHashMismatch, verdictRefund)
	if w.judge.calls != 0 {
		t.Fatal("the model judged the response the seller wrote later")
	}
	if c := rec.ruling.Call; c.ReceiptFrom != "buyer" || c.Receipt != receipt {
		t.Fatalf("ruled on the receipt from %s", c.ReceiptFrom)
	}

	// The retry case stays: the buyer's copy is of a failed try, and the
	// seller's record holds the later, served one.
	w = newCallWorld(t)
	w.status = 503
	id, o, failed, _ := w.call()
	w.status = 200
	w.now = w.now.Add(time.Minute)
	pay, _ := paywall.EncodeEscrowPayment("aether-1", o.Invoice, id, "AB12")
	if res, body := w.do(callBody, map[string]string{paywall.HeaderPayment: pay}); res.StatusCode != 200 {
		t.Fatalf("the retry answered %d: %s", res.StatusCode, body)
	}
	_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id, Receipt: failed})
	wantRefusal(t, err, "no_grounds")
	if len(w.chain.sends) != 0 {
		t.Fatal("a retried call was refunded on its first try's receipt")
	}
	// And a seller's later receipt for a failure doesn't undo a served
	// response either way: the buyer's served receipt is still the one.
	w = newCallWorld(t)
	id, _, receipt, _ = w.call()
	_, _, err = w.svc.ruleCall(context.Background(), callRequest{EscrowID: id, Receipt: receipt})
	wantRefusal(t, err, "no_grounds")
}

// Anyone can open an escrow to a listed seller that names its arbiter,
// with made-up call terms. The seller's service knows no such call, and
// nothing the seller signed ties it to the escrow: no ruling, so no
// refund on the seller's record (review finding 3).
func TestCall_AListingAloneIsNoConsentToAnUnknownEscrow(t *testing.T) {
	w := newCallWorld(t)
	stranger := newTestKey(t)
	w.chain.escrows[9] = &escrow.Escrow{Id: 9, Payer: stranger.address, Payee: w.seller.address, Arbiter: w.arbiter.address,
		Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)), Terms: paywall.CallTerms("made-up", "GET", paywall.HashHex(nil))}
	for _, req := range []callRequest{
		{EscrowID: 9},
		{EscrowID: 9, Claim: paywall.ClaimNothing, Auth: w.claim(9, paywall.ClaimNothing, "", stranger)},
	} {
		_, _, err := w.svc.ruleCall(context.Background(), req)
		wantRefusal(t, err, "call_unchecked")
		if _, err := w.svc.precheckCall(context.Background(), req); err == nil {
			t.Fatal("the free check would rule")
		}
	}
	// Nor while the seller can't be reached: no wait is even started.
	w.down, w.listed = true, true
	_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: 9})
	wantRefusal(t, err, "call_unchecked")
	if len(w.chain.sends) != 0 || w.svc.store.evidenceWait(callKey(9)) != nil {
		t.Fatal("something was settled or waited on")
	}
}

// A call the seller's service is still serving is not ruled on: the
// response and the receipt may yet come (review finding 4). One still
// unanswered after the longest a paywall serves a request for is.
func TestCall_ACallBeingServedIsNotRuledOn(t *testing.T) {
	w := newCallWorld(t)
	id, o := w.lock()
	e := w.chain.escrows[id]
	rec := paywall.CallRecord{EscrowID: id, Network: "aether-1", PayTo: e.Payee, Payer: e.Payer, Arbiter: e.Arbiter, Terms: e.Terms, ExpiresAt: e.ExpiresAt,
		Invoice: o.Invoice, Method: http.MethodPost, RequestHash: paywall.HashHex([]byte(callBody)), Serving: w.now.Unix()}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(w.callsDir, fmt.Sprintf("%d.json", id)), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	req := callRequest{EscrowID: id}
	if _, err := w.svc.precheckCall(context.Background(), req); err == nil {
		t.Fatal("the free check would rule")
	}
	_, _, err := w.svc.ruleCall(context.Background(), req)
	r := wantRefusal(t, err, "evidence_unavailable")
	until := w.now.Add(paywall.PaidRequestTimeout + servingSlack)
	if r.Retry != until.Format(time.RFC3339) {
		t.Fatalf("retry %s", r.Retry)
	}
	w.now = until.Add(-time.Second)
	// The seller can't stretch the wait by moving its own mark.
	rec.Serving = w.now.Unix()
	raw, _ = json.Marshal(rec)
	_ = os.WriteFile(filepath.Join(w.callsDir, fmt.Sprintf("%d.json", id)), raw, 0o600)
	_, _, err = w.svc.ruleCall(context.Background(), req)
	wantRefusal(t, err, "evidence_unavailable")
	if len(w.chain.sends) != 0 {
		t.Fatal("a call being served was settled")
	}
	w.now = until
	got, _ := w.wantRuling(req, methodNoReceipt, verdictRefund)
	if got.ruling.Call.Record != "read" || got.ruling.Call.Consent != consentListing {
		t.Fatalf("%+v", got.ruling.Call)
	}
}

// What the paywall counts as not served (and frees the escrow for), the
// arbiter refunds: a 403 as well as a 5xx (review finding 5).
func TestCall_ARefusedCallIsRefunded(t *testing.T) {
	w := newCallWorld(t)
	w.status = 403
	id, _, _, _ := w.call()
	rec, _ := w.wantRuling(callRequest{EscrowID: id}, methodRefused, verdictRefund)
	if rec.ruling.Call.Status != 403 {
		t.Fatalf("%+v", rec.ruling.Call)
	}
	// A 4xx that the paywall counts as served is not.
	w = newCallWorld(t)
	w.status = 404
	id, _, _, _ = w.call()
	_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id})
	wantRefusal(t, err, "no_grounds")
}

func TestCall_OnlyCallEscrowsNamingThisArbiter(t *testing.T) {
	w := newCallWorld(t)
	id, _, _, _ := w.call()
	w.chain.escrows[id].Arbiter = newTestKey(t).address
	_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id})
	wantRefusal(t, err, "not_arbiter")
	w.chain.escrows[77] = &escrow.Escrow{Id: 77, Payer: w.buyer.address, Payee: w.seller.address, Arbiter: w.arbiter.address, Terms: "job:0123456789abcdef"}
	_, _, err = w.svc.ruleCall(context.Background(), callRequest{EscrowID: 77})
	wantRefusal(t, err, "not_a_call")
	_, _, err = w.svc.ruleCall(context.Background(), callRequest{EscrowID: 12345})
	wantRefusal(t, err, "settled")
	// A receipt for another escrow isn't this call's.
	id2, _, receipt2, _ := w.call()
	w.chain.escrows[id].Arbiter = w.arbiter.address
	_, _, err = w.svc.ruleCall(context.Background(), callRequest{EscrowID: id, Receipt: receipt2})
	wantRefusal(t, err, "bad_receipt")
	_ = id2
}

func TestCall_HTTP(t *testing.T) {
	w := newCallWorld(t)
	w.status = 500
	id, _, _, _ := w.call()
	h := &handler{svc: w.svc, publicURL: "https://arbiter.example"}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	get := func(path string) (int, map[string]any) {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(res.Body).Decode(&m)
		return res.StatusCode, m
	}
	if code, m := get(fmt.Sprintf("/check?call=%d", id)); code != 200 || m["method"] != methodServerError {
		t.Fatalf("check: %d %v", code, m)
	}
	res, err := http.Post(srv.URL+"/", "application/json", strings.NewReader(fmt.Sprintf(`{"escrowId": %d}`, id)))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	res.Body.Close()
	if res.StatusCode != 200 || out["status"] != statusSettled || out["rulingUrl"] != fmt.Sprintf("https://arbiter.example/ruling?call=%d", id) {
		t.Fatalf("rule: %d %v", res.StatusCode, out)
	}
	if !strings.HasPrefix(out["memo"].(string), fmt.Sprintf("arbiter:v1:call-%d:", id)) {
		t.Fatalf("memo %v", out["memo"])
	}
	if code, m := get(fmt.Sprintf("/ruling?call=%d", id)); code != 200 || m["rulingSha256"] != out["rulingSha256"] {
		t.Fatalf("ruling: %d %v", code, m)
	}
	if code, m := get("/help"); code != 200 || m["escrowedCalls"] == nil {
		t.Fatalf("help: %d", code)
	}
	// The store reloads a call's ruling.
	st, err := openStore(w.svc.store.dir)
	if err != nil || st.forJob(callKey(id)) == nil {
		t.Fatalf("reload: %v", err)
	}
}

// The seller's signed offer for a call promised what the answer would
// be. A response in the seller's own record, under its own receipt, that
// breaks the promise is refunded on the record: no claim, no model.
func TestCall_AnAnswerThatBreaksTheSignedPromiseIsRefunded(t *testing.T) {
	promise := &paywall.AnswerPromise{NonEmpty: true, Fields: []string{"report"}, Freshness: &paywall.AnswerFreshness{Field: "asOf", MaxAgeSeconds: 60}}
	withPromise := func(c *paywall.Config) { c.Promise = promise }
	answer := func(w *callWorld, age time.Duration) string {
		return fmt.Sprintf(`{"report":"all good","asOf":%q}`, w.now.Add(-age).Format(time.RFC3339))
	}
	for name, broken := range map[string]func(w *callWorld) string{
		"stale":         func(w *callWorld) string { return answer(w, 10*time.Minute) },
		"empty":         func(w *callWorld) string { return "" },
		"field missing": func(w *callWorld) string { return fmt.Sprintf(`{"asOf":%q}`, w.now.Format(time.RFC3339)) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newCallWorld(t, withPromise)
			w.answer = answer(w, 0)
			id, o, _, _ := w.call()
			if o.Answer == nil || o.SignedOffer == "" {
				t.Fatal("the offer carries no signed promise")
			}
			// The kept promise is no ground.
			_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id, Offer: o.SignedOffer})
			wantRefusal(t, err, "no_grounds")

			// A seller whose service answered against its promise, and
			// signed for it.
			w.resign(id, 200, broken(w))
			// Without the signed offer nothing says what was promised.
			_, _, err = w.svc.ruleCall(context.Background(), callRequest{EscrowID: id})
			wantRefusal(t, err, "no_grounds")
			if m, err := w.svc.precheckCall(context.Background(), callRequest{EscrowID: id, Offer: o.SignedOffer}); err != nil || m != methodPromiseBroken {
				t.Fatalf("the free check says %q, %v", m, err)
			}
			rec, _ := w.wantRuling(callRequest{EscrowID: id, Offer: o.SignedOffer}, methodPromiseBroken, verdictRefund)
			if !strings.Contains(rec.ruling.Reasons, "promise") {
				t.Fatal(rec.ruling.Reasons)
			}
		})
	}

	// Another call's signed offer (another invoice) holds this call to
	// nothing, even from the same seller with a stricter promise.
	w := newCallWorld(t, withPromise)
	w.answer = answer(w, 0)
	id, _, _, _ := w.call()
	_, other := w.lock()
	w.resign(id, 200, "")
	_, _, err := w.svc.ruleCall(context.Background(), callRequest{EscrowID: id, Offer: other.SignedOffer})
	wantRefusal(t, err, "no_grounds")

	// A seller that promised nothing is held to nothing.
	w = newCallWorld(t)
	id, o, _, _ := w.call()
	w.resign(id, 200, "")
	_, _, err = w.svc.ruleCall(context.Background(), callRequest{EscrowID: id, Offer: o.SignedOffer})
	wantRefusal(t, err, "no_grounds")
}
