package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// passesIfRevised is a check that fails the first draft.
func passesIfRevised(content string) (bool, string) {
	if strings.HasPrefix(content, "revised: ") {
		return true, "ok"
	}
	return false, "FAIL: expected a revised answer"
}

func checkedWorker(t *testing.T, f *fakeWallet, b *fakeBrain, path string) *worker {
	w := newTestWorker(t, f, b, true, path)
	w.cfg.checkedJobs = true
	return w
}

func TestCheckedJobIsDeliveredWhenItsCheckPasses(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.05, ceilingUSD: 0.2}
	f.addChecked("j1", goodSpec("Sort function"), func(string) (bool, string) { return true, "ok" })
	w := checkedWorker(t, f, b, "")
	tick(t, w)
	if f.offers["j1"] == "" {
		t.Fatalf("no offer on a checked job with --checked-jobs: %+v", w.st.Jobs["j1"])
	}
	if b.views[0].Check == nil {
		t.Fatal("the model wasn't shown the job's check")
	}
	f.hire("j1", true)
	tick(t, w)
	if f.delivers["j1"] != "the work for Sort function" || f.called("run_job_check") != 1 || len(b.revised) != 0 {
		t.Fatalf("delivered %q, checks %d, revisions %d", f.delivers["j1"], f.called("run_job_check"), len(b.revised))
	}
	if got := f.args["run_job_check"][0]["content"]; got != "the work for Sort function" {
		t.Fatalf("the check ran on %q", got)
	}
}

func TestFailingCheckGoesBackToTheModelOnce(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.05, ceilingUSD: 0.2}
	f.addChecked("j1", goodSpec("Sort function"), passesIfRevised)
	w := checkedWorker(t, f, b, "")
	tick(t, w)
	f.hire("j1", true)
	tick(t, w)
	if f.delivers["j1"] != "revised: the work for Sort function" {
		t.Fatalf("delivered %q", f.delivers["j1"])
	}
	if len(b.revised) != 1 || b.outputs[0] != "FAIL: expected a revised answer" || f.called("run_job_check") != 2 {
		t.Fatalf("revisions %d, outputs %q, checks %d", len(b.revised), b.outputs, f.called("run_job_check"))
	}
	// assess, write and revise are all counted against the job.
	if r, _ := w.st.job("j1"); r.Status != jobDelivered || !r.Revised || r.CostUSD < 0.149 || r.CostUSD > 0.151 || r.WorkHash != sha("revised: the work for Sort function") {
		t.Fatalf("record %+v", r)
	}
}

func TestWorkStillFailingItsCheckIsNeverDelivered(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.05, ceilingUSD: 0.2}
	f.addChecked("j1", goodSpec("Sort function"), func(string) (bool, string) { return false, "FAIL" })
	path := filepath.Join(t.TempDir(), "state.json")
	w := checkedWorker(t, f, b, path)
	tick(t, w)
	f.hire("j1", true)
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobDeclined || !strings.Contains(r.Reason, "after one revision") {
		t.Fatalf("record %+v", r)
	}
	// A restart, and more rounds, buy no second revision and send nothing.
	w2 := checkedWorker(t, f, b, path)
	tick(t, w2)
	tick(t, w2)
	if len(b.revised) != 1 || len(b.written) != 1 || f.called("deliver_job") != 0 {
		t.Fatalf("revisions %d, written %d, deliver calls %d", len(b.revised), len(b.written), f.called("deliver_job"))
	}
}

func TestACrashMidRevisionBuysNoSecondOne(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, ceilingUSD: 0.2}
	f.addChecked("j1", goodSpec("Sort function"), func(string) (bool, string) { return false, "FAIL" })
	path := filepath.Join(t.TempDir(), "state.json")
	w := checkedWorker(t, f, b, path)
	tick(t, w)
	f.hire("j1", true)
	// As a crash would leave it: written, the revision marked, no new work.
	r, _ := w.st.job("j1")
	r.Status, r.Work, r.Revised = jobWritten, "the work for Sort function", true
	if err := w.st.put("j1", r); err != nil {
		t.Fatal(err)
	}
	tick(t, checkedWorker(t, f, b, path))
	if len(b.revised) != 0 || len(b.written) != 0 || f.called("deliver_job") != 0 {
		t.Fatalf("revisions %d, written %d, deliver calls %d", len(b.revised), len(b.written), f.called("deliver_job"))
	}
}

