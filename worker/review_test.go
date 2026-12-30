package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests hold the fixes from the release desk's review of PR #462.

func sumCheck(c string) (bool, string) {
	if strings.Contains(c, "revised") {
		return true, "ok"
	}
	return false, "FAIL: want revised work"
}

func passCheck(string) (bool, string) { return true, "ok" }

// hired makes a worker that has offered on job id and been hired for it
// by an escrow that pays at its deadline.
func hired(t *testing.T, f *fakeWallet, b brain, id, path string) *worker {
	t.Helper()
	w := newTestWorker(t, f, b, true, path)
	w.cfg.checkedJobs = true
	tick(t, w)
	if f.offers[id] == "" {
		t.Fatalf("no offer on %s", id)
	}
	f.hire(id, true)
	return w
}

// 1. A wallet error agentmcp marks retryable says nothing about the hire:
// the work the model was paid for is kept, and the next round makes the
// same call again.
func TestRetryableCheckErrorKeepsTheHire(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.01, ceilingUSD: 0.1}
	f.addChecked("j1", goodSpec("A sum"), passCheck)
	w := hired(t, f, b, "j1", "")
	f.fail["run_job_check"] = []error{retryableErr("JOB_BOARD_UNAVAILABLE"), errors.New("the wallet didn't answer")}
	for i := 0; i < 2; i++ {
		tick(t, w)
		if r, _ := w.st.job("j1"); r.Status != jobWritten || r.RefundOwed || f.called("refund_escrow") != 0 {
			t.Fatalf("round %d: the hire was given up on a retryable error: %+v", i, r)
		}
	}
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobDelivered || len(b.written) != 1 || f.delivers["j1"] == "" {
		t.Fatalf("record %+v, written %d", r, len(b.written))
	}
}

// deliver_job can put its memo on chain and then fail to store the text
// with the host; it says to call again with the same arguments.
func TestRetryableDeliveryErrorIsRepeated(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.01, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	w := hired(t, f, b, "j1", "")
	f.fail["deliver_job"] = []error{retryableErr("JOB_BOARD_UNAVAILABLE")}
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobWritten || r.Work == "" || f.called("refund_escrow") != 0 {
		t.Fatalf("the delivery was given up on a retryable error: %+v", r)
	}
	tick(t, w)
	r, _ := w.st.job("j1")
	if r.Status != jobDelivered || len(b.written) != 1 || f.called("deliver_job") != 2 {
		t.Fatalf("record %+v, written %d, deliver_job %d", r, len(b.written), f.called("deliver_job"))
	}
	a := f.args["deliver_job"]
	if fmt.Sprint(a[0]) != fmt.Sprint(a[1]) {
		t.Fatalf("the second call's arguments differ: %v, %v", a[0], a[1])
	}
}

// The host not having the spec for a round isn't a reason to give a hire up.
func TestSpecMissingAtAHireIsLookedAtAgain(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	w := hired(t, f, b, "j1", "")
	spec := f.jobs["j1"].detail.Spec
	f.jobs["j1"].detail.Spec = nil
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobOffered || f.called("refund_escrow") != 0 {
		t.Fatalf("record %+v", r)
	}
	f.jobs["j1"].detail.Spec = spec
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobDelivered {
		t.Fatalf("record %+v", r)
	}
}

