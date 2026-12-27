package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
)

// ARB-3, the per-job side: with every ask counted, one job whose delivery
// the model always declines could use up the whole day's cap for free and
// deny everyone else a ruling. A job gets at most maxModelJobDay asks a
// UTC day.
func TestAudit3_OneJobCannotUseUpTheDay(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	w.svc.maxModelDay = 40
	w.svc.maxModelJobDay = defaultModelAsksPerJobDay
	if defaultModelAsksPerJobDay != 2 {
		t.Fatalf("the default per-job limit is %d, want 2", defaultModelAsksPerJobDay)
	}
	w.addJob(t, "00000000000000b1", 201)
	ctx := context.Background()
	var last error
	for i := 0; i < 45; i++ {
		noRuling(w, i)
		if _, last = w.svc.rule(ctx, jobID); last == nil {
			t.Fatal("ruled without a judgment")
		}
	}
	if w.judge.calls != 2 {
		t.Fatalf("one job had the model asked %d times in a day; want at most 2", w.judge.calls)
	}
	var r *refusal
	if !errors.As(last, &r) || r.Code != "job_limit" {
		t.Fatalf("past the job's limit: %v, want job_limit", last)
	}
	if want := "2026-12-23T00:00:00Z"; r.Retry != want {
		t.Fatalf("retryAfter %q, want %s (midnight UTC)", r.Retry, want)
	}
	if _, err := w.svc.precheck(ctx, jobID); err == nil || refusalCode(t, err) != "job_limit" {
		t.Fatalf("the free check disagrees: %v", err)
	}
	// Another job is still ruled on the same day.
	w.judge.err = nil
	if _, err := w.svc.rule(ctx, "00000000000000b1"); err != nil {
		t.Fatalf("another job the same day: %v", err)
	}
	// A restart doesn't hand the job its asks back.
	st, err := openStore(w.svc.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.forJob("00000000000000b1") == nil {
		t.Fatal("the restart lost a ruling")
	}
	w.svc.store = st
	calls := w.judge.calls
	if _, err := w.svc.rule(ctx, jobID); refusalCode(t, err) != "job_limit" || w.judge.calls != calls {
		t.Fatalf("after a restart: %v", err)
	}
	// The next UTC day it may be asked again.
	w.now = w.now.Add(24 * time.Hour)
	if _, err := w.svc.rule(ctx, jobID); err != nil {
		t.Fatalf("the next day: %v", err)
	}
}

// hookJudge runs a hook when asked.
type hookJudge struct{ hook func() }

func (h hookJudge) Judge(context.Context, jobs.Spec, []byte) (Judgment, error) {
	h.hook()
	return Judgment{}, errors.New("the connection dropped")
}

// The ask is on disk before the model is called, so a crash during the
// call (or a kill, to dodge the count) still counts it.
func TestAudit3_AskIsCountedBeforeTheModelIsCalled(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	w.svc.maxModelJobDay = 2
	var total, forJob int
	w.svc.judge = hookJudge{func() {
		st, err := openStore(w.svc.store.dir) // what a restart would read
		if err != nil {
			t.Fatal(err)
		}
		total, forJob = st.modelAsksOn(w.now, jobID)
	}}
	if _, err := w.svc.rule(context.Background(), jobID); refusalCode(t, err) != "judge_error" {
		t.Fatal(err)
	}
	if total != 1 || forJob != 1 {
		t.Fatalf("while the model was being asked, the state directory counted %d asks (%d for the job); want 1 and 1", total, forJob)
	}
}

// If the count can't be written, the model isn't asked.
func TestAudit3_NoAskWhenTheCountCannotBeStored(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	// A directory where the counter's temporary file goes: the write fails.
	if err := os.Mkdir(filepath.Join(w.svc.store.dir, asksFile+".tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := w.svc.rule(context.Background(), jobID)
	if err == nil || refusalCode(t, err) != "state_unavailable" {
		t.Fatalf("want state_unavailable, got %v", err)
	}
	if w.judge.calls != 0 {
		t.Fatal("asked the model without counting it")
	}
	if total, _ := w.svc.store.modelAsksOn(w.now, jobID); total != 0 {
		t.Fatalf("counted %d asks that were never made", total)
	}
}

// Yesterday's counts don't carry over, and a ruling that settles still
// counted as an ask.
func TestAudit3_AsksCountPerUTCDay(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	w.now = time.Date(2026, 12, 22, 23, 59, 0, 0, time.UTC)
	if _, err := w.svc.rule(context.Background(), jobID); err != nil {
		t.Fatal(err)
	}
	if total, forJob := w.svc.store.modelAsksOn(w.now, jobID); total != 1 || forJob != 1 {
		t.Fatalf("a ruling counted %d asks (%d for its job)", total, forJob)
	}
	if total, forJob := w.svc.store.modelAsksOn(w.now.Add(2*time.Minute), jobID); total != 0 || forJob != 0 {
		t.Fatalf("two minutes later, the next UTC day, still counts %d/%d", total, forJob)
	}
}