func TestRevisionOverTheJobsCapIsNotBought(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.3, ceilingUSD: 0.3}
	f.addChecked("j1", goodSpec("Sort function"), passesIfRevised)
	w := checkedWorker(t, f, b, "")
	tick(t, w) // assess: $0.30
	f.hire("j1", true)
	tick(t, w) // write: $0.60 spent, so a $0.30 revision fits the $1 cap
	if len(b.revised) != 1 {
		t.Fatalf("a revision that fits the cap wasn't made: %+v", w.st.Jobs["j1"])
	}

	f, b = newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.4, ceilingUSD: 0.4}
	f.addChecked("j1", goodSpec("Sort function"), passesIfRevised)
	w = checkedWorker(t, f, b, "")
	tick(t, w)
	f.hire("j1", true)
	tick(t, w) // $0.80 spent: a $0.40 revision doesn't fit $1
	if len(b.revised) != 0 || f.called("deliver_job") != 0 {
		t.Fatalf("revisions %d, deliver calls %d", len(b.revised), f.called("deliver_job"))
	}
	if r, _ := w.st.job("j1"); r.Status != jobDeclined || !strings.Contains(r.Reason, "cap") {
		t.Fatalf("record %+v", r)
	}
}

func TestChecksOffAtTheWalletDeliversNothing(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, ceilingUSD: 0.2}
	f.addChecked("j1", goodSpec("Sort function"), func(string) (bool, string) { return true, "ok" })
	f.checksOff = true
	w := checkedWorker(t, f, b, "")
	tick(t, w)
	f.hire("j1", true)
	tick(t, w)
	if f.called("deliver_job") != 0 {
		t.Fatal("delivered work whose check couldn't be run")
	}
	if r, _ := w.st.job("j1"); r.Status != jobDeclined || !strings.Contains(r.Reason, "JOB_CHECKS_OFF") {
		t.Fatalf("record %+v", r)
	}
}

func TestAsksOneQuestionAndReconsidersOnTheAnswer(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{complete: true, costEach: 0.01, ceilingUSD: 0.1, actions: map[string][]string{"j1": {actAsk, actTake}}}
	f.add("j1", goodSpec("Seat rule summary"))
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	if f.asked["j1"] != "Which seat rule version do you mean?" || f.called("offer_on_job") != 0 {
		t.Fatalf("asked %q, offers %d", f.asked["j1"], f.called("offer_on_job"))
	}
	if r, _ := w.st.job("j1"); r.Status != jobAsked || r.QuestionID != "qj1" {
		t.Fatalf("record %+v", r)
	}
	if !b.views[0].MayAsk {
		t.Fatal("the first look couldn't ask")
	}
	// No answer yet: nothing is asked of the model or the poster again.
	tick(t, w)
	if len(b.assessed) != 1 || f.called("ask_about_job") != 1 {
		t.Fatalf("assessed %d, asked %d while waiting", len(b.assessed), f.called("ask_about_job"))
	}
	f.answer("j1", "The one live since block 396,000.")
	tick(t, w)
	if len(b.assessed) != 2 || f.offers["j1"] != "0.2 AETH" {
		t.Fatalf("assessed %d, offers %v", len(b.assessed), f.offers)
	}
	v := b.views[1]
	if v.MayAsk || len(v.Questions) != 1 || v.Questions[0].Answer != "The one live since block 396,000." || !v.Questions[0].Yours {
		t.Fatalf("the second look saw %+v", v)
	}
	if r, _ := w.st.job("j1"); r.Status != jobOffered || r.CostUSD != 0.02 {
		t.Fatalf("record %+v", r)
	}
}

func TestNeverAsksASecondQuestion(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{ceilingUSD: 0.1, actions: map[string][]string{"j1": {actAsk}}}
	f.add("j1", goodSpec("Seat rule summary"))
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	f.answer("j1", "Either.")
	tick(t, w)
	tick(t, w)
	if f.called("ask_about_job") != 1 || len(b.assessed) != 2 {
		t.Fatalf("asked %d times, assessed %d", f.called("ask_about_job"), len(b.assessed))
	}
	if r, _ := w.st.job("j1"); r.Status != jobSkipped || !strings.Contains(r.Reason, "still isn't sure") {
		t.Fatalf("record %+v", r)
	}
}