// 2. A hire the worker gives up after it was hired is refunded: the
// escrow would otherwise pay the worker at its deadline for nothing.
func TestDeclinedHireIsRefunded(t *testing.T) {
	cases := map[string]func(f *fakeWallet, b *fakeBrain){
		"checks off at the wallet": func(f *fakeWallet, b *fakeBrain) { f.checksOff = true },
		"the check can't be run": func(f *fakeWallet, b *fakeBrain) {
			f.fail["run_job_check"] = []error{&toolError{Code: "CHECK_ERROR", Message: "no image"}}
		},
		"still failing after revision": func(f *fakeWallet, b *fakeBrain) {
			f.jobs["j1"].check = func(string) (bool, string) { return false, "no" }
		},
		"the model can't complete it": func(f *fakeWallet, b *fakeBrain) { b.complete = false },
		"the delivery is refused": func(f *fakeWallet, b *fakeBrain) {
			f.fail["deliver_job"] = []error{&toolError{Code: "JOB_UNPROTECTED", Message: "no"}}
		},
		"hired for less than the offer": func(f *fakeWallet, b *fakeBrain) { f.jobs["j1"].detail.Hire.Amount = "1uaeth" },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.01, ceilingUSD: 0.1}
			f.addChecked("j1", goodSpec("A sum"), sumCheck)
			path := filepath.Join(t.TempDir(), "state.json")
			w := hired(t, f, b, "j1", path)
			escrow := f.jobs["j1"].detail.Hire.EscrowID
			breakIt(f, b)
			tick(t, w)
			r, _ := w.st.job("j1")
			if r.Status != jobDeclined || f.delivers["j1"] != "" {
				t.Fatalf("record %+v, delivered %q", r, f.delivers["j1"])
			}
			if f.refunds[escrow] != 1 || !r.Refunded || r.RefundOwed || r.EscrowID != escrow || f.jobs["j1"].detail.Escrow.Status != "refunded" {
				t.Fatalf("the declined hire's escrow %d wasn't refunded: refunds %v, record %+v", escrow, f.refunds, r)
			}
			// Once: not again next round, nor after a restart.
			tick(t, w)
			tick(t, newTestWorker(t, f, b, true, path))
			if f.called("refund_escrow") != 1 {
				t.Fatalf("refund_escrow called %d times", f.called("refund_escrow"))
			}
			var out strings.Builder
			report(&out, w.st)
			if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), "escrow refunded to the buyer") {
				t.Fatalf("the report doesn't say the escrow was refunded:\n%s", out.String())
			}
		})
	}
}

// The refund is owed until it is in a block: a pending answer, a wallet
// that doesn't answer and a restart all leave it to the next round.
func TestRefundIsRetriedUntilItLands(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: false, costEach: 0.01, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Needs live data"))
	path := filepath.Join(t.TempDir(), "state.json")
	w := hired(t, f, b, "j1", path)
	f.pending["refund_escrow"] = 1
	f.fail["refund_escrow"] = []error{errors.New("the wallet didn't answer"), retryableErr("NODE_UNAVAILABLE")}
	for i := 0; i < 3; i++ {
		tick(t, w)
		if r, _ := w.st.job("j1"); r.Status != jobDeclined || !r.RefundOwed || r.Refunded {
			t.Fatalf("round %d: record %+v", i, r)
		}
		if i == 1 {
			w = newTestWorker(t, f, b, true, path) // a restart
		}
	}
	var out strings.Builder
	report(&out, w.st)
	if !strings.Contains(out.String(), "REFUND OWED") {
		t.Fatalf("the report doesn't show the refund owed:\n%s", out.String())
	}
	tick(t, w)
	if r, _ := w.st.job("j1"); r.RefundOwed || !r.Refunded || len(f.refunds) != 1 || len(b.written) != 1 {
		t.Fatalf("record %+v, refunds %v, written %d", r, f.refunds, len(b.written))
	}
}

// An escrow that refunds at its deadline anyway, or one already settled,
// needs no refund from the worker.
func TestNoRefundWhereNoneIsNeeded(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	f.add("j2", goodSpec("Another summary"))
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	f.hire("j1", false) // refunds at its deadline
	f.hire("j2", true)
	f.settle("j2", "refunded")
	tick(t, w)
	for _, id := range []string{"j1", "j2"} {
		if r, _ := w.st.job(id); r.Status != jobDeclined || r.RefundOwed {
			t.Fatalf("%s: record %+v", id, r)
		}
	}
	if f.called("refund_escrow") != 0 {
		t.Fatalf("refund_escrow called %d times", f.called("refund_escrow"))
	}
}

// A refund the chain refuses for good (the escrow is gone) is recorded
// and not asked for every round.
func TestRefusedRefundIsRecordedOnce(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: false, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Needs live data"))
	w := hired(t, f, b, "j1", "")
	f.fail["refund_escrow"] = []error{&toolError{Code: "ESCROW_NOT_ALLOWED", Message: "not yours"}}
	tick(t, w)
	tick(t, w)
	r, _ := w.st.job("j1")
	if r.RefundOwed || r.Refunded || !strings.Contains(r.RefundNote, "ESCROW_NOT_ALLOWED") || f.called("refund_escrow") != 1 {
		t.Fatalf("record %+v, refund_escrow %d", r, f.called("refund_escrow"))
	}
}

