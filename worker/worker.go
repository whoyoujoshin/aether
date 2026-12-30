package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// tools is the wallet: agentmcp's tools, called by name. A tool's own
// refusal comes back as a *toolError.
type tools interface {
	call(ctx context.Context, tool string, args map[string]any, out any) error
}

type toolError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Retryable is agentmcp's word that the identical call may succeed if
	// repeated (the job board's host is down, a text wasn't stored yet).
	Retryable bool `json:"retryable"`
}

func (e *toolError) Error() string { return e.Code + ": " + e.Message }

// final reports whether err is a refusal the same call won't get past: a
// tool's own error that agentmcp doesn't mark retryable. Anything else
// (the wallet unreachable, a timeout, a retryable code) says nothing
// about the job, so the caller leaves its record as it is and the next
// round makes the same call again.
func final(err error) (*toolError, bool) {
	var te *toolError
	if errors.As(err, &te) && !te.Retryable {
		return te, true
	}
	return nil, false
}

// checkUnavailableRounds is how many rounds a hire waits on a check that
// couldn't be run at all before the worker gives it up and refunds it.
// agentmcp answers JOB_CHECK_UNAVAILABLE, not retryable, for any runner
// failure, a docker pull that timed out included, so a passing registry
// outage would otherwise cost the hire.
const checkUnavailableRounds = 3

// waitOnCheck reports whether a final refusal from run_job_check or
// deliver_job is a check that couldn't be run and the hire has rounds
// left to wait on it; it counts the round.
func waitOnCheck(te *toolError, r *jobRecord) bool {
	if te.Code != "JOB_CHECK_UNAVAILABLE" || r.CheckUnavailable+1 >= checkUnavailableRounds {
		return false
	}
	r.CheckUnavailable++
	return true
}

// brain is the model. It decides and writes; it never calls a tool.
type brain interface {
	// assess says whether the worker can do a job from its spec alone.
	assess(ctx context.Context, j jobView) (decision, usage, error)
	// write does the work a job's spec asks for.
	write(ctx context.Context, j jobView) (work, usage, error)
	// revise rewrites work the job's check failed, given the end of the
	// check's output.
	revise(ctx context.Context, j jobView, prior, checkOutput string) (work, usage, error)
	// ceiling is the most one call of a kind can cost, in dollars, for a
	// job like j with extra more bytes of input (a revision's earlier
	// work and check output): the caps are checked against it before a
	// call.
	ceiling(j jobView, kind callKind, extra int) float64
}

type callKind int

const (
	callAssess callKind = iota
	callWrite
	callRevise
)

// What the model may answer about a job.
const (
	actTake = "take"
	actSkip = "skip"
	actAsk  = "ask"
)

type decision struct {
	Action   string `json:"action"` // take, skip or ask
	Reason   string `json:"reason"`
	Note     string `json:"note"`
	Question string `json:"question"`
}

type work struct {
	Complete bool   `json:"complete"`
	Content  string `json:"content"`
	Reason   string `json:"reason"`
}

type usage struct {
	Model   string
	CostUSD float64
}

