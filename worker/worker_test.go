package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	selfAddr  = "aether1worker"
	otherAddr = "aether1poster"
)

// fakeWallet answers agentmcp's tools from a table of jobs.
type fakeWallet struct {
	t        *testing.T
	jobs     map[string]*fakeJob
	calls    []string
	offers   map[string]string // jobId -> price
	delivers map[string]string // jobId -> content
	pending  map[string]int    // tool -> how many more calls answer "pending"

	args      map[string][]map[string]any // tool -> the arguments of each call
	asked     map[string]string           // jobId -> question
	declined  map[string]int              // jobId -> decline_invitation calls
	profiles  []map[string]any            // describe_agent calls that sent something
	checksOff bool                        // run_job_check answers JOB_CHECKS_OFF

	// jobChecks is what job_inbox reports as the wallet's --job-checks:
	// "docker" when empty, nothing at all for "absent" (an older agentmcp).
	jobChecks string
	// fail makes a tool's next calls return these errors, one a call,
	// before the call does anything.
	fail       map[string][]error
	refunds    map[uint64]int // escrow id -> refund_escrow calls that refunded
	nextEscrow uint64
}

// retryableErr is an error agentmcp marks retryable.
func retryableErr(code string) error {
	return &toolError{Code: code, Message: "try again", Retryable: true}
}

type fakeJob struct {
	summary jobSummary
	detail  jobDetail
	invited bool
	// check, when set, is the job's check: whether it passes content, and
	// what it prints.
	check func(content string) (bool, string)
}

func newWallet(t *testing.T) *fakeWallet {
	return &fakeWallet{t: t, jobs: map[string]*fakeJob{}, offers: map[string]string{}, delivers: map[string]string{}, pending: map[string]int{},
		args: map[string][]map[string]any{}, asked: map[string]string{}, declined: map[string]int{},
		fail: map[string][]error{}, refunds: map[uint64]int{}}
}

// addChecked adds a job with a check.
func (f *fakeWallet) addChecked(id string, spec specDTO, check func(string) (bool, string)) *fakeJob {
	spec.Check = map[string]any{"image": "img@sha256:00", "command": []string{"sh", "/aether/check"}}
	j := f.add(id, spec)
	j.summary.Checked, j.check = true, check
	return j
}

// invite makes job id one whose poster invited the worker.
func (f *fakeWallet) invite(id string) {
	f.jobs[id].invited, f.jobs[id].summary.InvitedYou = true, true
}

// answer answers the worker's question on job id.
func (f *fakeWallet) answer(id, text string) {
	f.jobs[id].detail.Questions[0].Answer = text
}

// settle ends the escrow of job id's hire.
func (f *fakeWallet) settle(id, status string) {
	f.jobs[id].detail.Escrow.Status = status
}

func (f *fakeWallet) add(id string, spec specDTO) *fakeJob {
	j := &fakeJob{
		summary: jobSummary{ID: id, State: "open", Title: spec.Title, Budget: spec.Budget, DeliverWithin: spec.DeliverWithin, SpecAvailable: true, Poster: otherAddr, YourRole: "none"},
		detail:  jobDetail{ID: id, State: "open", Poster: otherAddr, YourRole: "none", Spec: &spec},
	}
	f.jobs[id] = j
	return j
}

// hire makes the worker the hired seller of job id.
func (f *fakeWallet) hire(id string, protected bool) {
	j := f.jobs[id]
	j.summary.State, j.summary.YourRole = "hired", "hired_seller"
	j.detail.State, j.detail.YourRole = "hired", "hired_seller"
	j.detail.SellerProtected = &protected
	onExpiry := "refund"
	if protected {
		onExpiry = "release"
	}
	f.nextEscrow++
	j.detail.Hire = &hireDTO{EscrowID: f.nextEscrow, Seller: selfAddr, Amount: "200000uaeth", OnExpiry: onExpiry,
		ExpiresAt: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC).Unix()}
	j.detail.Escrow = &struct {
		Status string `json:"status"`
	}{Status: "open"}
}