// 3. --checked-jobs with a wallet that doesn't run checks stops the
// worker before it looks at a job: otherwise it offers on checked jobs,
// is hired, pays the model to write and can deliver nothing.
func TestCheckedJobsNeedsAWalletThatRunsChecks(t *testing.T) {
	for _, mode := range []string{"off", "absent", "yes"} {
		f, b := newWallet(t), &fakeBrain{take: true, complete: true, ceilingUSD: 0.1}
		f.jobChecks = mode
		f.addChecked("j1", goodSpec("A sum"), passCheck)
		f.add("j2", goodSpec("Seat rule summary"))
		for _, live := range []bool{true, false} {
			w := newTestWorker(t, f, b, live, "")
			w.cfg.checkedJobs = true
			if err := w.tick(t.Context()); !errors.Is(err, errChecksOff) {
				t.Fatalf("job checks %q, live %v: tick returned %v", mode, live, err)
			}
		}
		if len(b.assessed) != 0 || len(f.offers) != 0 {
			t.Fatalf("job checks %q: assessed %d, offers %v", mode, len(b.assessed), f.offers)
		}
		// Without --checked-jobs the same wallet is fine: checked jobs are
		// skipped, the rest offered on.
		w := newTestWorker(t, f, b, true, "")
		tick(t, w)
		if f.offers["j2"] == "" || f.offers["j1"] != "" {
			t.Fatalf("job checks %q without --checked-jobs: offers %v", mode, f.offers)
		}
	}
}

// 4. A question a run with --ask-questions left unsent isn't sent by a
// later run without the flag.
func TestQuestionLeftUnsentIsNotAskedWithoutTheFlag(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{complete: true, costEach: 0.01, ceilingUSD: 0.1, actions: map[string][]string{"j1": {actAsk}}}
	f.add("j1", goodSpec("Seat rule summary"))
	path := filepath.Join(t.TempDir(), "state.json")
	w := newTestWorker(t, f, b, true, path)
	f.fail["ask_about_job"] = []error{errors.New("the wallet didn't answer")}
	_ = w.tick(t.Context())
	if r, _ := w.st.job("j1"); r.Status != jobAsking || len(f.asked) != 0 {
		t.Fatalf("record %+v, asked %v", r, f.asked)
	}
	w = newTestWorker(t, f, b, true, path)
	w.cfg.askQuestions = false
	tick(t, w)
	tick(t, w)
	r, _ := w.st.job("j1")
	if len(f.asked) != 0 || f.called("ask_about_job") != 1 {
		t.Fatalf("a question was sent without --ask-questions: %v", f.asked)
	}
	if r.Status != jobSkipped || !strings.Contains(r.Reason, "questions are off (--ask-questions)") || len(b.assessed) != 1 {
		t.Fatalf("record %+v, assessed %d", r, len(b.assessed))
	}
}

// 5. Looking at new jobs can't use up the day's cap: part of it is kept
// for hires, whose work is due within hours.
func TestAssessmentsLeaveRoomForAHire(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.1, ceilingUSD: 0.1}
	f.add("hire", goodSpec("Seat rule summary"))
	w := newTestWorker(t, f, b, true, "")
	w.cfg.maxPerDayUSD, w.cfg.hireReserveUSD, w.cfg.maxOpenOffers = 1, 0.5, 100
	tick(t, w)
	for i := 0; i < 20; i++ {
		f.add(fmt.Sprintf("bait%02d", i), goodSpec("Bait"))
	}
	tick(t, w) // the bait is assessed until the day's share for new jobs is spent
	if n := len(b.assessed); n != 5 {
		t.Fatalf("assessed %d jobs on $0.50 of a $1 day at $0.10 each, want 5", n)
	}
	f.hire("hire", true)
	tick(t, w)
	if r, _ := w.st.job("hire"); r.Status != jobDelivered {
		t.Fatalf("the day's cap went on assessments, and the hire wasn't written: %+v ($%.2f spent)", r, w.st.spentOn(w.now()))
	}
	// The whole day's cap still holds for hires.
	if spent := w.st.spentOn(w.now()); spent > 1 {
		t.Fatalf("spent $%.2f of a $1 day", spent)
	}
}