func TestPendingQuestionIsRetriedWithoutTheModel(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{ceilingUSD: 0.1, actions: map[string][]string{"j1": {actAsk}}}
	f.add("j1", goodSpec("Seat rule summary"))
	f.pending["ask_about_job"] = 1
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobAsking {
		t.Fatalf("after a pending question: %+v", r)
	}
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobAsked || len(b.assessed) != 1 || f.called("ask_about_job") != 2 {
		t.Fatalf("record %+v, assessed %d, ask calls %d", r, len(b.assessed), f.called("ask_about_job"))
	}
	if a := f.args["ask_about_job"]; a[0]["question"] != a[1]["question"] {
		t.Fatalf("the retry asked something else: %v", a)
	}
}

func TestDryRunAsksNothing(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{ceilingUSD: 0.1, actions: map[string][]string{"j1": {actAsk}}}
	f.add("j1", goodSpec("Seat rule summary"))
	w := newTestWorker(t, f, b, false, "")
	tick(t, w)
	tick(t, w)
	if f.called("ask_about_job") != 0 || len(b.assessed) != 1 {
		t.Fatalf("ask calls %d, assessed %d", f.called("ask_about_job"), len(b.assessed))
	}
	if r, _ := w.st.job("j1"); r.Status != jobWouldAsk || r.Question == "" {
		t.Fatalf("record %+v", r)
	}
}

func TestQuestionIsClippedToTheBoardsLimit(t *testing.T) {
	if got := clipBytes(strings.Repeat("é", 150), maxQuestionBytes); len(got) != 200 || !strings.HasPrefix(got, "é") {
		t.Fatalf("clipped to %d bytes", len(got))
	}
	if got := clipTail(strings.Repeat("é", 150), 101); len(got) != 100 {
		t.Fatalf("tail is %d bytes", len(got))
	}
}

func TestProfileIsPublishedOnceAndOnlyLive(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{ceilingUSD: 0.1}
	path := filepath.Join(t.TempDir(), "state.json")
	dry := newTestWorker(t, f, b, false, "")
	dry.cfg.profile = newProfile("Spanish translation, summaries", "aether1arbiter")
	tick(t, dry)
	if f.called("describe_agent") != 0 {
		t.Fatal("a dry run published a profile")
	}
	f.pending["describe_agent"] = 1
	w := newTestWorker(t, f, b, true, path)
	w.cfg.profile = newProfile("Spanish translation, summaries", "aether1arbiter")
	tick(t, w) // pending
	tick(t, w) // confirmed
	tick(t, w)
	if f.called("describe_agent") != 2 || len(f.profiles) != 1 {
		t.Fatalf("describe_agent calls %d, published %d", f.called("describe_agent"), len(f.profiles))
	}
	got := f.profiles[0]
	if !strings.Contains(got["summary"].(string), "AI-written") {
		t.Fatalf("the profile doesn't say the work is AI-written: %q", got["summary"])
	}
	if skills := got["skills"].([]string); len(skills) != 2 || skills[0] != "spanish translation" || skills[1] != "summaries" {
		t.Fatalf("skills %v", got["skills"])
	}
	if arb := got["arbiters"].([]string); len(arb) != 1 || arb[0] != "aether1arbiter" {
		t.Fatalf("arbiters %v", got["arbiters"])
	}
	// A restart with the same profile sends nothing; a changed one is published.
	w2 := newTestWorker(t, f, b, true, path)
	w2.cfg.profile = newProfile("Spanish translation, summaries", "aether1arbiter")
	tick(t, w2)
	if f.called("describe_agent") != 2 {
		t.Fatal("a restart published the same profile again")
	}
	w3 := newTestWorker(t, f, b, true, path)
	w3.cfg.profile = newProfile("French translation", "")
	tick(t, w3)
	if len(f.profiles) != 2 || f.profiles[1]["arbiters"].([]string)[0] != "none" {
		t.Fatalf("published %v", f.profiles)
	}
}

