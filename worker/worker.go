package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math/big"
	"regexp"
	"strings"
	"time"
)

// tools is the wallet: agentmcp's tools, called by name. A tool's own
// refusal comes back as a *toolError.
type tools interface {
	call(ctx context.Context, tool string, args map[string]any, out any) error
}

type toolError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *toolError) Error() string { return e.Code + ": " + e.Message }

// brain is the model. It decides and writes; it never calls a tool.
type brain interface {
	// assess says whether the worker can do a job from its spec alone.
	assess(ctx context.Context, j jobView) (decision, usage, error)
	// write does the work a job's spec asks for.
	write(ctx context.Context, j jobView) (work, usage, error)
	// ceiling is the most one call of each kind can cost, in dollars,
	// for a job like j: the caps are checked against it before a call.
	ceiling(j jobView, writing bool) float64
}

type decision struct {
	Take   bool   `json:"take"`
	Reason string `json:"reason"`
	Note   string `json:"note"`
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
}

// hireDTO is the escrow that hired a seller, as get_job reports it.
type hireDTO struct {
	Seller    string `json:"seller"`
	Amount    string `json:"amount"` // coins, e.g. "200000uaeth"
	Arbiter   string `json:"arbiter"`
	OnExpiry  string `json:"onExpiry"`  // "release" or "refund"
	ExpiresAt int64  `json:"expiresAt"` // unix seconds
}

type actionResult struct {
	Status    string `json:"status"`
	TxHash    string `json:"txHash"`
	ErrorCode string `json:"errorCode"`
	Message   string `json:"message"`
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
}

type worker struct {
	cfg   config
	tools tools
	brain brain
	st    *state
	now   func() time.Time
	self  string
}

// offered is the status a job takes once the worker means to offer: a
// dry run records what it would do instead.
func (w *worker) offered() string {
	if w.cfg.live {
		return jobOffered
	}
	return "would_offer"
}

// tick does one round: deliver every hire waiting on the worker, then
// look for new jobs to offer on.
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
		if err := w.reconcile(ctx); err != nil {
			return fmt.Errorf("find_jobs mine: %w", err)
		}
		var inbox struct {
			Items []struct {
				JobID string `json:"jobId"`
				Kind  string `json:"kind"`
			} `json:"items"`
		}
		if err := w.tools.call(ctx, "job_inbox", map[string]any{"noMatches": true}, &inbox); err != nil {
			return fmt.Errorf("job_inbox: %w", err)
		}
		for _, it := range inbox.Items {
			if it.Kind == "deliver" {
				if err := w.deliver(ctx, it.JobID); err != nil {
					log.Printf("job %s: %v", it.JobID, err)
				}
			}
		}
	}
	var open struct {
		Jobs []jobSummary `json:"jobs"`
	}
	if err := w.tools.call(ctx, "find_jobs", map[string]any{"state": "open", "limit": 50}, &open); err != nil {
		return fmt.Errorf("find_jobs: %w", err)
	}
	for _, j := range open.Jobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := w.consider(ctx, j); err != nil {
			if errors.Is(err, errCapReached) {
				log.Printf("%v: no more jobs this round", err)
				return nil
			}
			log.Printf("job %s: %v", j.ID, err)
		}
	}
	return nil
}

var errCapReached = errors.New("spending cap reached")

// reconcile marks offers the poster no longer can take (the job closed,
// expired, or hired someone else) as lost, so they stop counting toward
// --max-open-offers.
func (w *worker) reconcile(ctx context.Context) error {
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
	return nil
}