func TestReserveForHires(t *testing.T) {
	for _, c := range []struct {
		flag, day, want float64
		bad             bool
	}{{-1, 5, 2.5, false}, {0, 5, 0, false}, {1, 5, 1, false}, {5, 5, 0, true}, {6, 5, 0, true}, {-0.5, 5, 0, true}} {
		got, err := reserveForHires(c.flag, c.day)
		if (err != nil) != c.bad || got != c.want {
			t.Fatalf("reserveForHires(%v, %v) = %v, %v", c.flag, c.day, got, err)
		}
	}
}

// 6. A write the model was paid for and that can't be used (a refusal, a
// cut-off) is paid for once: the hire is declined and refunded, not
// written again every round until the job's cap is spent.
func TestUnusableWriteIsPaidForOnce(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.05, ceilingUSD: 0.1, writeErr: errors.New("the model stopped early (max_tokens)")}
	f.add("j1", goodSpec("Answer in 100,000 words"))
	w := hired(t, f, b, "j1", "")
	for i := 0; i < 5; i++ {
		tick(t, w)
	}
	r, _ := w.st.job("j1")
	if len(b.written) != 1 || r.Status != jobDeclined || !r.Refunded {
		t.Fatalf("the model wrote %d times ($%.2f on the job): %+v", len(b.written), r.CostUSD, r)
	}
}

func TestUnusableRevisionIsPaidForOnce(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.05, ceilingUSD: 0.1, reviseErr: errors.New("the model refused")}
	f.addChecked("j1", goodSpec("A sum"), sumCheck)
	w := hired(t, f, b, "j1", "")
	tick(t, w)
	r, _ := w.st.job("j1")
	if len(b.revised) != 1 || r.Status != jobDeclined || !r.Refunded || f.called("run_job_check") != 1 {
		t.Fatalf("revised %d, checks %d: %+v", len(b.revised), f.called("run_job_check"), r)
	}
}

// A write that doesn't fit the job's cap never will: the hire is declined
// (and refunded) at once, not logged as "job's cap" every round for good.
func TestWriteOverTheJobsCapDeclinesTheHire(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.05, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	w := hired(t, f, b, "j1", "")
	w.cfg.maxPerJobUSD = 0.12 // $0.05 went on the assessment; a write may cost $0.10
	tick(t, w)
	r, _ := w.st.job("j1")
	if r.Status != jobDeclined || !r.Refunded || len(b.written) != 0 || !strings.Contains(r.Reason, "job's cap") {
		t.Fatalf("record %+v, written %d", r, len(b.written))
	}
}

// 7. A retryable error from offer_on_job or ask_about_job leaves the job
// to the next round; it isn't skipped for good, and an invitation isn't
// declined on chain because the wallet hiccupped.
func TestRetryableOfferErrorIsRetried(t *testing.T) {
	for _, first := range []error{retryableErr("NODE_UNAVAILABLE"), errors.New("the wallet didn't answer")} {
		f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.01, ceilingUSD: 0.1}
		f.add("j1", goodSpec("Seat rule summary"))
		f.invite("j1")
		w := newTestWorker(t, f, b, true, "")
		// An invited job is looked at twice a round: among the invited
		// jobs, then in the open list.
		f.fail["offer_on_job"] = []error{first, first}
		tick(t, w)
		if r, _ := w.st.job("j1"); r.Status != jobOffering || f.called("decline_invitation") != 0 {
			t.Fatalf("after %v: record %+v, declines %d", first, r, f.called("decline_invitation"))
		}
		tick(t, w)
		if r, _ := w.st.job("j1"); r.Status != jobOffered || f.offers["j1"] != "0.2 AETH" || len(b.assessed) != 1 || f.called("decline_invitation") != 0 {
			t.Fatalf("after %v: record %+v, offers %v, assessed %d", first, r, f.offers, len(b.assessed))
		}
	}
}