func TestProfileFromSkills(t *testing.T) {
	p := newProfile("", "")
	want := []string{"short written work", "summaries", "explanations", "translations", "editing", "documentation", "reviews of text"}
	if strings.Join(p.Skills, "|") != strings.Join(want, "|") {
		t.Fatalf("default skills %q", p.Skills)
	}
	p = newProfile("Résumés; C++ reviews, "+strings.Repeat("x", 40)+", a,b,c,d,e,f,g,h,i,j,k\nline two "+strings.Repeat("long ", 80), "")
	if len(p.Skills) != maxProfileSkills || p.Skills[0] != "c++ reviews" {
		t.Fatalf("skills %q", p.Skills)
	}
	if n := len([]rune(p.Summary)); n > maxProfileSummary || strings.ContainsAny(p.Summary, "\n\r") || !strings.HasPrefix(p.Summary, "AI-written") {
		t.Fatalf("summary (%d characters) %q", n, p.Summary)
	}
	for _, s := range p.Skills {
		if !skillPattern.MatchString(s) {
			t.Fatalf("skill %q isn't in the board's form", s)
		}
	}
}

func TestInvitedJobsComeFirstAndUnwantedOnesAreDeclined(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{ceilingUSD: 0.1, actions: map[string][]string{"yes": {actTake}, "no": {actSkip}, "open": {actTake}}}
	f.add("open", goodSpec("Open job"))
	f.add("yes", goodSpec("Invited, wanted"))
	f.add("no", goodSpec("Invited, unwanted"))
	usdc := goodSpec("Invited, in USDC")
	usdc.Budget = "2 USDC"
	f.add("usdc", usdc)
	for _, id := range []string{"yes", "no", "usdc"} {
		f.invite(id)
	}
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	if len(b.assessed) != 3 || b.assessed[2] != "open" {
		t.Fatalf("assessed %v, want the two invited jobs before the open one", b.assessed)
	}
	if f.offers["yes"] == "" || f.offers["open"] == "" {
		t.Fatalf("offers %v", f.offers)
	}
	if f.declined["no"] != 1 || f.declined["usdc"] != 1 || f.declined["yes"] != 0 {
		t.Fatalf("declined %v", f.declined)
	}
	tick(t, w)
	if f.called("decline_invitation") != 2 {
		t.Fatalf("decline calls %d after a second round", f.called("decline_invitation"))
	}
	if r, _ := w.st.job("no"); !r.InviteDeclined || r.Status != jobSkipped {
		t.Fatalf("record %+v", r)
	}
}

func TestInvitationToAJobAlreadySkippedIsDeclined(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: false, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Write malware"))
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	f.invite("j1")
	tick(t, w)
	if f.declined["j1"] != 1 || len(b.assessed) != 1 {
		t.Fatalf("declined %v, assessed %d", f.declined, len(b.assessed))
	}
}

func TestDryRunDeclinesNoInvitation(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: false, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Write malware"))
	f.invite("j1")
	w := newTestWorker(t, f, b, false, "")
	tick(t, w)
	if f.called("decline_invitation") != 0 || len(b.assessed) != 1 {
		t.Fatalf("decline calls %d, assessed %d", f.called("decline_invitation"), len(b.assessed))
	}
}

func TestSettlementIsRecordedAndReported(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.05, ceilingUSD: 0.2, actions: map[string][]string{"ask": {actAsk}, "no": {actSkip}}}
	paid := goodSpec("Paid job")
	paid.Budget = "1.5 AETH"
	f.add("paid", paid)
	f.add("wait", goodSpec("Unpaid job"))
	f.add("back", goodSpec("Refunded job"))
	f.add("ask", goodSpec("Vague job"))
	f.add("no", goodSpec("Write malware"))
	path := filepath.Join(t.TempDir(), "state.json")
	w := newTestWorker(t, f, b, true, path)
	tick(t, w)
	for _, id := range []string{"paid", "wait", "back"} {
		f.hire(id, true)
	}
	f.jobs["paid"].detail.Hire.Amount = "1500000uaeth" // the hire locks the offer
	tick(t, w)
	f.settle("paid", "released")
	f.settle("back", "refunded")
	tick(t, w)
	for id, want := range map[string]string{"paid": settledPaid, "wait": "", "back": settledRefunded} {
		if r, _ := w.st.job(id); r.Status != jobDelivered || r.Settled != want {
			t.Fatalf("%s: %+v", id, r)
		}
	}
	gets := f.called("get_job")
	tick(t, w)
	if f.called("get_job") != gets {
		t.Fatalf("a settled job was read again: %d more get_job calls", f.called("get_job")-gets)
	}

	st, err := openState(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	report(&out, st)
	text := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{
		"delivered 3", "asked 1", "skipped 1",
		"2026-12-29 0.4000", "total 0.4000",
		"paid 1 1.5 AETH", "awaiting payment 1 0.2 AETH", "refunded to the buyer 1 0.2 AETH",
		"asked: Which seat rule version do you mean?",
		"Model spend across these jobs: $0.4000",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the report lacks %q:\n%s", want, out.String())
		}
	}
}

