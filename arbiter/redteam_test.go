package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
)

// tipChain is fakeChain with a newest block made at tip.
type tipChain struct {
	*fakeChain
	tip time.Time
}

func (c *tipChain) TipTime(context.Context) (time.Time, error) { return c.tip, nil }

// The arbiter reads the chain through one node. The no-delivery refund
// compared the hire's block time with the arbiter's own clock, and the
// board with whatever that node had: when the node had fallen behind (the
// public node the Arbiter reads has stopped for 32 minutes and for seven
// hours), a seller who delivered on time, in a block the node hadn't
// seen, was refunded as having delivered nothing, and the refund also
// takes its bonds. The ruling was then signed again until it landed.
func TestRedteam_StaleNodeMakesNoNoDeliveryRefund(t *testing.T) {
	w := newWorld(t, plainSpec, false) // hired 30h ago, 24h to deliver, nothing delivered that this node shows
	// The node's newest block is from 8 hours ago: before the deadline, and
	// before whatever the seller did since.
	w.svc.chain = &tipChain{fakeChain: w.chain, tip: w.now.Add(-8 * time.Hour)}
	_, err := w.svc.rule(context.Background(), jobID)
	if err == nil {
		t.Fatalf("refunded (%+v) from a node whose newest block is 8 hours old: a delivery made since isn't in what it read", w.chain.sends)
	}
	if code := refusalCode(t, err); code != "chain_behind" {
		t.Fatalf("refused %s, want chain_behind", code)
	}
	if _, err := w.svc.precheck(context.Background(), jobID); err == nil || refusalCode(t, err) != "chain_behind" {
		t.Fatalf("/check says ready from a stale node: %v", err)
	}
	// With the node at the tip the same job is refunded.
	w.svc.chain = &tipChain{fakeChain: w.chain, tip: w.now.Add(-5 * time.Second)}
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil || rec.ruling.Method != methodNoDelivery {
		t.Fatalf("at the tip: %v %+v", err, rec)
	}
}

// The deadline is the chain's, not the arbiter's clock: a refund for
// lateness needs a block made after the time the work was due.
func TestRedteam_NoDeliveryNeedsABlockPastTheDeadline(t *testing.T) {
	w := newWorld(t, plainSpec, false)
	// Hired 30h ago, due 6h ago; the node is fresh enough to pass the
	// staleness test only if we move the deadline next to now.
	w.chain.txs["HIRE"].Timestamp = w.now.Add(-24*time.Hour - 30*time.Second).Format(time.RFC3339) // due 30 s ago
	w.svc.chain = &tipChain{fakeChain: w.chain, tip: w.now.Add(-60 * time.Second)}                 // newest block 60 s ago: before it was due
	if _, err := w.svc.rule(context.Background(), jobID); err == nil || refusalCode(t, err) != "not_due" {
		t.Fatalf("refunded for lateness with no block past the deadline: %v", err)
	}
}

// A buyer can hire a seller for less than the seller offered: CheckHire
// only refuses a hire above the offer. The seller never agreed to work at
// that price and doesn't deliver; once deliverWithin passes the buyer asks
// for a ruling and the arbiter refunds "nothing delivered", which takes
// the hire's amount from the seller's bonds and puts a refund by the
// arbiter on the seller's record (and, linked, on its ERC-8004 agent).
func TestRedteam_NoLatenessRefundOnAnUnderpaidHire(t *testing.T) {
	w := newWorld(t, plainSpec, false)
	w.board.jobs[0].Offers[0].Price = "50 AETH" // the seller asked 50; the buyer locked 1
	_, err := w.svc.rule(context.Background(), jobID)
	if err == nil {
		t.Fatalf("refunded a hire of 1 AETH as late against an offer of 50 AETH: %+v", w.chain.sends)
	}
	if code := refusalCode(t, err); code != "hire_below_offer" {
		t.Fatalf("refused %s, want hire_below_offer", code)
	}
	if len(w.chain.sends) != 0 {
		t.Fatal("something was sent")
	}
}

// A delivered job is still judged when the hire is under the offer: the
// seller chose to deliver at that price.
func TestRedteam_UnderpaidHireStillJudgedOnceDelivered(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	w.board.jobs[0].Offers[0].Price = "50 AETH"
	if _, err := w.svc.rule(context.Background(), jobID); err != nil {
		t.Fatal(err)
	}
}

// deliverWithin is the buyer's text. "1ns" parsed, so a hire could be
// refunded as late (bonds and all) in the block after it was made, before
// any seller could have delivered.
func TestRedteam_NoLatenessRefundSecondsAfterTheHire(t *testing.T) {
	spec := plainSpec
	spec.DeliverWithin = "1ns"
	w := newWorld(t, spec, false)
	w.chain.txs["HIRE"].Timestamp = w.now.Add(-20 * time.Second).Format(time.RFC3339)
	if _, err := w.svc.rule(context.Background(), jobID); err == nil || refusalCode(t, err) != "not_due" {
		t.Fatalf("a hire made 20 s ago was refunded as late: %v", err)
	}
	w.chain.txs["HIRE"].Timestamp = w.now.Add(-minDeliverWithin - time.Second).Format(time.RFC3339)
	if rec, err := w.svc.rule(context.Background(), jobID); err != nil || rec.ruling.Verdict != verdictRefund {
		t.Fatalf("past the floor: %v", err)
	}
}

