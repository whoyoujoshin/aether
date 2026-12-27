package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// ARB-3: a request that ends model_declined or judge_error stores no
// ruling and (paid in USDC on Base) is never charged, yet the model was
// asked. Every ask must count toward the day's cap, and one job may use
// only a little of it.

// addJob puts a second hired, delivered job on the world's board.
func (w *world) addJob(t *testing.T, id string, escrowID uint64) {
	t.Helper()
	j := w.board.jobs[0]
	j.ID = id
	h := *j.Hire
	h.EscrowID = escrowID
	j.Hire = &h
	j.Offers = append([]jobs.Offer(nil), j.Offers...)
	j.Deliveries = append([]jobs.Delivery(nil), j.Deliveries...)
	w.board.jobs = append(w.board.jobs, j)
	w.chain.escrows[escrowID] = &escrow.Escrow{Id: escrowID, Payer: buyer, Payee: seller, Arbiter: me, Terms: jobs.Terms(id),
		Amount: sdk.NewCoins(sdk.NewCoin("uaeth", math.NewInt(1_000_000)))}
}

// noRuling makes the model end without a ruling, alternately declining
// and failing.
func noRuling(w *world, i int) {
	if i%2 == 0 {
		w.judge.err = fmt.Errorf("%w (test)", errDeclined)
	} else {
		w.judge.err = errors.New("the Claude API answered 529")
	}
}

// The report's case: asks that end without a ruling, against a cap of 3.
func TestAudit3_AsksWithoutARulingCountTowardTheDailyCap(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	w.svc.maxModelDay = 3
	ctx := context.Background()
	// Ten different jobs, so that no per-job limit is what stops it.
	ids := []string{jobID}
	for i := 1; i < 10; i++ {
		id := fmt.Sprintf("%016x", 0xa0+i)
		w.addJob(t, id, uint64(100+i))
		ids = append(ids, id)
	}
	var last error
	for i, id := range ids {
		noRuling(w, i)
		_, last = w.svc.rule(ctx, id)
		if last == nil {
			t.Fatal("ruled without a judgment")
		}
	}
	if w.judge.calls != 3 {
		t.Fatalf("the model was asked %d times in one UTC day with a cap of 3 (no ruling stored, nothing charged on Base)", w.judge.calls)
	}
	if got := refusalCode(t, last); got != "daily_limit" {
		t.Fatalf("past the cap the refusal is %s, want daily_limit", got)
	}
	// The free check says the same, without asking.
	if _, err := w.svc.precheck(ctx, ids[9]); err == nil || refusalCode(t, err) != "daily_limit" {
		t.Fatalf("precheck past the cap: %v", err)
	}
	// It survives a restart.
	st, err := openStore(w.svc.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	w.svc.store = st
	if _, err := w.svc.rule(ctx, ids[9]); refusalCode(t, err) != "daily_limit" || w.judge.calls != 3 {
		t.Fatalf("after a restart: %v, %d asks", err, w.judge.calls)
	}
	// The next UTC day starts again.
	w.now = w.now.Add(24 * time.Hour)
	w.judge.err = nil
	if _, err := w.svc.rule(ctx, ids[9]); err != nil || w.judge.calls != 4 {
		t.Fatalf("the next day: %v, %d asks", err, w.judge.calls)
	}
}

// The cap is the larger of asks and stored model rulings (so a lost
// counter file doesn't reopen a day that already has its rulings).
func TestAudit3_DailyCapUsesTheLargerOfAsksAndRulings(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	w.svc.maxModelDay = 2
	for _, id := range []string{"fedcba9876543210", "fedcba9876543211"} {
		rec := &record{Doc: `{}`, Status: statusSettled, ruling: Ruling{JobID: id, Method: methodModel, DecidedAt: w.now.Format(time.RFC3339)}}
		if err := w.svc.store.put(rec); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.svc.rule(context.Background(), jobID); refusalCode(t, err) != "daily_limit" || w.judge.calls != 0 {
		t.Fatalf("two stored rulings, no counted asks, cap 2: %v, %d asks", err, w.judge.calls)
	}
}
