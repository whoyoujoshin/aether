package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func declineAll(w *world) { w.judge.err = fmt.Errorf("%w (test)", errDeclined) }

// jobsFor adds n more jobs to w and returns their ids.
func jobsFor(t *testing.T, w *world, n int) []string {
	t.Helper()
	var ids []string
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("00000000000b%04d", i)
		w.addJob(t, id, uint64(500+i))
		ids = append(ids, id)
	}
	return ids
}

// Who the limit applies to: a payer charged only for a ruling. A request
// paid in AETH, and one that came past no paywall, are put to the model
// while the day's cap lasts.
func TestUnruledLimit_OnlyRequestsChargedForARuling(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	w.svc.maxUnruledDay = 3
	ids := jobsFor(t, w, 12)
	declineAll(w)
	base := withPayer(context.Background(), basePayer)
	for i := 0; i < 3; i++ {
		if _, err := w.svc.rule(base, ids[i]); refusalCode(t, err) != "model_declined" {
			t.Fatalf("ask %d: %v", i, err)
		}
	}
	_, err := w.svc.rule(base, ids[3])
	var r *refusal
	if !errors.As(err, &r) || r.Code != "unruled_limit" || r.HTTP != http.StatusTooManyRequests {
		t.Fatalf("past the allowance: %v, want 429 unruled_limit", err)
	}
	if want := "2026-12-23T00:00:00Z"; r.Retry != want {
		t.Fatalf("retryAfter %q, want %s (midnight UTC)", r.Retry, want)
	}
	if w.judge.calls != 3 {
		t.Fatalf("the model was asked %d times, want 3: a refused request must not reach it", w.judge.calls)
	}
	if total, _ := w.svc.store.modelAsksOn(w.now, ids[3]); total != 3 {
		t.Fatalf("a refused request was counted as an ask: %d", total)
	}
	// Another EVM payer is the same kind of request: the allowance is
	// the day's, not a payer's (payers cost nothing to make).
	if _, err := w.svc.rule(withPayer(context.Background(), "0X00000000000000000000000000000000000000Aa"), ids[4]); refusalCode(t, err) != "unruled_limit" {
		t.Fatalf("another Base payer: %v", err)
	}
	// AETH-paid and local requests still reach the model.
	if _, err := w.svc.rule(withPayer(context.Background(), aetherUser), ids[5]); refusalCode(t, err) != "model_declined" {
		t.Fatalf("an AETH payer: %v", err)
	}
	if _, err := w.svc.rule(context.Background(), ids[6]); refusalCode(t, err) != "model_declined" {
		t.Fatalf("a local request: %v", err)
	}
	if w.judge.calls != 5 {
		t.Fatalf("the model was asked %d times, want 5", w.judge.calls)
	}
	// The free check doesn't know who would pay, and doesn't refuse.
	if _, err := w.svc.precheck(context.Background(), ids[7]); err != nil {
		t.Fatalf("precheck: %v", err)
	}
	// Off with 0.
	w.svc.maxUnruledDay = 0
	if _, err := w.svc.rule(base, ids[8]); refusalCode(t, err) != "model_declined" {
		t.Fatalf("with no limit: %v", err)
	}
}