func (f *fakeWallet) called(tool string) int {
	n := 0
	for _, c := range f.calls {
		if c == tool {
			n++
		}
	}
	return n
}

func (f *fakeWallet) call(_ context.Context, tool string, args map[string]any, out any) error {
	f.calls = append(f.calls, tool)
	f.args[tool] = append(f.args[tool], args)
	if _, ok := args["allowFailingCheck"]; ok {
		f.t.Fatalf("%s was passed allowFailingCheck", tool)
	}
	if q := f.fail[tool]; len(q) > 0 {
		f.fail[tool] = q[1:]
		return q[0]
	}
	var res any
	switch tool {
	case "refund_escrow":
		if f.pending[tool] > 0 {
			f.pending[tool]--
			res = actionResult{Status: "pending"}
			break
		}
		id := uint64(0)
		switch v := args["id"].(type) {
		case uint64:
			id = v
		default:
			f.t.Fatalf("refund_escrow id is a %T", v)
		}
		var job *fakeJob
		for _, j := range f.jobs {
			if j.detail.Hire != nil && j.detail.Hire.EscrowID == id {
				job = j
			}
		}
		switch {
		case job == nil:
			return &toolError{Code: "ESCROW_NOT_FOUND", Message: "no such escrow"}
		case job.detail.Escrow.Status != "open":
			res = actionResult{Status: job.detail.Escrow.Status, Message: "already settled"}
		default:
			job.detail.Escrow.Status = "refunded"
			f.refunds[id]++
			res = actionResult{Status: "confirmed", TxHash: "REFUND"}
		}
	case "describe_agent":
		if f.pending[tool] > 0 {
			f.pending[tool]--
			res = actionResult{Status: "pending"}
			break
		}
		if len(f.profiles) > 0 && fmt.Sprint(f.profiles[len(f.profiles)-1]) == fmt.Sprint(args) {
			res = actionResult{Status: "already_described"}
			break
		}
		f.profiles = append(f.profiles, args)
		res = actionResult{Status: "confirmed", TxHash: "ABOUT"}
	case "ask_about_job":
		if f.pending[tool] > 0 {
			f.pending[tool]--
			res = actionResult{Status: "pending"}
			break
		}
		id := args["jobId"].(string)
		f.asked[id] = args["question"].(string)
		f.jobs[id].detail.Questions = append(f.jobs[id].detail.Questions, struct {
			ID     string `json:"id"`
			Asker  string `json:"asker"`
			Text   string `json:"text"`
			Answer string `json:"answer"`
		}{ID: "q" + id, Asker: selfAddr, Text: args["question"].(string)})
		res = actionResult{Status: "confirmed", TxHash: "ASK" + id, QuestionID: "q" + id}
	case "decline_invitation":
		id := args["jobId"].(string)
		f.declined[id]++
		f.jobs[id].invited = false
		res = actionResult{Status: "confirmed", TxHash: "DECLINE" + id}
	case "run_job_check":
		if f.checksOff {
			return &toolError{Code: "JOB_CHECKS_OFF", Message: "job checks are off on this server"}
		}
		passed, output := f.jobs[args["jobId"].(string)].check(args["content"].(string))
		res = map[string]any{"result": map[string]any{"passed": passed, "exitCode": map[bool]int{true: 0, false: 1}[passed], "output": output}}
	case "get_balance":
		res = map[string]any{"address": selfAddr}
	case "find_jobs":
		var list []jobSummary
		for _, j := range f.jobs {
			mine := j.summary.YourRole != "none"
			switch {
			case args["invited"] == true:
				if j.invited && j.summary.State == "open" {
					list = append(list, j.summary)
				}
			case args["mine"] == true && mine || args["mine"] != true && j.summary.State == "open":
				list = append(list, j.summary)
			}
		}
		res = map[string]any{"jobs": list}
	case "get_job":
		res = f.jobs[args["jobId"].(string)].detail
	case "job_inbox":
		var items []map[string]any
		for id, j := range f.jobs {
			open := j.detail.Escrow != nil && j.detail.Escrow.Status == "open"
			switch {
			case j.detail.YourRole == "hired_seller" && len(j.detail.Deliveries) == 0:
				items = append(items, map[string]any{"jobId": id, "kind": "deliver"})
			case j.detail.YourRole == "hired_seller" && open:
				items = append(items, map[string]any{"jobId": id, "kind": "awaiting_payment"})
			case j.invited && j.detail.YourRole == "none":
				items = append(items, map[string]any{"jobId": id, "kind": "invited"})
			}
			if j.detail.YourRole == "none" && len(j.detail.Questions) > 0 && j.detail.Questions[0].Answer != "" {
				items = append(items, map[string]any{"jobId": id, "kind": "answered"})
			}
		}
		inbox := map[string]any{"items": items, "jobChecks": "docker"}
		switch f.jobChecks {
		case "":
		case "absent":
			delete(inbox, "jobChecks")
		default:
			inbox["jobChecks"] = f.jobChecks
		}
		res = inbox
	case "offer_on_job":
		if f.pending[tool] > 0 {
			f.pending[tool]--
			res = actionResult{Status: "pending"}
			break
		}
		id := args["jobId"].(string)
		f.offers[id] = args["price"].(string)
		f.jobs[id].detail.Offers = append(f.jobs[id].detail.Offers, struct {
			Seller string `json:"seller"`
			Price  string `json:"price"`
		}{selfAddr, args["price"].(string)})
		f.jobs[id].summary.YourRole, f.jobs[id].detail.YourRole = "offered", "offered"
		res = actionResult{Status: "confirmed", TxHash: "OFFER" + id}
	case "deliver_job":
		if f.pending[tool] > 0 {
			f.pending[tool]--
			res = actionResult{Status: "pending"}
			break
		}
		id := args["jobId"].(string)
		if c := f.jobs[id].check; c != nil {
			if ok, _ := c(args["content"].(string)); !ok {
				return &toolError{Code: "CHECK_FAILED", Message: "the job's check fails this work"}
			}
		}
		f.delivers[id] = args["content"].(string)
		f.jobs[id].detail.Deliveries = append(f.jobs[id].detail.Deliveries, struct {
			Seller string `json:"seller"`
		}{selfAddr})
		res = actionResult{Status: "confirmed", TxHash: "DELIVER" + id}
	default:
		f.t.Fatalf("unexpected tool %s", tool)
	}
	b, _ := json.Marshal(res)
	return json.Unmarshal(b, out)
}