func TestRetryableQuestionErrorIsRetried(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{complete: true, costEach: 0.01, ceilingUSD: 0.1, actions: map[string][]string{"j1": {actAsk}}}
	f.add("j1", goodSpec("Seat rule summary"))
	f.invite("j1")
	w := newTestWorker(t, f, b, true, "")
	f.fail["ask_about_job"] = []error{retryableErr("NODE_UNAVAILABLE"), retryableErr("NODE_UNAVAILABLE")}
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobAsking || f.called("decline_invitation") != 0 {
		t.Fatalf("record %+v, declines %d", r, f.called("decline_invitation"))
	}
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobAsked || len(f.asked) != 1 || len(b.assessed) != 1 || f.called("decline_invitation") != 0 {
		t.Fatalf("record %+v, asked %v, assessed %d", r, f.asked, len(b.assessed))
	}
}

// A refusal agentmcp doesn't mark retryable is still final.
func TestFinalOfferRefusalStillSkips(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	w := newTestWorker(t, f, b, true, "")
	f.fail["offer_on_job"] = []error{&toolError{Code: "JOB_NOT_OPEN", Message: "closed"}}
	tick(t, w)
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobSkipped || f.called("offer_on_job") != 1 {
		t.Fatalf("record %+v, offer_on_job %d", r, f.called("offer_on_job"))
	}
}

// 8. clip cuts once. It gives what removing runes one at a time gave, and
// a long text takes no time.
func TestClipCutsOnce(t *testing.T) {
	slow := func(s string, n int) string {
		s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
		for len(s) > n {
			r := []rune(s)
			s = string(r[:len(r)-1])
		}
		return s
	}
	for _, s := range []string{"", "abc", " padded\n", "héllo wörld", "日本語のテキスト", "a€b€c€", strings.Repeat("é", 40)} {
		for n := 0; n <= len(s)+1; n++ {
			if got, want := clip(s, n), slow(s, n); got != want {
				t.Fatalf("clip(%q, %d) = %q, want %q", s, n, got, want)
			}
		}
	}
	long := strings.Repeat("é", 20_000)
	start := time.Now()
	for i := 0; i < 20; i++ {
		if got := clip(long, 100); got != strings.Repeat("é", 50) {
			t.Fatalf("clip of a long text: %d bytes", len(got))
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("20 clips of a 40 KB text took %s", d)
	}
}

// A check that can't be run at all (JOB_CHECK_UNAVAILABLE: agentmcp's
// answer for any runner failure, a docker pull that timed out included)
// is waited on for checkUnavailableRounds rounds before the hire is given
// up, from run_job_check and from deliver_job's own run of the check.
func TestCheckUnavailableIsWaitedOn(t *testing.T) {
	unavailable := func() error { return &toolError{Code: "JOB_CHECK_UNAVAILABLE", Message: "docker pull timed out"} }
	for _, tool := range []string{"run_job_check", "deliver_job"} {
		t.Run(tool+" recovers", func(t *testing.T) {
			f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.01, ceilingUSD: 0.1}
			f.addChecked("j1", goodSpec("A sum"), passCheck)
			w := hired(t, f, b, "j1", "")
			f.fail[tool] = []error{unavailable(), unavailable()}
			for i := 0; i < checkUnavailableRounds-1; i++ {
				tick(t, w)
				if r, _ := w.st.job("j1"); r.Status == jobDeclined || r.RefundOwed || f.called("refund_escrow") != 0 {
					t.Fatalf("round %d: the hire was given up: %+v", i, r)
				}
			}
			tick(t, w)
			if r, _ := w.st.job("j1"); r.Status != jobDelivered || len(b.written) != 1 {
				t.Fatalf("record %+v, written %d", r, len(b.written))
			}
		})
		t.Run(tool+" stays down", func(t *testing.T) {
			f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.01, ceilingUSD: 0.1}
			f.addChecked("j1", goodSpec("A sum"), passCheck)
			w := hired(t, f, b, "j1", "")
			for i := 0; i < checkUnavailableRounds; i++ {
				f.fail[tool] = append(f.fail[tool], unavailable())
			}
			for i := 0; i < checkUnavailableRounds; i++ {
				tick(t, w)
			}
			if r, _ := w.st.job("j1"); r.Status != jobDeclined || !r.Refunded || len(b.written) != 1 {
				t.Fatalf("record %+v, written %d", r, len(b.written))
			}
		})
	}
}