// Asks that end in a ruling don't use the allowance up, and neither do
// asks the model's API was unavailable for: nothing a job's parties wrote
// causes those. A decline, an answer that isn't a ruling and running out
// of time do.
func TestUnruledLimit_WhatCounts(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	w.svc.maxUnruledDay = 2
	ids := jobsFor(t, w, 12)
	base := withPayer(context.Background(), basePayer)
	unruled := func() int { return w.svc.store.unruledAsksOn(w.now, w.svc.store.modelRulingsOn(w.now)) }

	for i := 0; i < 4; i++ { // rulings
		if _, err := w.svc.rule(base, ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	for i := 4; i < 7; i++ { // the API is down
		w.judge.err = fmt.Errorf("%w: the Claude API answered 529", errModelUnavailable)
		if _, err := w.svc.rule(base, ids[i]); refusalCode(t, err) != "judge_error" {
			t.Fatalf("%v", err)
		}
	}
	if got := unruled(); got != 0 {
		t.Fatalf("rulings and an unavailable API counted as %d asks without a ruling", got)
	}
	declineAll(w)
	if _, err := w.svc.rule(base, ids[7]); refusalCode(t, err) != "model_declined" {
		t.Fatal(err)
	}
	w.judge.err = errors.New("the model stopped early (max_tokens)")
	if _, err := w.svc.rule(base, ids[8]); refusalCode(t, err) != "judge_error" {
		t.Fatal(err)
	}
	if got := unruled(); got != 2 {
		t.Fatalf("a decline and a cut-off answer counted as %d asks without a ruling, want 2", got)
	}
	w.judge.err = nil
	if _, err := w.svc.rule(base, ids[9]); refusalCode(t, err) != "unruled_limit" {
		t.Fatalf("%v", err)
	}

	// The count is on disk: a restart doesn't hand the allowance back.
	st, err := openStore(w.svc.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	w.svc.store = st
	if _, err := w.svc.rule(base, ids[9]); refusalCode(t, err) != "unruled_limit" {
		t.Fatalf("after a restart: %v", err)
	}
	// An ask the process died during has no outcome recorded, and counts.
	if err := st.countModelAsk(w.now, ids[10]); err != nil {
		t.Fatal(err)
	}
	if got := unruled(); got != 3 {
		t.Fatalf("an ask with no recorded outcome: %d, want 3", got)
	}
	// The next UTC day starts again.
	w.now = w.now.AddDate(0, 0, 1)
	if _, err := w.svc.rule(base, ids[9]); err != nil {
		t.Fatalf("the next day: %v", err)
	}
}

// A counter file from before outcomes were counted has only totals. The
// day's stored model rulings stand in for the missing count, so an
// upgrade in the middle of a busy day doesn't read every earlier ruling
// as an ask without one.
func TestUnruledLimit_CounterFileFromBeforeOutcomes(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	w.svc.maxUnruledDay = 2
	ids := jobsFor(t, w, 6)
	base := withPayer(context.Background(), basePayer)
	for i := 0; i < 4; i++ {
		if _, err := w.svc.rule(base, ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	old, _ := json.Marshal(map[string]any{"day": utcDay(w.now), "total": 4, "jobs": map[string]int{}})
	if err := os.WriteFile(filepath.Join(w.svc.store.dir, asksFile), old, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := openStore(w.svc.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	w.svc.store = st
	if got := st.unruledAsksOn(w.now, st.modelRulingsOn(w.now)); got != 0 {
		t.Fatalf("four rulings read as %d asks without a ruling", got)
	}
	if _, err := w.svc.rule(base, ids[4]); err != nil {
		t.Fatalf("after the upgrade: %v", err)
	}
}

// The judge says which failures are the API's: overload, rate limits,
// server errors and a refused key. A request the API turns down for what
// it holds (400, 413) is not.
func TestClaudeJudge_UnavailableAPI(t *testing.T) {
	status := 529
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("x-should-retry", "false")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"test"}}`))
	}))
	defer srv.Close()
	j := newClaudeJudge("test-key", srv.URL, "claude-opus-5-5", "medium", false)
	for code, unavailable := range map[int]bool{529: true, 500: true, 429: true, 401: true, 403: true, 400: false, 413: false} {
		status = code
		_, err := j.Judge(context.Background(), plainSpec, []byte("work"))
		if err == nil || errors.Is(err, errDeclined) {
			t.Fatalf("%d: %v", code, err)
		}
		if got := errors.Is(err, errModelUnavailable); got != unavailable {
			t.Errorf("status %d: unavailable %v, want %v (%v)", code, got, unavailable, err)
		}
	}
	// An API that can't be reached at all.
	srv.Close()
	if _, err := j.Judge(context.Background(), plainSpec, []byte("work")); !errors.Is(err, errModelUnavailable) {
		t.Errorf("an unreachable API: %v", err)
	}
	// A request that ran out of time is not excused: a long answer does that.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := j.Judge(ctx, plainSpec, []byte("work")); err == nil || errors.Is(err, errModelUnavailable) {
		t.Errorf("a cancelled request: %v", err)
	}
}

// With the paywall settling Base payments first (--base-settled-first),
// a Base payer has paid before the model is asked, so the unruled
// allowance must not turn it away: that would charge it for nothing.
func TestUnruledLimit_OffWhenBaseIsSettledFirst(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	w.svc.maxUnruledDay = 2
	w.svc.baseSettledFirst = true
	ids := jobsFor(t, w, 4)
	declineAll(w)
	base := withPayer(context.Background(), basePayer)
	for i := 0; i < 4; i++ {
		if _, err := w.svc.rule(base, ids[i]); refusalCode(t, err) != "model_declined" {
			t.Fatalf("ask %d by a Base payer who has already paid: %v, want it put to the model", i, err)
		}
	}
	if w.judge.calls != 4 {
		t.Fatalf("the model was asked %d times, want 4", w.judge.calls)
	}
}

// /help tells requesters which way Base payments are settled.
func TestHelp_SaysWhenBaseIsSettledFirst(t *testing.T) {
	for _, first := range []bool{false, true} {
		w := newWorld(t, plainSpec, true)
		w.svc.baseSettledFirst = first
		rec := httptest.NewRecorder()
		(&handler{svc: w.svc}).help(rec, httptest.NewRequest(http.MethodGet, "/help", nil))
		var got struct {
			Charged string            `json:"charged"`
			Ruling  map[string]string `json:"ruling"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		before := got.Ruling["before"]
		onlyAfter := "settled only after a ruling"
		if first && (before == "" || strings.Contains(before, onlyAfter) || strings.Contains(got.Ruling["limits"], "unruled_limit")) {
			t.Fatalf("settled first, /help still says Base is charged only for a ruling: %+v", got.Ruling)
		}
		if !first && !strings.Contains(before, onlyAfter) {
			t.Fatalf("settled after, /help doesn't say so: %q", before)
		}
		// The top-level line says plainly whether a request turned down is charged.
		if first && !strings.Contains(got.Charged, "still charged and not refunded") {
			t.Fatalf("settled first, /help's charged line doesn't say a turned-down request is charged: %q", got.Charged)
		}
		if !first && !strings.Contains(got.Charged, "a request turned down costs nothing") {
			t.Fatalf("settled after, /help's charged line doesn't say a turned-down Base request is free: %q", got.Charged)
		}
	}
}