// fakeBrain decides and writes by rule, and counts its calls.
type fakeBrain struct {
	take       bool
	complete   bool
	costEach   float64
	ceilingUSD float64
	assessed   []string
	written    []string
	revised    []string
	// actions, when a job has some, are what assess answers for it, one
	// per call (the last one repeats).
	actions map[string][]string
	views   []jobView // every job assess was shown
	// outputs are the check outputs revise was given.
	outputs []string
	// writeErr and reviseErr, when set, are what write and revise return,
	// after costEach was spent.
	writeErr, reviseErr error
}

func (b *fakeBrain) assess(_ context.Context, j jobView) (decision, usage, error) {
	b.assessed = append(b.assessed, j.ID)
	b.views = append(b.views, j)
	action := map[bool]string{true: actTake, false: actSkip}[b.take]
	if seq := b.actions[j.ID]; len(seq) > 0 {
		action = seq[0]
		if len(seq) > 1 {
			b.actions[j.ID] = seq[1:]
		}
	}
	return decision{Action: action, Reason: "fits", Note: "within the day", Question: "Which seat rule\nversion do you mean?"}, usage{CostUSD: b.costEach}, nil
}

func (b *fakeBrain) write(_ context.Context, j jobView) (work, usage, error) {
	b.written = append(b.written, j.ID)
	if b.writeErr != nil {
		return work{}, usage{CostUSD: b.costEach}, b.writeErr
	}
	if !b.complete {
		return work{Complete: false, Reason: "needs live data"}, usage{CostUSD: b.costEach}, nil
	}
	return work{Complete: true, Content: "the work for " + j.Title}, usage{CostUSD: b.costEach}, nil
}