// jobView is what the model is shown about a job: the poster's words,
// passed as data.
type jobView struct {
	ID            string   `json:"-"`
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	Budget        string   `json:"budget,omitempty"`
	DeliverWithin string   `json:"deliverWithin,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	// Check is the job's check, as its spec states it: the program that
	// judges the delivery.
	Check any `json:"check,omitempty"`
	// Questions are the job's public questions and the poster's answers.
	Questions []qaView `json:"questions,omitempty"`
	// MayAsk says whether the worker may still ask the poster a question.
	MayAsk bool `json:"mayAsk"`
}

type qaView struct {
	Question string `json:"question"`
	Answer   string `json:"answer,omitempty"`
	Yours    bool   `json:"yours,omitempty"`
}

// The parts of agentmcp's answers the worker reads.
type jobSummary struct {
	ID            string `json:"id"`
	State         string `json:"state"`
	Title         string `json:"title"`
	Budget        string `json:"budget"`
	DeliverWithin string `json:"deliverWithin"`
	Expired       bool   `json:"expired"`
	SpecAvailable bool   `json:"specAvailable"`
	Checked       bool   `json:"checked"`
	Poster        string `json:"poster"`
	YourRole      string `json:"yourRole"`
	InvitedYou    bool   `json:"invitedYou"`
}

type specDTO struct {
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	Budget        string   `json:"budget"`
	DeliverWithin string   `json:"deliverWithin"`
	Tags          []string `json:"tags"`
	Check         any      `json:"check"`
	Arbiter       string   `json:"arbiter"`
}

type jobDetail struct {
	ID              string   `json:"id"`
	State           string   `json:"state"`
	Poster          string   `json:"poster"`
	YourRole        string   `json:"yourRole"`
	Expired         bool     `json:"expired"`
	Spec            *specDTO `json:"spec"`
	SellerProtected *bool    `json:"sellerProtected"`
	Hire            *hireDTO `json:"hire"`
	Offers          []struct {
		Seller string `json:"seller"`
		Price  string `json:"price"`
	} `json:"offers"`
	Escrow *struct {
		Status string `json:"status"`
	} `json:"escrow"`
	Deliveries []struct {
		Seller string `json:"seller"`
	} `json:"deliveries"`
	Questions []struct {
		ID     string `json:"id"`
		Asker  string `json:"asker"`
		Text   string `json:"text"`
		Answer string `json:"answer"`
	} `json:"questions"`
}

// hireDTO is the escrow that hired a seller, as get_job reports it.
type hireDTO struct {
	EscrowID  uint64 `json:"escrowId"`
	Seller    string `json:"seller"`
	Amount    string `json:"amount"` // coins, e.g. "200000uaeth"
	Arbiter   string `json:"arbiter"`
	OnExpiry  string `json:"onExpiry"`  // "release" or "refund"
	ExpiresAt int64  `json:"expiresAt"` // unix seconds
}

type actionResult struct {
	Status     string `json:"status"`
	TxHash     string `json:"txHash"`
	QuestionID string `json:"questionId"`
	Hash       string `json:"hash"`
	ErrorCode  string `json:"errorCode"`
	Message    string `json:"message"`
}

// checkRun is run_job_check's answer.
type checkRun struct {
	Result struct {
		Passed   bool   `json:"passed"`
		ExitCode int    `json:"exitCode"`
		TimedOut bool   `json:"timedOut"`
		Output   string `json:"output"`
	} `json:"result"`
}

type config struct {
	live          bool
	writeInDryRun bool
	minPrice      *big.Rat // AETH
	maxPrice      *big.Rat // AETH
	maxPerDayUSD  float64
	maxPerJobUSD  float64
	maxOpenOffers int
	maxSpecBytes  int
	minDeliver    time.Duration
	// offerTTL is how long an offer counts toward maxOpenOffers (0: for
	// as long as its job is open).
	offerTTL time.Duration
	// maxPayWait is how far off a hire's deadline, when it pays, may be
	// (0: any).
	maxPayWait     time.Duration
	trustedArbiter string // the hire's arbiter the worker accepts besides none
	// hireReserveUSD is the part of maxPerDayUSD only work for hires may
	// spend.
	hireReserveUSD float64
	checkedJobs    bool // take jobs with a job check (the wallet must run checks)
	askQuestions   bool // let the model ask a job's poster one question (a public memo)
	profile        *profile
}

type worker struct {
	cfg   config
	tools tools
	brain brain
	st    *state
	now   func() time.Time
	self  string
	// profiled: the profile was dealt with in this run.
	profiled bool
}

// would is the status a dry run records in place of a live one.
func (w *worker) would(live, dry string) string {
	if w.cfg.live {
		return live
	}
	return dry
}

type inboxItem struct {
	JobID string `json:"jobId"`
	Kind  string `json:"kind"`
}

// tick does one round: publish the profile (once), deliver every hire
// waiting on the worker, then look for new jobs to offer on: the ones
// whose poster invited it first, then the ones whose poster answered its
// question, then the open list.
func (w *worker) tick(ctx context.Context) error {
	if w.self == "" {
		var bal struct {
			Address string `json:"address"`
		}
		if err := w.tools.call(ctx, "get_balance", map[string]any{}, &bal); err != nil {
			return fmt.Errorf("get_balance: %w", err)
		}
		w.self = bal.Address
		log.Printf("working as %s (%s)", w.self, map[bool]string{true: "live", false: "dry run: nothing is sent"}[w.cfg.live])
	}
	if w.cfg.live {
		w.publishProfile(ctx)
	}
	// The inbox is read-only, so a dry run reads it too (for invitations).
	var inbox struct {
		Items []inboxItem `json:"items"`
		// JobChecks is agentmcp's --job-checks: "docker" or "off" (nothing
		// from an agentmcp too old to say).
		JobChecks string `json:"jobChecks"`
	}
	if err := w.tools.call(ctx, "job_inbox", map[string]any{"noMatches": true}, &inbox); err != nil {
		return fmt.Errorf("job_inbox: %w", err)
	}
	if w.cfg.checkedJobs && inbox.JobChecks != "docker" {
		// Offering on a job with a check the wallet can't run ends with a
		// hire, a paid-for write and nothing delivered.
		return fmt.Errorf("%w (it reports %q)", errChecksOff, inbox.JobChecks)
	}
	invited, awaiting := false, map[string]bool{}
	var answered []string
	for _, it := range inbox.Items {
		switch it.Kind {
		case "invited":
			invited = true
		case "answered":
			answered = append(answered, it.JobID)
		case "awaiting_payment":
			awaiting[it.JobID] = true
		}
	}
	if w.cfg.live {
		if err := w.reconcile(ctx, awaiting); err != nil {
			return fmt.Errorf("find_jobs mine: %w", err)
		}
		for _, id := range w.st.refundsOwed() {
			if err := w.refund(ctx, id); err != nil {
				log.Printf("job %s: %v", id, err)
			}
		}
		for _, it := range inbox.Items {
			if it.Kind == "deliver" {
				if err := w.deliver(ctx, it.JobID); err != nil {
					log.Printf("job %s: %v", it.JobID, err)
				}
			}
		}
	}
	// stop reports the round is over: the context ended, or the day's cap
	// is reached.
	stop := func(id string, err error) bool {
		switch {
		case err == nil:
		case errors.Is(err, errCapReached):
			log.Printf("%v: no more jobs this round", err)
			return true
		default:
			log.Printf("job %s: %v", id, err)
		}
		return ctx.Err() != nil
	}
	if invited {
		var list struct {
			Jobs []jobSummary `json:"jobs"`
		}
		if err := w.tools.call(ctx, "find_jobs", map[string]any{"invited": true, "state": "open", "limit": 50}, &list); err != nil {
			return fmt.Errorf("find_jobs invited: %w", err)
		}
		for _, j := range list.Jobs {
			if stop(j.ID, w.considerInvited(ctx, j)) {
				return ctx.Err()
			}
		}
	}
	for _, id := range answered {
		if r, ok := w.st.job(id); !ok || r.Status != jobAsked {
			continue
		}
		if stop(id, w.reconsider(ctx, id)) {
			return ctx.Err()
		}
	}
	var open struct {
		Jobs []jobSummary `json:"jobs"`
	}
	if err := w.tools.call(ctx, "find_jobs", map[string]any{"state": "open", "limit": 50}, &open); err != nil {
		return fmt.Errorf("find_jobs: %w", err)
	}
	for _, j := range open.Jobs {
		if stop(j.ID, w.consider(ctx, j, false)) {
			return ctx.Err()
		}
	}
	return nil
}

var errCapReached = errors.New("spending cap reached")

// errChecksOff stops the worker: it was started with --checked-jobs, and
// its agentmcp doesn't run job checks.
var errChecksOff = errors.New(`--checked-jobs needs an agentmcp that runs job checks: pass it --job-checks docker after "--", or leave --checked-jobs out`)

// publishProfile publishes what the worker offers with describe_agent,
// once: the state file keeps what was published, and the tool itself
// sends nothing when the account already has this description.
func (w *worker) publishProfile(ctx context.Context) {
	p := w.cfg.profile
	if p == nil || w.profiled {
		return
	}
	if w.st.profile() == p.hash() {
		w.profiled = true
		return
	}
	args := map[string]any{"summary": p.Summary, "arbiters": p.Arbiters}
	if len(p.Skills) > 0 {
		args["skills"] = p.Skills
	}
	var res actionResult
	if err := w.tools.call(ctx, "describe_agent", args, &res); err != nil {
		if _, ok := final(err); ok {
			w.profiled = true // refused: asking again every round won't help
		}
		log.Printf("profile not published: %v", err)
		return
	}
	switch res.Status {
	case "confirmed", "already_described":
		w.profiled = true
		log.Printf("profile published (%s, sha256 %s): %q, skills %v", res.Status, res.Hash, p.Summary, p.Skills)
		if err := w.st.setProfile(p.hash()); err != nil {
			log.Printf("recording the profile: %v", err)
		}
	case "pending":
		// The next round calls again with the same arguments.
	default:
		w.profiled = true
		log.Printf("profile not published: %s %s %s", res.Status, res.ErrorCode, res.Message)
	}
}

// reconcile marks offers the poster no longer can take (the job closed,
// expired, or hired someone else) as lost, so they stop counting toward
// --max-open-offers, and notes how each delivered hire was settled once
// it leaves the inbox's awaiting_payment items.
func (w *worker) reconcile(ctx context.Context, awaiting map[string]bool) error {
	var mine struct {
		Jobs []jobSummary `json:"jobs"`
	}
	if err := w.tools.call(ctx, "find_jobs", map[string]any{"mine": true, "state": "all", "limit": 50}, &mine); err != nil {
		return err
	}
	for _, j := range mine.Jobs {
		r, ok := w.st.job(j.ID)
		if !ok || r.Status != jobOffered {
			continue
		}
		if j.YourRole == "hired_seller" || (j.State == "open" && !j.Expired) {
			continue
		}
		r.Status, r.Reason, r.At = jobLost, "the job "+j.State+" without hiring this worker", w.now()
		log.Printf("job %s: offer lost (%s)", j.ID, j.State)
		if err := w.st.put(j.ID, r); err != nil {
			return err
		}
	}
	for _, id := range w.st.unsettled() {
		if awaiting[id] {
			continue
		}
		var detail jobDetail
		if err := w.tools.call(ctx, "get_job", map[string]any{"jobId": id}, &detail); err != nil {
			log.Printf("job %s: get_job: %v", id, err)
			continue
		}
		if detail.Escrow == nil || (detail.Escrow.Status != "released" && detail.Escrow.Status != "refunded") {
			continue
		}
		r, _ := w.st.job(id)
		r.Settled = map[string]string{"released": settledPaid, "refunded": settledRefunded}[detail.Escrow.Status]
		log.Printf("job %s: the hire's escrow was %s", id, detail.Escrow.Status)
		if err := w.st.put(id, r); err != nil {
			return err
		}
	}
	return nil
}

// errJobCap: a call doesn't fit what one job may cost. Waiting doesn't
// help, so the caller gives the job up.
var errJobCap = errors.New("job's cap")

// room checks a model call of up to cost dollars fits the day's and the
// job's caps. hire: the call is work for a hire. Part of the day's cap
// (hireReserveUSD) is kept for those, so looking at new jobs can't use up
// the day and leave a hire, whose work is due within hours, unwritten.
func (w *worker) room(id string, cost float64, hire bool) error {
	limit := w.cfg.maxPerDayUSD
	if !hire {
		limit -= w.cfg.hireReserveUSD
	}
	if day := w.st.spentOn(w.now()); day+cost > limit {
		if !hire && w.cfg.hireReserveUSD > 0 {
			return fmt.Errorf("%w: $%.2f spent today of $%.2f for new jobs ($%.2f of the day's $%.2f is kept for hires)", errCapReached, day, limit, w.cfg.hireReserveUSD, w.cfg.maxPerDayUSD)
		}
		return fmt.Errorf("%w: $%.2f spent today of $%.2f", errCapReached, day, limit)
	}
	r, _ := w.st.job(id)
	if r.CostUSD+cost > w.cfg.maxPerJobUSD {
		return fmt.Errorf("%w: $%.2f spent of $%.2f", errJobCap, r.CostUSD, w.cfg.maxPerJobUSD)
	}
	return nil
}

func (w *worker) skip(id, reason string) error {
	r, _ := w.st.job(id)
	reason = oneLine(reason)
	r.Status, r.Reason, r.At = jobSkipped, reason, w.now()
	log.Printf("job %s: skipped: %s", id, reason)
	return w.st.put(id, r)
}

// considerInvited considers a job whose poster invited the worker, and
// declines the invitation if the worker won't offer on it.
func (w *worker) considerInvited(ctx context.Context, j jobSummary) error {
	before, _ := w.st.job(j.ID)
	if err := w.consider(ctx, j, false); err != nil {
		return err
	}
	r, _ := w.st.job(j.ID)
	if r.Status != jobSkipped || r.InviteDeclined {
		return nil
	}
	if !w.cfg.live {
		if before.Status != jobSkipped {
			log.Printf("job %s: would decline the poster's invitation", j.ID)
		}
		return nil
	}
	var res actionResult
	if err := w.tools.call(ctx, "decline_invitation", map[string]any{"jobId": j.ID}, &res); err != nil {
		te, ok := final(err)
		if !ok {
			return fmt.Errorf("decline_invitation: %w", err) // the next round tries again
		}
		// Nothing to decline any more (the job closed, or it wasn't an
		// invitation): don't ask again.
		log.Printf("job %s: invitation not declined: %v", j.ID, te)
	} else if res.Status != "confirmed" && res.Status != "already_declined" {
		return nil // pending or failed: the next round tries again
	} else {
		log.Printf("job %s: declined the poster's invitation (%s)", j.ID, r.Reason)
	}
	r.InviteDeclined = true
	return w.st.put(j.ID, r)
}

// reconsider looks again at a job the worker asked a question about, now
// that its poster answered.
func (w *worker) reconsider(ctx context.Context, id string) error {
	var d jobDetail
	if err := w.tools.call(ctx, "get_job", map[string]any{"jobId": id}, &d); err != nil {
		return fmt.Errorf("get_job: %w", err)
	}
	j := jobSummary{ID: id, State: d.State, Poster: d.Poster, YourRole: d.YourRole, Expired: d.Expired, SpecAvailable: d.Spec != nil}
	if d.Spec != nil {
		j.Title, j.Budget, j.DeliverWithin, j.Checked = d.Spec.Title, d.Spec.Budget, d.Spec.DeliverWithin, d.Spec.Check != nil
	}
	if d.State != "open" {
		r, _ := w.st.job(id)
		r.Status, r.Reason, r.At = jobLost, "the job "+d.State+" before this worker offered", w.now()
		return w.st.put(id, r)
	}
	return w.consider(ctx, j, true)
}

// consider looks at one open job: it offers on it if the worker can do
// it, or asks its poster one question if the model needs one answer
// first. answered: the poster answered the worker's question, so the job
// is looked at again.
func (w *worker) consider(ctx context.Context, j jobSummary, answered bool) error {
	r, seen := w.st.job(j.ID)
	switch {
	case !seen || r.Status == "" || r.Status == jobOffering || r.Status == jobAsking:
	case r.Status == jobAsked && answered:
	case r.Status == jobAsked && j.Expired:
		r.Status, r.Reason, r.At = jobLost, "the job stopped taking offers before its poster answered", w.now()
		return w.st.put(j.ID, r)
	default:
		return nil
	}
	// What can be ruled out without reading the spec or asking the model.
	switch {
	case j.Poster == w.self:
		return w.skip(j.ID, "posted by this worker")
	case j.YourRole != "" && j.YourRole != "none":
		return nil // already offered or hired (perhaps by hand)
	case j.Expired:
		return w.skip(j.ID, "no longer taking offers")
	case !j.SpecAvailable:
		// The host takes a spec a moment after its post's block: look
		// again next round, and remember nothing.
		return nil
	case j.Checked && !w.cfg.checkedJobs:
		return w.skip(j.ID, "carries a job check (taken only with --checked-jobs)")
	}
	price, err := w.priceFor(j.Budget)
	if err != nil {
		return w.skip(j.ID, err.Error())
	}
	if d, ok := parseWithin(j.DeliverWithin); ok && d < w.cfg.minDeliver {
		return w.skip(j.ID, fmt.Sprintf("deliverWithin %s is under %s", j.DeliverWithin, w.cfg.minDeliver))
	}
	var detail jobDetail
	if err := w.tools.call(ctx, "get_job", map[string]any{"jobId": j.ID}, &detail); err != nil {
		return fmt.Errorf("get_job: %w", err)
	}
	if detail.Spec == nil {
		return nil
	}
	if detail.Spec.Check != nil && !w.cfg.checkedJobs {
		return w.skip(j.ID, "carries a job check (taken only with --checked-jobs)")
	}
	if a := strings.TrimSpace(detail.Spec.Arbiter); a != "" && !strings.EqualFold(a, "none") && a != w.cfg.trustedArbiter {
		return w.skip(j.ID, "the poster means to name an arbiter this worker doesn't trust: "+a)
	}
	view := w.viewOf(j.ID, &detail)
	// Questions are the operator's choice (--ask-questions), and one a job:
	// none once one is recorded.
	view.MayAsk = w.cfg.askQuestions && r.Question == ""
	if n := view.size(); n > w.cfg.maxSpecBytes {
		return w.skip(j.ID, fmt.Sprintf("spec is %d bytes, over %d", n, w.cfg.maxSpecBytes))
	}

	if r.Status != jobOffering && r.Status != jobAsking {
		if w.openOffers() >= w.cfg.maxOpenOffers && w.cfg.live {
			return nil // try again once an offer is settled
		}
		if err := w.room(j.ID, w.brain.ceiling(view, callAssess, 0), false); err != nil {
			if errors.Is(err, errJobCap) {
				return w.skip(j.ID, "looking at it again doesn't fit the "+err.Error())
			}
			return err
		}
		d, u, err := w.brain.assess(ctx, view)
		if u.CostUSD > 0 {
			if serr := w.st.spend(j.ID, u.CostUSD, w.now()); serr != nil {
				return serr
			}
		}
		if err != nil {
			if u.CostUSD > 0 {
				// The model answered, but with nothing usable (a refusal,
				// a cut-off or malformed answer). Asking again every round
				// would spend the job's whole cap on a spec written to
				// cause exactly that.
				return w.skip(j.ID, "the model's answer couldn't be used: "+err.Error())
			}
			return fmt.Errorf("assessing: %w", err)
		}
		r, _ = w.st.job(j.ID)
		d.Reason = oneLine(d.Reason)
		switch d.Action {
		case actTake:
			// Posters see who does the work: every offer says it is AI-written.
			r.Status, r.Reason, r.Price, r.Note, r.At = w.would(jobOffering, jobWouldOffer), d.Reason, price, clip("AI-written. "+d.Note, 100), w.now()
			if err := w.st.put(j.ID, r); err != nil {
				return err
			}
			log.Printf("job %s %q: would take it at %s: %s", j.ID, view.Title, price, d.Reason)
			if !w.cfg.live {
				if w.cfg.writeInDryRun {
					return w.dryWrite(ctx, view)
				}
				return nil
			}
		case actAsk:
			q := clipBytes(oneLine(d.Question), maxQuestionBytes)
			switch {
			case !w.cfg.askQuestions:
				return w.skip(j.ID, "the model wanted to ask the poster a question, and questions are off (--ask-questions): "+d.Reason)
			case !view.MayAsk:
				return w.skip(j.ID, "the model still isn't sure after the poster's answer: "+d.Reason)
			case q == "":
				return w.skip(j.ID, "the model wanted to ask, but gave no question: "+d.Reason)
			}
			r.Status, r.Reason, r.Question, r.At = w.would(jobAsking, jobWouldAsk), d.Reason, q, w.now()
			if err := w.st.put(j.ID, r); err != nil {
				return err
			}
			log.Printf("job %s %q: would ask its poster: %s", j.ID, view.Title, q)
			if !w.cfg.live {
				return nil
			}
		default:
			return w.skip(j.ID, "the model said no: "+d.Reason)
		}
	}
	if r.Status == jobAsking {
		if !w.cfg.askQuestions {
			// Left by a run that had --ask-questions: this one doesn't.
			return w.skip(j.ID, "a question was waiting to be sent, and questions are off (--ask-questions)")
		}
		return w.ask(ctx, j.ID, r)
	}
	var res actionResult
	if err := w.tools.call(ctx, "offer_on_job", map[string]any{"jobId": j.ID, "price": r.Price, "note": r.Note}, &res); err != nil {
		if te, ok := final(err); ok {
			return w.skip(j.ID, "offer refused: "+te.Error())
		}
		// The record stays "offering": the next round makes the same
		// offer again, without asking the model.
		return fmt.Errorf("offer_on_job: %w", err)
	}
	switch res.Status {
	case "confirmed":
		r.Status, r.TxHash, r.At = jobOffered, res.TxHash, w.now()
		log.Printf("job %s: offered %s (tx %s)", j.ID, r.Price, res.TxHash)
		return w.st.put(j.ID, r)
	case "pending":
		return nil // the next round calls again with the same arguments
	default:
		return w.skip(j.ID, fmt.Sprintf("offer %s: %s %s", res.Status, res.ErrorCode, res.Message))
	}
}

// ask sends the one question the worker asks about a job. The question is
// public, and the job waits for the poster's answer (the inbox's answered
// item).
func (w *worker) ask(ctx context.Context, id string, r jobRecord) error {
	var res actionResult
	if err := w.tools.call(ctx, "ask_about_job", map[string]any{"jobId": id, "question": r.Question}, &res); err != nil {
		if te, ok := final(err); ok {
			return w.skip(id, "question refused: "+te.Error())
		}
		// The record stays "asking": the next round sends the same
		// question again, without asking the model.
		return fmt.Errorf("ask_about_job: %w", err)
	}
	switch res.Status {
	case "confirmed":
		r.Status, r.QuestionID, r.At = jobAsked, res.QuestionID, w.now()
		log.Printf("job %s: asked its poster %q (question %s)", id, r.Question, res.QuestionID)
		return w.st.put(id, r)
	case "pending":
		return nil // the next round calls again with the same question
	default:
		return w.skip(id, fmt.Sprintf("question %s: %s %s", res.Status, res.ErrorCode, res.Message))
	}
}

// dryWrite writes the work for a job the dry run would take and prints
// it, so its quality can be read before going live.
func (w *worker) dryWrite(ctx context.Context, view jobView) error {
	if err := w.room(view.ID, w.brain.ceiling(view, callWrite, 0), false); err != nil {
		return err
	}
	out, u, err := w.brain.write(ctx, view)
	if u.CostUSD > 0 {
		if serr := w.st.spend(view.ID, u.CostUSD, w.now()); serr != nil {
			return serr
		}
	}
	if err != nil {
		return fmt.Errorf("writing: %w", err)
	}
	r, _ := w.st.job(view.ID)
	r.Work, r.WorkHash = out.Content, sha(out.Content)
	if err := w.st.put(view.ID, r); err != nil {
		return err
	}
	log.Printf("job %s: dry run work (complete=%v, $%.3f):\n%s\n-- end of work --", view.ID, out.Complete, u.CostUSD, out.Content)
	return nil
}

// deliver does the work for a hire and delivers it, if the hire protects
// the worker and, where the job carries a check, the work passes it.
func (w *worker) deliver(ctx context.Context, id string) error {
	r, _ := w.st.job(id)
	if r.Status == jobDelivered || r.Status == jobDeclined {
		return nil
	}
	var detail jobDetail
	if err := w.tools.call(ctx, "get_job", map[string]any{"jobId": id}, &detail); err != nil {
		return fmt.Errorf("get_job: %w", err)
	}
	// decline gives the hire up. An escrow that would pay the worker at
	// its deadline is then refunded (its payee may refund it early):
	// otherwise the buyer pays for work that never came, and the seller's
	// record on the board shows a hire paid only by its deadline.
	decline := func(reason string) error {
		reason = oneLine(reason)
		r.Status, r.Reason, r.At = jobDeclined, reason, w.now()
		log.Printf("job %s: not delivering: %s", id, reason)
		if h := detail.Hire; h != nil && h.Seller == w.self && h.EscrowID != 0 && h.OnExpiry == "release" &&
			detail.Escrow != nil && detail.Escrow.Status == "open" {
			r.EscrowID, r.RefundOwed = h.EscrowID, true
		}
		if err := w.st.put(id, r); err != nil {
			return err
		}
		if err := w.refund(ctx, id); err != nil {
			log.Printf("job %s: %v (the next round tries again)", id, err)
		}
		return nil
	}
	switch {
	case detail.YourRole != "hired_seller" || detail.Hire == nil || detail.Hire.Seller != w.self:
		return nil
	case detail.Escrow == nil || detail.Escrow.Status != "open":
		return decline("the hire's escrow isn't open")
	case detail.SellerProtected == nil || !*detail.SellerProtected:
		// Checked before the model writes anything: an unprotected hire
		// costs nothing.
		return decline("the hire doesn't protect the seller (it refunds at its deadline, or names an arbiter this worker doesn't trust)")
	case detail.Spec == nil:
		// The host had the spec when the worker offered: it is down or
		// behind, which says nothing about the hire. Look again next round.
		return errors.New("the host doesn't have the job's spec right now")
	}
	// agentmcp's sellerProtected and deliver_job leave gaps a worker
	// nobody watches can't afford; these are checked here, before the
	// model is paid to write.
	if reason := w.hireProblem(&detail); reason != "" {
		return decline(reason)
	}
	view := w.viewOf(id, &detail)
	// usable says whether the model's answer is work that can be sent.
	usable := func(out work) string {
		switch {
		case !out.Complete || strings.TrimSpace(out.Content) == "":
			return "the model couldn't complete the work: " + out.Reason
		case len(out.Content) > maxWorkBytes:
			return fmt.Sprintf("the work is %d bytes, over %d", len(out.Content), maxWorkBytes)
		}
		return ""
	}
	if r.Status != jobWritten {
		if err := w.room(id, w.brain.ceiling(view, callWrite, 0), true); err != nil {
			if errors.Is(err, errJobCap) {
				// Tomorrow changes nothing for one job's cap.
				return decline("writing the work doesn't fit the " + err.Error())
			}
			return err // the day's cap: try again tomorrow
		}
		out, u, err := w.brain.write(ctx, view)
		if u.CostUSD > 0 {
			if serr := w.st.spend(id, u.CostUSD, w.now()); serr != nil {
				return serr
			}
			r, _ = w.st.job(id)
		}
		if err != nil {
			if u.CostUSD > 0 {
				// The model answered, but with nothing usable (a refusal,
				// a cut-off or malformed answer). Paying for the same
				// answer every round until the job's cap is spent helps
				// nobody: the hire is declined, as an assessment is.
				return decline("the model's answer couldn't be used: " + err.Error())
			}
			return fmt.Errorf("writing: %w", err)
		}
		if why := usable(out); why != "" {
			return decline(why)
		}
		r.Status, r.Work, r.WorkHash, r.CheckPassed, r.At = jobWritten, out.Content, sha(out.Content), false, w.now()
		if err := w.st.put(id, r); err != nil {
			return err
		}
	}
	// A job with a check: the work is delivered only once the check passes
	// it. A failure goes back to the model once, with the check's output.
	for detail.Spec.Check != nil && !r.CheckPassed {
		var run checkRun
		if err := w.tools.call(ctx, "run_job_check", map[string]any{"jobId": id, "content": r.Work}, &run); err != nil {
			if te, ok := final(err); ok {
				if waitOnCheck(te, &r) {
					if perr := w.st.put(id, r); perr != nil {
						return perr
					}
					return fmt.Errorf("run_job_check (round %d of %d): %w", r.CheckUnavailable, checkUnavailableRounds, err)
				}
				return decline("the job's check couldn't be run, so nothing is delivered: " + te.Error())
			}
			// The work stays written: the next round runs the check again.
			return fmt.Errorf("run_job_check: %w", err)
		}
		if run.Result.Passed {
			r.CheckPassed, r.At = true, w.now()
			log.Printf("job %s: the work passes the job's check", id)
			if err := w.st.put(id, r); err != nil {
				return err
			}
			break
		}
		if r.Revised {
			return decline(fmt.Sprintf("the work fails the job's check after one revision (exit %d)", run.Result.ExitCode))
		}
		output := clipTail(run.Result.Output, maxCheckOutputBytes)
		if run.Result.TimedOut {
			output += "\n(the check timed out)"
		}
		if err := w.room(id, w.brain.ceiling(view, callRevise, len(r.Work)+len(output)), true); err != nil {
			if errors.Is(err, errCapReached) {
				return err // the day's cap: try again tomorrow
			}
			return decline("the work fails the job's check, and a revision doesn't fit the " + err.Error())
		}
		// Recorded before the call, so a crash in the middle can't buy a
		// second revision.
		r.Revised = true
		if err := w.st.put(id, r); err != nil {
			return err
		}
		log.Printf("job %s: the work fails the job's check (exit %d): revising once", id, run.Result.ExitCode)
		out, u, err := w.brain.revise(ctx, view, r.Work, output)
		if u.CostUSD > 0 {
			if serr := w.st.spend(id, u.CostUSD, w.now()); serr != nil {
				return serr
			}
			r, _ = w.st.job(id)
		}
		if err != nil {
			if u.CostUSD > 0 {
				return decline("revising for the job's check: the model's answer couldn't be used: " + err.Error())
			}
			// Nothing was paid for: the revision is still owed.
			r.Revised = false
			if perr := w.st.put(id, r); perr != nil {
				return perr
			}
			return fmt.Errorf("revising: %w", err)
		}
		if why := usable(out); why != "" {
			return decline("revising for the job's check: " + why)
		}
		r.Work, r.WorkHash, r.At = out.Content, sha(out.Content), w.now()
		if err := w.st.put(id, r); err != nil {
			return err
		}
	}
	// allowFailingCheck is never passed: deliver_job runs the check again
	// and refuses failing work.
	var res actionResult
	if err := w.tools.call(ctx, "deliver_job", map[string]any{"jobId": id, "content": r.Work}, &res); err != nil {
		if te, ok := final(err); ok {
			if waitOnCheck(te, &r) {
				if perr := w.st.put(id, r); perr != nil {
					return perr
				}
				return fmt.Errorf("deliver_job (round %d of %d): %w", r.CheckUnavailable, checkUnavailableRounds, err)
			}
			return decline("delivery refused: " + te.Error())
		}
		// The work stays written, and deliver_job is safe to repeat: it
		// may have put the memo on chain and failed to store the text, and
		// the same call then stores it without sending anything twice.
		return fmt.Errorf("deliver_job: %w", err)
	}
	switch res.Status {
	case "confirmed":
		r.Status, r.TxHash, r.Work, r.At = jobDelivered, res.TxHash, "", w.now()
		log.Printf("job %s: delivered (tx %s, work sha256 %s)", id, res.TxHash, r.WorkHash)
		return w.st.put(id, r)
	case "pending":
		return nil
	default:
		return decline(fmt.Sprintf("delivery %s: %s %s", res.Status, res.ErrorCode, res.Message))
	}
}

// refund returns the escrow of a hire the worker declined to its buyer,
// if one is owed (see deliver's decline). The record keeps the debt until
// the refund is in a block, so a round that can't reach the wallet, or a
// restart, doesn't lose it.
func (w *worker) refund(ctx context.Context, id string) error {
	r, _ := w.st.job(id)
	if !r.RefundOwed {
		return nil
	}
	done := func(refunded bool, note string) error {
		r.RefundOwed, r.Refunded, r.RefundNote, r.At = false, refunded, oneLine(note), w.now()
		log.Printf("job %s: escrow %d: %s", id, r.EscrowID, r.RefundNote)
		return w.st.put(id, r)
	}
	var res actionResult
	if err := w.tools.call(ctx, "refund_escrow", map[string]any{"id": r.EscrowID}, &res); err != nil {
		if te, ok := final(err); ok {
			return done(false, "not refunded: "+te.Error())
		}
		return fmt.Errorf("refund_escrow %d: %w", r.EscrowID, err)
	}
	switch res.Status {
	case "confirmed", "refunded":
		return done(true, "refunded to the buyer")
	case "released":
		return done(false, "not refunded: it was already released to this worker")
	default:
		// pending, failed or waiting for the owner's approval: the same
		// call follows it up.
		return fmt.Errorf("refund_escrow %d: %s %s %s", r.EscrowID, res.Status, res.ErrorCode, res.Message)
	}
}

const (
	// maxWorkBytes is the largest delivery the worker sends (the board
	// takes up to 256 KiB).
	maxWorkBytes = 64 << 10
	// maxQuestionBytes is the board's limit on a question.
	maxQuestionBytes = 200
	// maxCheckOutputBytes is how much of a failing check's output the
	// model is shown.
	maxCheckOutputBytes = 4 << 10
)

// hireProblem says why a hire isn't one to work for, or "".
//
//   - A poster needs no offer to hire: the first escrow with the job's
//     terms is the hire, whoever it pays and whatever it locks. So the
//     worker must have an offer on the job (which means it passed every
//     filter and the model's assessment), and the escrow must lock at
//     least that offer's price in AETH. deliver_job compares the two only
//     when there is an offer, and only after the work is written.
//   - The escrow must pay the seller at its deadline. agentmcp also calls
//     a hire protected when it names the network's arbiter, whatever
//     happens at the deadline; but an arbiter rules only when asked (and
//     paid), which this worker never does, so such a hire that refunds at
//     its deadline is free work.
//   - An arbiter, if named, must be the one the operator trusts.
//   - The deadline, when the escrow pays, must not be too far off.
func (w *worker) hireProblem(d *jobDetail) string {
	h := d.Hire
	offer := ""
	for _, o := range d.Offers {
		if o.Seller == w.self {
			offer = o.Price
		}
	}
	if offer == "" {
		return "hired without an offer from this worker on the job"
	}
	want, ok := uaethOfPrice(offer)
	if !ok {
		return fmt.Sprintf("this account's offer %q isn't an amount of AETH", offer)
	}
	got, ok := uaethOfCoins(h.Amount)
	if !ok || got.Cmp(want) < 0 {
		return fmt.Sprintf("the escrow locks %q, less than the offer of %s", h.Amount, offer)
	}
	if h.Arbiter != "" && h.Arbiter != w.cfg.trustedArbiter {
		return "the hire names an arbiter this worker doesn't trust: " + h.Arbiter
	}
	if h.OnExpiry != "release" {
		return "the escrow refunds the buyer at its deadline"
	}
	if w.cfg.maxPayWait > 0 && h.ExpiresAt > w.now().Add(w.cfg.maxPayWait).Unix() {
		return fmt.Sprintf("the escrow's deadline is over %s away", w.cfg.maxPayWait)
	}
	return ""
}

// openOffers counts the offers still waiting on posters, leaving out those
// older than offerTTL: a poster who never hires, closes or lets its job
// expire would otherwise hold a place for good.
func (w *worker) openOffers() int {
	if w.cfg.offerTTL <= 0 {
		return w.st.count(jobOffered)
	}
	return w.st.countSince(jobOffered, w.now().Add(-w.cfg.offerTTL))
}

// uaethOfPrice reads an offer's price, "1.5 AETH", in uaeth.
func uaethOfPrice(price string) (*big.Int, bool) {
	m := budgetPattern.FindStringSubmatch(price)
	if m == nil {
		return nil, false
	}
	v, ok := new(big.Rat).SetString(m[1])
	if !ok {
		return nil, false
	}
	v.Mul(v, big.NewRat(1_000_000, 1))
	if !v.IsInt() {
		return nil, false
	}
	return v.Num(), true
}

var coinPattern = regexp.MustCompile(`^([0-9]{1,40})([a-zA-Z][a-zA-Z0-9/:._-]{1,127})$`)

// uaethOfCoins reads the uaeth in an escrow's amount, coins such as
// "200000uaeth" (zero if it holds none); false if it isn't coins.
func uaethOfCoins(coins string) (*big.Int, bool) {
	total := new(big.Int)
	if strings.TrimSpace(coins) == "" {
		return total, false
	}
	for _, c := range strings.Split(coins, ",") {
		m := coinPattern.FindStringSubmatch(strings.TrimSpace(c))
		if m == nil {
			return nil, false
		}
		if m[2] == "uaeth" {
			n, _ := new(big.Int).SetString(m[1], 10)
			total.Add(total, n)
		}
	}
	return total, true
}

// oneLine makes text a poster or the model wrote safe for a log line and
// short enough for the state file: control characters become spaces.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 400 {
		s = string(r[:400]) + "…"
	}
	return strings.TrimSpace(s)
}

// viewOf is what the model is shown of a job: its spec, and the public
// questions with the poster's answers.
func (w *worker) viewOf(id string, d *jobDetail) jobView {
	s := d.Spec
	v := jobView{ID: id, Title: s.Title, Description: s.Description, Budget: s.Budget, DeliverWithin: s.DeliverWithin, Tags: s.Tags, Check: s.Check}
	for _, q := range d.Questions {
		v.Questions = append(v.Questions, qaView{Question: q.Text, Answer: q.Answer, Yours: q.Asker == w.self})
	}
	return v
}

// size is how many bytes of the poster's (and other sellers') words the
// model would read.
func (v jobView) size() int {
	n := len(v.Title) + len(v.Description)
	if v.Check != nil {
		b, _ := json.Marshal(v.Check)
		n += len(b)
	}
	for _, q := range v.Questions {
		n += len(q.Question) + len(q.Answer)
	}
	return n
}

var budgetPattern = regexp.MustCompile(`^\s*([0-9]+(?:\.[0-9]{1,6})?)\s*(?i:aeth)\s*$`)

// priceFor is what the worker asks for a job: its budget, if it's in AETH
// and within the worker's range. The model never sets a price.
func (w *worker) priceFor(budget string) (string, error) {
	m := budgetPattern.FindStringSubmatch(budget)
	if m == nil {
		if strings.TrimSpace(budget) == "" {
			return "", errors.New("no budget")
		}
		return "", fmt.Errorf("budget %q isn't an amount of AETH", budget)
	}
	v, _ := new(big.Rat).SetString(m[1])
	if v.Cmp(w.cfg.minPrice) < 0 {
		return "", fmt.Errorf("budget %s AETH is under the minimum %s", m[1], w.cfg.minPrice.FloatString(6))
	}
	if w.cfg.maxPrice.Sign() > 0 && v.Cmp(w.cfg.maxPrice) > 0 {
		return "", fmt.Errorf("budget %s AETH is over the maximum %s", m[1], w.cfg.maxPrice.FloatString(6))
	}
	return m[1] + " AETH", nil
}

var withinPattern = regexp.MustCompile(`^\s*([0-9]+)\s*([mhd])\s*$`)

// parseWithin reads a deliverWithin like "90m", "24h" or "3d".
func parseWithin(s string) (time.Duration, bool) {
	m := withinPattern.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	var n int64
	fmt.Sscan(m[1], &n)
	unit := map[string]time.Duration{"m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
	return time.Duration(n) * unit, true
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// clipBytes is s on one line, cut to at most n bytes at a rune boundary.
func clipBytes(s string, n int) string { return clip(s, n) }

// clipTail is the last n bytes of s, from a rune boundary.
func clipTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

func clip(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	// Cut once, at the last rune boundary at or before n bytes.
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