// slowBoard counts the reads it is asked for and how fresh each must be.
type slowBoard struct {
	jobs   []jobs.Job
	gate   chan struct{}
	reads  atomic.Int32
	maxAge atomic.Int64
}

func (b *slowBoard) Fresh(ctx context.Context, maxAge time.Duration) ([]jobs.Job, error) {
	b.reads.Add(1)
	b.maxAge.Store(int64(maxAge))
	if b.gate != nil {
		select {
		case <-b.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return b.jobs, nil
}

// GET /check is free and reaches the arbiter straight through the paywall.
// Each one made the arbiter rescan the board from the node (two gRPC
// connections and two transaction searches against the public node, then
// the whole board derived again), one after another behind one lock that
// the paid ruling waits on too. Any number could be in flight.
func TestRedteam_FreeCheckIsBounded(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	board := &slowBoard{jobs: w.board.jobs, gate: make(chan struct{})}
	w.svc.board = board
	h := &handler{svc: w.svc, checkSlots: make(chan struct{}, maxChecksInFlight)}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()

	const asked = 40
	var busy atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < asked; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(srv.URL + "/check?job=" + jobID)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusServiceUnavailable {
				busy.Add(1)
			}
		}()
	}
	// Those past the slots are turned away while the first are still reading.
	deadline := time.Now().Add(5 * time.Second)
	for busy.Load() < asked-maxChecksInFlight && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	inFlight := board.reads.Load()
	close(board.gate)
	wg.Wait()
	if inFlight > maxChecksInFlight {
		t.Fatalf("%d free /check requests were reading the board at once; at most %d", inFlight, maxChecksInFlight)
	}
	if got := busy.Load(); got != asked-maxChecksInFlight {
		t.Fatalf("%d of %d were turned away busy, want %d", got, asked, asked-maxChecksInFlight)
	}
	// A free check may use a board a few seconds old; a ruling reads it afresh.
	if time.Duration(board.maxAge.Load()) <= 0 {
		t.Fatal("a free /check forced a fresh scan of the board from the node")
	}
	board.gate = nil
	if _, err := w.svc.rule(context.Background(), jobID); err != nil {
		t.Fatal(err)
	}
	if time.Duration(board.maxAge.Load()) != 0 {
		t.Fatal("a ruling must read the board as of now")
	}
}

// What the model's API answered goes to the log, not to whoever asked: an
// API error body can name the operator's organization, limits or key state.
func TestRedteam_JudgeErrorsStayInTheLog(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	const secret = `{"type":"error","error":{"type":"rate_limit_error","message":"organization 7c1d-PRIVATE-ORG has exceeded its limit"}}`
	w.judge.err = errors.New("the model API answered 400: " + secret)
	_, err := w.svc.rule(context.Background(), jobID)
	if refusalCode(t, err) != "judge_error" {
		t.Fatalf("want judge_error, got %v", err)
	}
	if strings.Contains(err.Error(), "PRIVATE-ORG") {
		t.Fatalf("the API's error body reached the requester: %v", err)
	}
	w2 := newWorld(t, plainSpec, true)
	w2.judge.err = errors.Join(errModelUnavailable, errors.New("the model API answered 429: "+secret))
	if _, err := w2.svc.rule(context.Background(), jobID); refusalCode(t, err) != "judge_error" || strings.Contains(err.Error(), "PRIVATE-ORG") {
		t.Fatalf("the API's error body reached the requester: %v", err)
	}
}

// --- fixed: a seller can no longer make sure the arbiter never rules ---

// A seller hired with release at the deadline posts a delivery memo naming
// a hash it never uploads, or uploads more than the arbiter reads. Past
// the spec's deliverWithin (and an hour after the memo, for an upload)
// both are refunded, so the deadline no longer pays it for nothing.
func TestRedteam_SellerCanNoLongerBlockEveryRuling(t *testing.T) {
	for name, deliver := range map[string]func(w *world){
		"a delivery memo for a text never uploaded": func(w *world) {
			w.board.jobs[0].Deliveries = []jobs.Delivery{{Hash: strings.Repeat("ab", 32), TxHash: "DELIVER", Height: 12}}
		},
		"a delivery over what the arbiter reads": func(w *world) {
			big := []byte(strings.Repeat("lorem ipsum ", 6000)) // 72 KiB of nothing
			h := jobs.Hash(big)
			w.texts[h] = big
			w.board.jobs[0].Deliveries = []jobs.Delivery{{Hash: h, TxHash: "DELIVER", Height: 12}}
		},
	} {
		w := newWorld(t, plainSpec, true) // hired 30h ago, 24h to deliver, memo 29h ago
		deliver(w)
		rec, err := w.svc.rule(context.Background(), jobID)
		if err != nil {
			t.Errorf("%s: no ruling (%v), so the escrow's deadline would pay the seller", name, err)
			continue
		}
		if rec.ruling.Verdict != verdictRefund {
			t.Errorf("%s: %s", name, rec.ruling.Verdict)
		}
		if w.judge.calls != 0 {
			t.Errorf("%s: the model was asked", name)
		}
	}
}