// room checks a model call of up to cost dollars fits the day's and the
// job's caps.
func (w *worker) room(id string, cost float64) error {
	if day := w.st.spentOn(w.now()); day+cost > w.cfg.maxPerDayUSD {
		return fmt.Errorf("%w: $%.2f spent today of $%.2f", errCapReached, day, w.cfg.maxPerDayUSD)
	}
	r, _ := w.st.job(id)
	if r.CostUSD+cost > w.cfg.maxPerJobUSD {
		return fmt.Errorf("job's cap: $%.2f spent of $%.2f", r.CostUSD, w.cfg.maxPerJobUSD)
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

// consider looks at one open job and offers on it if the worker can do it.
func (w *worker) consider(ctx context.Context, j jobSummary) error {
	if r, ok := w.st.job(j.ID); ok && r.Status != "" && r.Status != "offering" {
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
		return w.skip(j.ID, "the host doesn't have the spec")
	case j.Checked:
		return w.skip(j.ID, "carries a job check (not done by this worker)")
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
		return w.skip(j.ID, "the host doesn't have the spec")
	}
	if detail.Spec.Check != nil {
		return w.skip(j.ID, "carries a job check (not done by this worker)")
	}
	if a := strings.TrimSpace(detail.Spec.Arbiter); a != "" && !strings.EqualFold(a, "none") && a != w.cfg.trustedArbiter {
		return w.skip(j.ID, "the poster means to name an arbiter this worker doesn't trust: "+a)
	}
	view := viewOf(j.ID, detail.Spec)
	if n := len(view.Title) + len(view.Description); n > w.cfg.maxSpecBytes {
		return w.skip(j.ID, fmt.Sprintf("spec is %d bytes, over %d", n, w.cfg.maxSpecBytes))
	}

	r, _ := w.st.job(j.ID)
	if r.Status != "offering" {
		if w.openOffers() >= w.cfg.maxOpenOffers && w.cfg.live {
			return nil // try again once an offer is settled
		}
		if err := w.room(j.ID, w.brain.ceiling(view, false)); err != nil {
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
		if !d.Take {
			return w.skip(j.ID, "the model said no: "+d.Reason)
		}
		r, _ = w.st.job(j.ID)
		// Posters see who does the work: every offer says it is AI-written.
		d.Reason = oneLine(d.Reason)
		r.Status, r.Reason, r.Price, r.Note, r.At = "offering", d.Reason, price, clip("AI-written. "+d.Note, 100), w.now()
		if !w.cfg.live {
			r.Status = w.offered()
		}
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
	}
	var res actionResult
	if err := w.tools.call(ctx, "offer_on_job", map[string]any{"jobId": j.ID, "price": r.Price, "note": r.Note}, &res); err != nil {
		var te *toolError
		if errors.As(err, &te) {
			return w.skip(j.ID, "offer refused: "+te.Error())
		}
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

// dryWrite writes the work for a job the dry run would take and prints
// it, so its quality can be read before going live.
func (w *worker) dryWrite(ctx context.Context, view jobView) error {
	if err := w.room(view.ID, w.brain.ceiling(view, true)); err != nil {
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
// the worker.
func (w *worker) deliver(ctx context.Context, id string) error {
	r, _ := w.st.job(id)
	if r.Status == jobDelivered || r.Status == jobDeclined {
		return nil
	}
	var detail jobDetail
	if err := w.tools.call(ctx, "get_job", map[string]any{"jobId": id}, &detail); err != nil {
		return fmt.Errorf("get_job: %w", err)
	}
	decline := func(reason string) error {
		reason = oneLine(reason)
		r.Status, r.Reason, r.At = jobDeclined, reason, w.now()
		log.Printf("job %s: not delivering: %s", id, reason)
		return w.st.put(id, r)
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
		return decline("the host doesn't have the spec")
	}
	// agentmcp's sellerProtected and deliver_job leave gaps a worker
	// nobody watches can't afford; these are checked here, before the
	// model is paid to write.
	if reason := w.hireProblem(&detail); reason != "" {
		return decline(reason)
	}
	view := viewOf(id, detail.Spec)
	if r.Status != jobWritten {
		if err := w.room(id, w.brain.ceiling(view, true)); err != nil {
			return err
		}
		out, u, err := w.brain.write(ctx, view)
		if u.CostUSD > 0 {
			if serr := w.st.spend(id, u.CostUSD, w.now()); serr != nil {
				return serr
			}
			r, _ = w.st.job(id)
		}
		if err != nil {
			return fmt.Errorf("writing: %w", err)
		}
		if !out.Complete || strings.TrimSpace(out.Content) == "" {
			return decline("the model couldn't complete the work: " + out.Reason)
		}
		if len(out.Content) > maxWorkBytes {
			return decline(fmt.Sprintf("the work is %d bytes, over %d", len(out.Content), maxWorkBytes))
		}
		r.Status, r.Work, r.WorkHash, r.At = jobWritten, out.Content, sha(out.Content), w.now()
		if err := w.st.put(id, r); err != nil {
			return err
		}
	}
	var res actionResult
	if err := w.tools.call(ctx, "deliver_job", map[string]any{"jobId": id, "content": r.Work}, &res); err != nil {
		var te *toolError
		if errors.As(err, &te) {
			return decline("delivery refused: " + te.Error())
		}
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

// maxWorkBytes is the largest delivery the worker sends (the board takes
// up to 256 KiB).
const maxWorkBytes = 64 << 10

func viewOf(id string, s *specDTO) jobView {
	return jobView{ID: id, Title: s.Title, Description: s.Description, Budget: s.Budget, DeliverWithin: s.DeliverWithin, Tags: s.Tags}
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

func clip(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	for len(s) > n {
		r := []rune(s)
		s = string(r[:len(r)-1])
	}
	return s
}