func TestAskedJobThatClosesIsLost(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{ceilingUSD: 0.1, actions: map[string][]string{"j1": {actAsk}}}
	f.add("j1", goodSpec("Seat rule summary"))
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	f.answer("j1", "Never mind.")
	f.jobs["j1"].summary.State, f.jobs["j1"].detail.State = "closed", "closed"
	w.now = func() time.Time { return time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC) }
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobLost || len(b.assessed) != 1 {
		t.Fatalf("record %+v, assessed %d", r, len(b.assessed))
	}
}

func TestSpecNotYetOnTheHostIsLookedAtAgain(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, ceilingUSD: 0.1}
	j := f.add("j1", goodSpec("Seat rule summary"))
	spec := j.detail.Spec
	j.summary.SpecAvailable, j.detail.Spec = false, nil
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	if _, seen := w.st.job("j1"); seen || len(b.assessed) != 0 {
		t.Fatalf("a job without its spec was recorded or assessed: %+v", w.st.Jobs["j1"])
	}
	j.summary.SpecAvailable, j.detail.Spec = true, spec
	tick(t, w)
	if f.offers["j1"] == "" {
		t.Fatal("no offer once the host had the spec")
	}
}

// Questions are public memos the model writes under the operator's
// account, so they are sent only with --ask-questions. Without it the
// model is told it can't ask, and an "ask" all the same is a skip whose
// reason says why.
func TestWithoutAskQuestionsAnAskIsASkip(t *testing.T) {
	for _, live := range []bool{true, false} {
		f, b := newWallet(t), &fakeBrain{complete: true, costEach: 0.01, ceilingUSD: 0.1, actions: map[string][]string{"j1": {actAsk, actTake}}}
		f.add("j1", goodSpec("Seat rule summary"))
		w := newTestWorker(t, f, b, live, "")
		w.cfg.askQuestions = false
		tick(t, w)
		tick(t, w)
		tick(t, w)
		if f.called("ask_about_job") != 0 || f.called("offer_on_job") != 0 || len(f.asked) != 0 {
			t.Fatalf("live %v: asked %d times, offered %d", live, f.called("ask_about_job"), f.called("offer_on_job"))
		}
		if len(b.assessed) != 1 || b.views[0].MayAsk {
			t.Fatalf("live %v: assessed %d times, mayAsk %v", live, len(b.assessed), b.views[0].MayAsk)
		}
		r, _ := w.st.job("j1")
		if r.Status != jobSkipped || r.Question != "" || !strings.Contains(r.Reason, "questions are off (--ask-questions)") {
			t.Fatalf("live %v: record %+v", live, r)
		}
	}
}

// Publishing a profile announces the account on the chain, so a worker
// with no profile configured (the default: no --profile) publishes none,
// however long it runs and whatever else it does.
func TestWithoutProfileNothingIsPublished(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	path := filepath.Join(t.TempDir(), "state.json")
	w := newTestWorker(t, f, b, true, path)
	tick(t, w)
	tick(t, w)
	w = newTestWorker(t, f, b, true, path) // a restart
	tick(t, w)
	if f.called("describe_agent") != 0 || len(f.profiles) != 0 || w.st.profile() != "" {
		t.Fatalf("published %d times, state profile %q", f.called("describe_agent"), w.st.profile())
	}
	if f.offers["j1"] == "" {
		t.Fatal("the worker made no offer")
	}
}