func (b *fakeBrain) revise(_ context.Context, j jobView, prior, output string) (work, usage, error) {
	b.revised = append(b.revised, j.ID)
	b.outputs = append(b.outputs, output)
	if b.reviseErr != nil {
		return work{}, usage{CostUSD: b.costEach}, b.reviseErr
	}
	return work{Complete: true, Content: "revised: " + prior}, usage{CostUSD: b.costEach}, nil
}

func (b *fakeBrain) ceiling(jobView, callKind, int) float64 { return b.ceilingUSD }

func newTestWorker(t *testing.T, f *fakeWallet, b brain, live bool, path string) *worker {
	t.Helper()
	if path == "" {
		path = filepath.Join(t.TempDir(), "state.json")
	}
	st, err := openState(path)
	if err != nil {
		t.Fatal(err)
	}
	return &worker{cfg: config{live: live, minPrice: big.NewRat(1, 100), maxPrice: big.NewRat(50, 1), maxPerDayUSD: 5, maxPerJobUSD: 1,
		maxOpenOffers: 5, maxSpecBytes: 16 << 10, minDeliver: time.Hour, offerTTL: 72 * time.Hour, maxPayWait: 30 * 24 * time.Hour, trustedArbiter: "aether1arbiter", askQuestions: true},
		tools: f, brain: b, st: st, now: func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) }}
}

func goodSpec(title string) specDTO {
	return specDTO{Title: title, Description: "Summarise the seat rule in 200 words.", Budget: "0.2 AETH", DeliverWithin: "48h"}
}

func tick(t *testing.T, w *worker) {
	t.Helper()
	if err := w.tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestDryRunSendsNothing(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	w := newTestWorker(t, f, b, false, "")
	tick(t, w)
	tick(t, w)
	for _, c := range f.calls {
		switch c {
		case "get_balance", "job_inbox", "find_jobs", "get_job": // read-only
		default:
			t.Fatalf("a dry run called %s: %v", c, f.calls)
		}
	}
	if len(b.assessed) != 1 {
		t.Fatalf("assessed %d times, want once across two rounds", len(b.assessed))
	}
	if r, _ := w.st.job("j1"); r.Status != "would_offer" || r.Price != "0.2 AETH" {
		t.Fatalf("record %+v", r)
	}
}

func TestOffersTheBudgetOnce(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.01, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	tick(t, w)
	if f.offers["j1"] != "0.2 AETH" || f.called("offer_on_job") != 1 || len(b.assessed) != 1 {
		t.Fatalf("offers %v, offer calls %d, assessed %d", f.offers, f.called("offer_on_job"), len(b.assessed))
	}
	if r, _ := w.st.job("j1"); r.Status != jobOffered || r.TxHash != "OFFERj1" || r.CostUSD != 0.01 || r.Note != "AI-written. within the day" {
		t.Fatalf("record %+v", r)
	}
}

func TestPendingOfferIsRetriedWithoutTheModel(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	f.pending["offer_on_job"] = 1
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != "offering" {
		t.Fatalf("after a pending offer: %+v", r)
	}
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobOffered || len(b.assessed) != 1 || f.called("offer_on_job") != 2 {
		t.Fatalf("record %+v, assessed %d, offer calls %d", r, len(b.assessed), f.called("offer_on_job"))
	}
}

func TestFiltersSkipWithoutTheModel(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, ceilingUSD: 0.1}
	usdc := goodSpec("Paid in USDC")
	usdc.Budget = "2 USDC"
	f.add("usdc", usdc)
	cheap := goodSpec("Too cheap")
	cheap.Budget = "0.001 AETH"
	f.add("cheap", cheap)
	rich := goodSpec("Too dear")
	rich.Budget = "500 AETH"
	f.add("rich", rich)
	rush := goodSpec("In a rush")
	rush.DeliverWithin = "30m"
	f.add("rush", rush)
	arb := goodSpec("Strange arbiter")
	arb.Arbiter = "aether1someoneelse"
	f.add("arb", arb)
	big := goodSpec("Huge")
	big.Description = strings.Repeat("x", 20<<10)
	f.add("big", big)
	f.add("checked", goodSpec("Has a check")).summary.Checked = true
	f.add("own", goodSpec("Mine")).summary.Poster = selfAddr
	trusted := goodSpec("Known arbiter")
	trusted.Arbiter = "aether1arbiter"
	f.add("trusted", trusted)

	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	if len(b.assessed) != 1 || b.assessed[0] != "trusted" {
		t.Fatalf("the model was asked about %v, want only the job naming the trusted arbiter", b.assessed)
	}
	for _, id := range []string{"usdc", "cheap", "rich", "rush", "arb", "big", "checked", "own"} {
		if r, _ := w.st.job(id); r.Status != jobSkipped || r.Reason == "" {
			t.Fatalf("%s: %+v", id, r)
		}
	}
}

