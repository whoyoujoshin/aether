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
}

type fakeJob struct {
	summary jobSummary
	detail  jobDetail
}

func newWallet(t *testing.T) *fakeWallet {
	return &fakeWallet{t: t, jobs: map[string]*fakeJob{}, offers: map[string]string{}, delivers: map[string]string{}, pending: map[string]int{}}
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
	j.detail.Hire = &hireDTO{Seller: selfAddr, Amount: "200000uaeth", OnExpiry: onExpiry,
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
	var res any
	switch tool {
	case "get_balance":
		res = map[string]any{"address": selfAddr}
	case "find_jobs":
		var list []jobSummary
		for _, j := range f.jobs {
			mine := j.summary.YourRole != "none"
			if args["mine"] == true && mine || args["mine"] != true && j.summary.State == "open" {
				list = append(list, j.summary)
			}
		}
		res = map[string]any{"jobs": list}
	case "get_job":
		res = f.jobs[args["jobId"].(string)].detail
	case "job_inbox":
		var items []map[string]any
		for id, j := range f.jobs {
			if j.detail.YourRole == "hired_seller" && len(j.detail.Deliveries) == 0 {
				items = append(items, map[string]any{"jobId": id, "kind": "deliver"})
			}
		}
		res = map[string]any{"items": items}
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
}

func (b *fakeBrain) assess(_ context.Context, j jobView) (decision, usage, error) {
	b.assessed = append(b.assessed, j.ID)
	return decision{Take: b.take, Reason: "fits", Note: "within the day"}, usage{CostUSD: b.costEach}, nil
}

func (b *fakeBrain) write(_ context.Context, j jobView) (work, usage, error) {
	b.written = append(b.written, j.ID)
	if !b.complete {
		return work{Complete: false, Reason: "needs live data"}, usage{CostUSD: b.costEach}, nil
	}
	return work{Complete: true, Content: "the work for " + j.Title}, usage{CostUSD: b.costEach}, nil
}

func (b *fakeBrain) ceiling(jobView, bool) float64 { return b.ceilingUSD }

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
		maxOpenOffers: 5, maxSpecBytes: 16 << 10, minDeliver: time.Hour, offerTTL: 72 * time.Hour, maxPayWait: 30 * 24 * time.Hour, trustedArbiter: "aether1arbiter"},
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
	if f.called("offer_on_job") != 0 || f.called("deliver_job") != 0 || f.called("job_inbox") != 0 {
		t.Fatalf("a dry run sent something: %v", f.calls)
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