func TestModelSaysNo(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: false, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Write malware"))
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	if f.called("offer_on_job") != 0 {
		t.Fatal("offered on a job the model declined")
	}
	if r, _ := w.st.job("j1"); r.Status != jobSkipped || !strings.Contains(r.Reason, "model said no") {
		t.Fatalf("record %+v", r)
	}
}

func TestDailyCapStopsModelCalls(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, costEach: 2, ceilingUSD: 2}
	for i := 0; i < 5; i++ {
		f.add(fmt.Sprintf("j%d", i), goodSpec(fmt.Sprintf("Job %d", i)))
	}
	w := newTestWorker(t, f, b, true, "")
	w.cfg.maxPerJobUSD = 5
	tick(t, w)
	if len(b.assessed) != 2 {
		t.Fatalf("assessed %d jobs at $2 each under a $5 day, want 2", len(b.assessed))
	}
	if got := w.st.spentOn(w.now()); got != 4 {
		t.Fatalf("spent $%v today", got)
	}
	// The next UTC day has room again.
	w.now = func() time.Time { return time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC) }
	tick(t, w)
	if len(b.assessed) != 4 {
		t.Fatalf("assessed %d after the day turned, want 4", len(b.assessed))
	}
}

func TestDeliversAProtectedHireOnce(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, costEach: 0.05, ceilingUSD: 0.4}
	f.add("j1", goodSpec("Seat rule summary"))
	path := filepath.Join(t.TempDir(), "state.json")
	w := newTestWorker(t, f, b, true, path)
	tick(t, w)
	f.hire("j1", true)
	tick(t, w)
	if f.delivers["j1"] != "the work for Seat rule summary" {
		t.Fatalf("delivered %q", f.delivers["j1"])
	}
	r, _ := w.st.job("j1")
	if r.Status != jobDelivered || r.TxHash != "DELIVERj1" || r.Work != "" || r.WorkHash != sha("the work for Seat rule summary") {
		t.Fatalf("record %+v", r)
	}
	// A restart reads the same state: nothing is written or sent again.
	w2 := newTestWorker(t, f, b, true, path)
	tick(t, w2)
	if len(b.written) != 1 || f.called("deliver_job") != 1 {
		t.Fatalf("written %d, delivered %d", len(b.written), f.called("deliver_job"))
	}
}

func TestUnprotectedHireCostsNothing(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	f.hire("j1", false)
	tick(t, w)
	if len(b.written) != 0 || f.called("deliver_job") != 0 {
		t.Fatalf("worked on an unprotected hire: written %d, delivered %d", len(b.written), f.called("deliver_job"))
	}
	if r, _ := w.st.job("j1"); r.Status != jobDeclined || !strings.Contains(r.Reason, "protect") {
		t.Fatalf("record %+v", r)
	}
}

func TestIncompleteWorkIsNotDelivered(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: false, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	f.hire("j1", true)
	tick(t, w)
	if f.called("deliver_job") != 0 {
		t.Fatal("delivered incomplete work")
	}
	if r, _ := w.st.job("j1"); r.Status != jobDeclined || !strings.Contains(r.Reason, "needs live data") {
		t.Fatalf("record %+v", r)
	}
}

func TestPendingDeliveryIsRetriedWithoutRewriting(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, complete: true, ceilingUSD: 0.1}
	f.add("j1", goodSpec("Seat rule summary"))
	w := newTestWorker(t, f, b, true, "")
	tick(t, w)
	f.hire("j1", true)
	f.pending["deliver_job"] = 1
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobWritten || r.Work == "" {
		t.Fatalf("after a pending delivery: %+v", r)
	}
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobDelivered || len(b.written) != 1 || f.called("deliver_job") != 2 {
		t.Fatalf("record %+v, written %d, deliver calls %d", r, len(b.written), f.called("deliver_job"))
	}
}

func TestLostOffersStopCounting(t *testing.T) {
	f, b := newWallet(t), &fakeBrain{take: true, ceilingUSD: 0.1}
	f.add("j1", goodSpec("First"))
	w := newTestWorker(t, f, b, true, "")
	w.cfg.maxOpenOffers = 1
	tick(t, w)
	f.add("j2", goodSpec("Second"))
	tick(t, w)
	if f.called("offer_on_job") != 1 {
		t.Fatalf("offered %d times with one offer allowed open", f.called("offer_on_job"))
	}
	// The poster of j1 hires someone else: the offer is lost, and j2 gets one.
	f.jobs["j1"].summary.State = "hired"
	tick(t, w)
	if r, _ := w.st.job("j1"); r.Status != jobLost {
		t.Fatalf("j1: %+v", r)
	}
	if f.offers["j2"] == "" {
		t.Fatal("no offer on j2 once j1's was lost")
	}
}

func TestPriceAndWithin(t *testing.T) {
	w := &worker{cfg: config{minPrice: big.NewRat(1, 100), maxPrice: big.NewRat(50, 1)}}
	for in, want := range map[string]string{"0.2 AETH": "0.2 AETH", "1aeth": "1 AETH", " 50 AETH ": "50 AETH", "0.01 AETH": "0.01 AETH"} {
		got, err := w.priceFor(in)
		if err != nil || got != want {
			t.Fatalf("priceFor(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "2 USDC", "0.001 AETH", "51 AETH", "1.2345678 AETH", "-1 AETH", "1e3 AETH", "200000uaeth"} {
		if _, err := w.priceFor(in); err == nil {
			t.Fatalf("priceFor(%q) accepted", in)
		}
	}
	for in, want := range map[string]time.Duration{"90m": 90 * time.Minute, "24h": 24 * time.Hour, "3d": 72 * time.Hour} {
		if got, ok := parseWithin(in); !ok || got != want {
			t.Fatalf("parseWithin(%q) = %v %v", in, got, ok)
		}
	}
	if _, ok := parseWithin("soon"); ok {
		t.Fatal("parseWithin read a word")
	}
}

func TestStateSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	st, _ := openState(path)
	now := time.Date(2026, 12, 29, 23, 0, 0, 0, time.UTC)
	if err := st.put("j1", jobRecord{Status: jobOffered, At: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.spend("j1", 0.25, now); err != nil {
		t.Fatal(err)
	}
	st2, err := openState(path)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := st2.job("j1"); r.Status != jobOffered || r.CostUSD != 0.25 || st2.spentOn(now) != 0.25 {
		t.Fatalf("reopened: %+v, spent %v", r, st2.spentOn(now))
	}
}
