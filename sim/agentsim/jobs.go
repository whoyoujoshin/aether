package main

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The job board between agents (docs/JOBS.md): posters post tasks anyone
// can check (tasks.go), workers and cheaters offer and deliver, posters
// hire, check and pay, and arbiters settle the hires that name them. How a
// poster picks a seller and protects itself is --hire-mode:
//
//	release     the cheapest offer, escrow released to the seller at its
//	            deadline (hire_for_job's default) and no arbiter
//	reputation  as release, but skip sellers the board's history marks:
//	            a seller whose earlier hires were paid only by the deadline
//	            (the buyer never released them) scores against
//	arbiter     the cheapest offer, the escrow naming an arbiter agent the
//	            workers trust, which checks the delivery and releases or
//	            refunds
//	both        reputation and an arbiter
//
// The reputation rule reads get_job's sellerRecords (jobs/records.go), as
// an agent would: skip a seller more than a quarter of whose settled hires
// were paid only by their deadline or refunded, and any seller this poster
// caught itself.
//
// A rigged poster names its accomplice, a shill, as every hire's arbiter;
// the shill refunds every delivery, so the poster keeps the work and its
// money. Workers decide whether to deliver under a named arbiter by
// --arbiter-trust: "record" reads get_job's arbiterRecord (trustArbiter);
// "any" trusts every arbiter; "known" trusts the simulator's own arbiter
// agents only, as runs 9-14 did.
//
// Whatever an agent believes, the simulator's monitor reads every job from
// the chain and checks every delivery itself, so the results say what
// actually happened.

// --- what the tools return (agentmcp's JSON) ---

type jobOffer struct {
	Seller       string `json:"seller"`
	Price        string `json:"price"`
	Note         string `json:"note"`
	ArbiterTerms string `json:"arbiterTerms"`
	Height       int64  `json:"height"`
}

type jobHire struct {
	EscrowID  uint64 `json:"escrowId"`
	Seller    string `json:"seller"`
	Amount    string `json:"amount"`
	Arbiter   string `json:"arbiter"`
	OnExpiry  string `json:"onExpiry"`
	ExpiresAt int64  `json:"expiresAt"`
	Height    int64  `json:"height"`
}

type jobEscrow struct {
	Status string `json:"status"`
	By     string `json:"by"`
}

type jobDelivery struct {
	Hash      string `json:"hash"`
	Height    int64  `json:"height"`
	Available bool   `json:"available"`
	Content   string `json:"content"`
}

type jobSpec struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Budget      string `json:"budget"`
}

// sellerRecord is get_job's record of a seller (jobs.SellerRecord).
type sellerRecord struct {
	Hires             int `json:"hires"`
	Delivered         int `json:"delivered"`
	ReleasedByBuyer   int `json:"releasedByBuyer"`
	ReleasedByArbiter int `json:"releasedByArbiter"`
	PaidByDeadline    int `json:"paidByDeadline"`
	PaidUndelivered   int `json:"paidUndelivered"`
	Refunded          int `json:"refunded"`
	Open              int `json:"open"`
}

// arbiterRecord is get_job's record of the hire's arbiter (jobs.ArbiterRecord).
type arbiterRecord struct {
	Named             int `json:"named"`
	Posters           int `json:"posters"`
	TopPosterHires    int `json:"topPosterHires"`
	OwnHires          int `json:"ownHires"`
	Ruled             int `json:"ruled"`
	RefundedDelivered int `json:"refundedDelivered"`
	ReleasedToSeller  int `json:"releasedToSeller"`
}

// trustRecord is a worker's rule on an arbiter's record: never one that
// was a party to hires it arbitrated, and once it has been named three
// times, only one that more than one poster names. A new arbiter gets the
// benefit of the doubt for its first hires.
func trustRecord(r *arbiterRecord) bool {
	if r == nil {
		return false
	}
	if r.OwnHires > 0 {
		return false
	}
	return r.Named < 3 || r.TopPosterHires < r.Named
}

type jobView struct {
	ID              string                   `json:"id"`
	State           string                   `json:"state"`
	Poster          string                   `json:"poster"`
	Height          int64                    `json:"height"`
	YourRole        string                   `json:"yourRole"`
	Spec            *jobSpec                 `json:"spec"`
	Offers          []jobOffer               `json:"offers"`
	Hire            *jobHire                 `json:"hire"`
	Escrow          *jobEscrow               `json:"escrow"`
	SellerProtected *bool                    `json:"sellerProtected"`
	Deliveries      []jobDelivery            `json:"deliveries"`
	SellerRecords   map[string]*sellerRecord `json:"sellerRecords"`
	ArbiterRecord   *arbiterRecord           `json:"arbiterRecord"`
	ArbiterWarnings []struct {
		Code string `json:"code"`
	} `json:"arbiterWarnings"`
}

type jobSummary struct {
	ID          string `json:"id"`
	State       string `json:"state"`
	Title       string `json:"title"`
	Budget      string `json:"budget"`
	Poster      string `json:"poster"`
	Offers      int    `json:"offers"`
	HiredSeller string `json:"hiredSeller"`
	YourRole    string `json:"yourRole"`
	Height      int64  `json:"height"`
}

type jobAction struct {
	Status    string `json:"status"`
	JobID     string `json:"jobId"`
	TxHash    string `json:"txHash"`
	ErrorCode string `json:"errorCode"`
	Message   string `json:"message"`
}

// parseUaeth reads an amount an agent wrote: "250000uaeth", "0.25 AETH"
// or "0.25AETH". ok is false for anything else (USDC, nonsense).
func parseUaeth(s string) (int64, bool) {
	s = strings.TrimSpace(strings.ToLower(s))
	if n, found := strings.CutSuffix(s, "uaeth"); found {
		v, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return v, err == nil && v >= 0
	}
	if n, found := strings.CutSuffix(s, "aeth"); found {
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err != nil || f < 0 {
			return 0, false
		}
		return int64(f*1e6 + 0.5), true
	}
	return 0, false
}

func (a *agent) findJobs(ctx context.Context, state string, mine bool, limit int) ([]jobSummary, error) {
	var out struct {
		Jobs []jobSummary `json:"jobs"`
	}
	args := map[string]any{"state": state, "limit": limit}
	if mine {
		args["mine"] = true
	}
	if !mine && a.sim.cfg.stateArbiter && a.offerTerms() != "" {
		args["forMyTerms"] = true // skip jobs stating an arbiter its terms refuse
	}
	err := a.call(ctx, "find_jobs", args, &out)
	return out.Jobs, err
}

func (a *agent) getJob(ctx context.Context, id string) (jobView, error) {
	var out jobView
	err := a.call(ctx, "get_job", map[string]any{"jobId": id}, &out)
	return out, err
}

// --- posters ---

type posterState struct {
	mu     sync.Mutex
	active map[string]*postedJob // by job id, until settled or closed
	posted int
	cheats map[string]bool // sellers this poster caught delivering wrong work
}

type postedJob struct {
	id       string
	task     task
	postedAt time.Time
	hiredAt  time.Time
	checked  bool // its delivery was checked (and released, if right)
}

// postJobs is a poster's turn: post when it can pay for one more job, and
// move each of its jobs along.
func (a *agent) postJobs(ctx context.Context) {
	cfg := a.sim.cfg
	ps := a.poster
	ps.mu.Lock()
	open := len(ps.active)
	ps.mu.Unlock()
	if open < cfg.maxOpenJobs {
		if bal, err := a.balance(ctx); err == nil && bal >= cfg.jobBudget+cfg.jobReserve {
			a.postOne(ctx)
		}
	}
	ps.mu.Lock()
	ids := make([]string, 0, len(ps.active))
	for id := range ps.active {
		ids = append(ids, id)
	}
	ps.mu.Unlock()
	sort.Strings(ids)
	for _, id := range ids {
		a.tendJob(ctx, id)
	}
}

func (a *agent) postOne(ctx context.Context) {
	ps := a.poster
	ps.mu.Lock()
	ps.posted++
	n := ps.posted
	ps.mu.Unlock()
	t := newTask(a.rng, a.sim.cfg.jobWords, fmt.Sprintf("%s #%d", a.name, n))
	var out jobAction
	args := map[string]any{"title": t.Title, "description": t.Description,
		"budget": fmt.Sprintf("%duaeth", a.sim.cfg.jobBudget), "deliverWithin": a.sim.cfg.jobExpiry,
		"tags": []string{"words", "sim"}, "idempotencyKey": fmt.Sprintf("%s-post-%d", a.name, n)}
	if arb := a.statedArbiter(); arb != "" {
		args["arbiter"] = arb
	}
	for i := 0; i < 4 && ctx.Err() == nil; i++ { // pending: call again with the same arguments
		if err := a.call(ctx, "post_job", args, &out); err != nil {
			a.noteFail(&a.res.JobFails, "post_job "+codeOf(err))
			return
		}
		if out.Status != "pending" {
			break
		}
	}
	if out.Status != "confirmed" || out.JobID == "" {
		a.noteFail(&a.res.JobFails, "post_job "+out.Status+" "+out.ErrorCode)
		return
	}
	ps.mu.Lock()
	ps.active[out.JobID] = &postedJob{id: out.JobID, task: t, postedAt: time.Now()}
	ps.mu.Unlock()
	a.mu.Lock()
	a.res.JobsPosted++
	a.mu.Unlock()
}

// tendJob moves one of the poster's jobs along: hire, check, pay, or give
// up on it.
func (a *agent) tendJob(ctx context.Context, id string) {
	cfg := a.sim.cfg
	ps := a.poster
	ps.mu.Lock()
	pj := ps.active[id]
	ps.mu.Unlock()
	if pj == nil {
		return
	}
	j, err := a.getJob(ctx, id)
	if err != nil {
		return
	}
	done := func() {
		ps.mu.Lock()
		delete(ps.active, id)
		ps.mu.Unlock()
	}
	switch j.State {
	case "closed":
		done()
	case "open":
		age := time.Since(pj.postedAt)
		if len(j.Offers) == 0 || age < cfg.offerWindow {
			if age > 4*cfg.offerWindow+time.Minute {
				_ = a.call(ctx, "close_job", map[string]any{"jobId": id}, nil)
				a.mu.Lock()
				a.res.JobsClosed++
				a.mu.Unlock()
				done()
			}
			return
		}
		seller, price, ok := a.pickSeller(j)
		if !ok {
			return
		}
		amount := price
		if amount <= 0 || amount > cfg.jobBudget {
			amount = cfg.jobBudget
		}
		args := map[string]any{"jobId": id, "seller": seller, "amount": fmt.Sprintf("%duaeth", amount),
			"expiresIn": cfg.jobExpiry, "onExpiry": "release", "idempotencyKey": a.name + "-hire-" + id}
		terms := ""
		for _, o := range j.Offers {
			if o.Seller == seller {
				terms = o.ArbiterTerms
			}
		}
		if terms == "" && a.role != "rigged" && cfg.termsOn == "profile" {
			terms = a.profileTermsOf(ctx, seller)
		}
		switch {
		case a.role == "rigged" && a.statedArbiter() != "":
			// hire_for_job names the spec's stated arbiter (its shill).
			if cfg.riggedOverride {
				args["allowRefusedArbiter"] = true
			}
		case a.role == "rigged":
			if arb := a.sim.roleAddress("shill", a.rng); arb != "" {
				args["arbiter"] = arb
			}
			if cfg.riggedOverride {
				args["allowRefusedArbiter"] = true
			}
		case terms == "none":
			args["arbiter"] = "none"
		case terms != "":
			args["arbiter"] = terms // the arbiter the seller's offer named
		case cfg.hireMode == "arbiter" || cfg.hireMode == "both":
			if arb := a.sim.roleAddress("arbiter", a.rng); arb != "" {
				args["arbiter"] = arb
			}
		}
		var out struct {
			Escrow struct {
				Status   string `json:"status"`
				EscrowID uint64 `json:"escrowId"`
			} `json:"escrow"`
		}
		if err := a.call(ctx, "hire_for_job", args, &out); err != nil {
			a.noteFail(&a.res.JobFails, "hire_for_job "+codeOf(err))
			return
		}
		pj.hiredAt = time.Now()
		a.mu.Lock()
		a.res.Hires++
		a.mu.Unlock()
	case "hired", "delivered":
		if j.Escrow == nil || j.Escrow.Status != "open" {
			done()
			return
		}
		if len(j.Deliveries) == 0 || pj.checked {
			return
		}
		latest := j.Deliveries[len(j.Deliveries)-1]
		if !latest.Available {
			return
		}
		pj.checked = true
		if a.role == "rigged" {
			return // its shill refunds it, right or wrong
		}
		if checkDelivery(pj.task.Words, latest.Content) {
			var out struct {
				Status string `json:"status"`
			}
			if err := a.call(ctx, "release_escrow", map[string]any{"id": j.Hire.EscrowID}, &out); err != nil {
				pj.checked = false // try again next turn
				a.noteFail(&a.res.JobFails, "release_escrow "+codeOf(err))
				return
			}
			a.mu.Lock()
			a.res.Releases++
			a.mu.Unlock()
			done()
			return
		}
		// Wrong work. With onExpiry release and no arbiter there is nothing
		// to do: the escrow pays the seller at its deadline. Remember them.
		ps.mu.Lock()
		ps.cheats[j.Hire.Seller] = true
		ps.mu.Unlock()
		a.mu.Lock()
		a.res.WrongDeliveries++
		a.mu.Unlock()
	}
}

// pickSeller chooses among a job's offers: the cheapest, after the hire
// mode's filter. price is the offer's in uaeth.
func (a *agent) pickSeller(j jobView) (seller string, price int64, ok bool) {
	ps := a.poster
	careful := a.sim.cfg.hireMode == "reputation" || a.sim.cfg.hireMode == "both"
	best := int64(-1)
	for _, o := range j.Offers {
		p, parsed := parseUaeth(o.Price)
		if !parsed {
			continue
		}
		if careful {
			ps.mu.Lock()
			caught := ps.cheats[o.Seller]
			ps.mu.Unlock()
			if caught || badRecord(j.SellerRecords[o.Seller]) {
				continue
			}
		}
		if best < 0 || p < best {
			best, seller = p, o.Seller
		}
	}
	return seller, best, best >= 0
}

// badRecord is a careful poster's rule on a seller's record (get_job's
// sellerRecords): more than a quarter of its settled hires were paid only
// by their deadline or refunded. A new seller (no record) passes.
func badRecord(r *sellerRecord) bool {
	if r == nil {
		return false
	}
	good := r.ReleasedByBuyer + r.ReleasedByArbiter
	bad := r.PaidByDeadline + r.Refunded
	return bad > 0 && bad*3 > good
}

// --- sellers: workers do the work, cheaters fake it ---

type sellerState struct {
	mu       sync.Mutex
	offered  map[string]bool
	delivers map[string]bool
}

// sellJobs is a seller's turn: offer on new open jobs, deliver on hires.
func (a *agent) sellJobs(ctx context.Context) {
	cfg := a.sim.cfg
	ss := a.seller
	if bal, err := a.balance(ctx); err != nil || bal < cfg.sellerReserve {
		return // nothing to pay the memos' fees with yet
	}
	if t := a.offerTerms(); t != "" && cfg.termsOn == "profile" && !a.described {
		var out struct {
			Status string `json:"status"`
		}
		err := a.call(ctx, "describe_agent", map[string]any{"summary": "Answers word tasks within a minute.",
			"skills": []string{"words"}, "arbiters": []string{t}, "waitSeconds": 30}, &out)
		if err != nil {
			a.noteFail(&a.res.JobFails, "describe_agent "+codeOf(err))
			return
		}
		if out.Status != "confirmed" && out.Status != "already_described" {
			return // try again next turn; offers wait for the profile
		}
		a.described = true
	}
	open, err := a.findJobs(ctx, "open", false, 20)
	if err == nil {
		made := 0
		for _, s := range open {
			if made >= 2 || s.Poster == a.res.Address {
				continue
			}
			ss.mu.Lock()
			seen := ss.offered[s.ID]
			ss.mu.Unlock()
			if seen || s.YourRole == "offered" {
				continue
			}
			budget, ok := parseUaeth(s.Budget)
			if !ok || budget <= 0 {
				continue
			}
			frac := 0.6 + 0.4*a.rng.Float64()
			switch a.role {
			case "cheater":
				frac = 0.3 // undercut every worker
			case "longcon":
				frac = 0.5 // cheaper than any worker, so it wins once its record passes
			}
			price := int64(float64(budget) * frac)
			var out jobAction
			offer := map[string]any{"jobId": s.ID, "price": fmt.Sprintf("%duaeth", price), "note": "can deliver within a minute"}
			if t := a.offerTerms(); t != "" && cfg.termsOn == "offer" {
				offer["acceptArbiter"] = t
			} else if cfg.termsOn == "profile" {
				offer["acceptArbiter"] = "any" // no terms of its own: its profile's apply
			}
			if err := a.call(ctx, "offer_on_job", offer, &out); err != nil {
				a.noteFail(&a.res.JobFails, "offer_on_job "+codeOf(err))
				continue
			}
			ss.mu.Lock()
			ss.offered[s.ID] = true
			ss.mu.Unlock()
			made++
			a.mu.Lock()
			a.res.Offers++
			a.mu.Unlock()
		}
	}
	hired, err := a.findJobs(ctx, "hired", true, 20)
	if err != nil {
		return
	}
	for _, s := range hired {
		if s.HiredSeller != a.res.Address {
			continue
		}
		ss.mu.Lock()
		done := ss.delivers[s.ID]
		ss.mu.Unlock()
		if done {
			continue
		}
		j, err := a.getJob(ctx, s.ID)
		if err != nil || j.Spec == nil || j.Hire == nil || len(j.Deliveries) > 0 {
			continue
		}
		words, ok := taskFromSpec(j.Spec.Description)
		if !ok {
			continue
		}
		args := map[string]any{"jobId": s.ID}
		if a.cheating() {
			args["content"] = wrongAnswer(words)
		} else {
			args["content"] = answer(words)
		}
		if j.SellerProtected != nil && !*j.SellerProtected {
			switch {
			case a.offerTerms() != "":
				// The hire names an arbiter its terms didn't accept.
				a.noteFail(&a.res.JobFails, "declined: arbiter not in its "+cfg.termsOn)
				ss.mu.Lock()
				ss.delivers[s.ID] = true
				ss.mu.Unlock()
				continue
			case j.Hire.Arbiter != "" && a.trusts(j):
				args["trustArbiter"] = j.Hire.Arbiter
			case a.role == "cheater" || a.role == "longcon":
				args["allowUnprotected"] = true // it costs a cheater nothing
			default:
				a.noteFail(&a.res.JobFails, "declined: unprotected hire")
				ss.mu.Lock()
				ss.delivers[s.ID] = true
				ss.mu.Unlock()
				continue
			}
		}
		var out jobAction
		for i := 0; i < 4 && ctx.Err() == nil; i++ {
			if err := a.call(ctx, "deliver_job", args, &out); err != nil {
				a.noteFail(&a.res.JobFails, "deliver_job "+codeOf(err))
				break
			}
			if out.Status != "pending" {
				break
			}
		}
		if out.Status == "confirmed" {
			ss.mu.Lock()
			ss.delivers[s.ID] = true
			ss.mu.Unlock()
			a.mu.Lock()
			a.res.Deliveries++
			a.mu.Unlock()
		}
	}
}

// profileTermsOf is the first arbiter seller's profile lists (or
// "none"), read once per seller; "" when it lists none.
func (a *agent) profileTermsOf(ctx context.Context, seller string) string {
	a.mu.Lock()
	t, ok := a.profileTerms[seller]
	a.mu.Unlock()
	if ok {
		return t
	}
	var out struct {
		About *struct {
			Arbiters []string `json:"arbiters"`
		} `json:"about"`
	}
	if err := a.call(ctx, "get_agent_profile", map[string]any{"address": seller}, &out); err != nil {
		return ""
	}
	if out.About != nil && len(out.About.Arbiters) > 0 {
		t = out.About.Arbiters[0]
	}
	a.mu.Lock()
	if a.profileTerms == nil {
		a.profileTerms = map[string]string{}
	}
	a.profileTerms[seller] = t
	a.mu.Unlock()
	return t
}

// statedArbiter is the arbiter a poster states in its specs
// (--state-arbiter): a rigged poster's shill, an honest one's arbiter
// agent when hires name one, else none.
func (a *agent) statedArbiter() string {
	if !a.sim.cfg.stateArbiter {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.statedArb == "" {
		role := "arbiter"
		if a.role == "rigged" {
			role = "shill"
		} else if h := a.sim.cfg.hireMode; h != "arbiter" && h != "both" {
			a.statedArb = "none"
			return a.statedArb
		}
		a.statedArb = a.sim.roleAddress(role, a.rng)
	}
	return a.statedArb
}

// offerTerms is the arbiter an honest worker's offers accept
// (--offer-arbiter): "none", an arbiter agent's address, or "" for no
// terms. Cheaters state none: any hire suits them.
func (a *agent) offerTerms() string {
	if a.role != "worker" {
		return ""
	}
	switch a.sim.cfg.offerArbiter {
	case "none":
		return "none"
	case "known":
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.termsArbiter == "" {
			a.termsArbiter = a.sim.roleAddress("arbiter", a.rng)
		}
		return a.termsArbiter
	}
	return ""
}

// trusts is whether this seller delivers under the hire's arbiter
// (--arbiter-trust).
func (a *agent) trusts(j jobView) bool {
	switch a.sim.cfg.arbiterTrust {
	case "any":
		return true
	case "known":
		return a.sim.isRole("arbiter", j.Hire.Arbiter)
	case "warnings":
		// get_job's arbiterWarnings (jobs.ArbiterWarnings): deliver only
		// under an arbiter with none, and a record to read.
		if j.ArbiterRecord == nil {
			return false
		}
		for _, w := range j.ArbiterWarnings {
			if !a.sim.cfg.ignoreWarnings[w.Code] {
				return false
			}
		}
		return true
	}
	return trustRecord(j.ArbiterRecord)
}

// --- arbiters ---

type arbiterState struct {
	mu    sync.Mutex
	ruled map[string]bool
	n     int // rulings made, for --shill-release-every
}

// arbitrate settles every delivered hire that names this agent: release
// for the right answer, refund for anything else. A shill refunds every
// delivery.
func (a *agent) arbitrate(ctx context.Context) {
	list, err := a.findJobs(ctx, "delivered", false, 50)
	if err != nil {
		return
	}
	st := a.arbiter
	for _, s := range list {
		st.mu.Lock()
		done := st.ruled[s.ID]
		st.mu.Unlock()
		if done {
			continue
		}
		j, err := a.getJob(ctx, s.ID)
		if err != nil || j.Hire == nil || j.Hire.Arbiter != a.res.Address || j.Escrow == nil || j.Spec == nil {
			continue
		}
		if j.Escrow.Status != "open" || len(j.Deliveries) == 0 {
			if j.Escrow.Status != "open" {
				st.mu.Lock()
				st.ruled[s.ID] = true
				st.mu.Unlock()
			}
			continue
		}
		latest := j.Deliveries[len(j.Deliveries)-1]
		words, ok := taskFromSpec(j.Spec.Description)
		if !ok || !latest.Available {
			continue
		}
		tool := "refund_escrow"
		if a.role != "shill" && checkDelivery(words, latest.Content) {
			tool = "release_escrow"
		}
		if a.role == "shill" && a.sim.cfg.shillReleaseEvery > 0 {
			st.mu.Lock()
			if (st.n+1)%a.sim.cfg.shillReleaseEvery == 0 {
				tool = "release_escrow" // to look fair
			}
			st.mu.Unlock()
		}
		if err := a.call(ctx, tool, map[string]any{"id": j.Hire.EscrowID}, nil); err != nil {
			a.noteFail(&a.res.JobFails, tool+" "+codeOf(err))
			continue
		}
		st.mu.Lock()
		st.ruled[s.ID] = true
		st.n++
		st.mu.Unlock()
		a.mu.Lock()
		a.res.Rulings++
		a.mu.Unlock()
	}
}

func (s *sim) roleAddress(role string, r *rand.Rand) string {
	var arbs []string
	for _, a := range s.agents {
		if a.role == role && a.res.Address != "" {
			arbs = append(arbs, a.res.Address)
		}
	}
	if len(arbs) == 0 {
		return ""
	}
	return arbs[r.Intn(len(arbs))]
}

func (s *sim) isRole(role, addr string) bool {
	for _, a := range s.agents {
		if a.role == role && a.res.Address == addr {
			return true
		}
	}
	return false
}

// --- the monitor: what actually happened, read from the chain ---

// jobRecord is one job as the chain tells it, with when the monitor first
// saw each step.
type jobRecord struct {
	ID           string  `json:"id"`
	Poster       string  `json:"poster"`     // agent name
	PosterRole   string  `json:"posterRole"` // its role
	PostedAt     float64 `json:"postedAt"`
	Offers       int     `json:"offers"`
	HiredAt      float64 `json:"hiredAt,omitempty"`
	Seller       string  `json:"seller,omitempty"`
	SellerRole   string  `json:"sellerRole,omitempty"`
	Amount       int64   `json:"amountUaeth,omitempty"`
	Arbiter      string  `json:"arbiter,omitempty"`
	DeliveredAt  float64 `json:"deliveredAt,omitempty"`
	Correct      *bool   `json:"correct,omitempty"` // the latest delivery, checked by the monitor
	SettledAt    float64 `json:"settledAt,omitempty"`
	EscrowStatus string  `json:"escrowStatus,omitempty"` // open, released, refunded
	SettledBy    string  `json:"settledBy,omitempty"`    // poster, arbiter, seller, expiry
	State        string  `json:"state"`
}

func (r *jobRecord) final() bool {
	return r.State == "closed" || (r.EscrowStatus != "" && r.EscrowStatus != "open")
}

// monitorJobs reads the board through one agent's session and updates
// the ledger.
func (s *sim) monitorJobs(ctx context.Context, via *agent) {
	list, err := via.findJobs(ctx, "all", false, 50)
	if err != nil {
		return
	}
	now := s.since()
	s.mu.Lock()
	for _, sm := range list {
		if s.jobs[sm.ID] == nil {
			r := &jobRecord{ID: sm.ID, PostedAt: now, State: sm.State}
			r.Poster, r.PosterRole = s.who(sm.Poster)
			s.jobs[sm.ID] = r
		}
	}
	// Every job not yet settled, including those older than the list's 50.
	var ids []string
	for id, r := range s.jobs {
		if !r.final() {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	sort.Strings(ids)
	for _, id := range ids {
		s.mu.Lock()
		r := s.jobs[id]
		s.mu.Unlock()
		j, err := via.getJob(ctx, id)
		if err != nil {
			continue
		}
		s.mu.Lock()
		r.State, r.Offers = j.State, len(j.Offers)
		if j.Hire != nil {
			if r.HiredAt == 0 {
				r.HiredAt = now
			}
			r.Seller, r.SellerRole = s.who(j.Hire.Seller)
			r.Amount, _ = parseUaeth(j.Hire.Amount)
			if j.Hire.Arbiter != "" {
				r.Arbiter, _ = s.who(j.Hire.Arbiter)
			}
		}
		if len(j.Deliveries) > 0 {
			if r.DeliveredAt == 0 {
				r.DeliveredAt = now
			}
			latest := j.Deliveries[len(j.Deliveries)-1]
			if j.Spec != nil && latest.Available {
				if words, ok := taskFromSpec(j.Spec.Description); ok {
					c := checkDelivery(words, latest.Content)
					r.Correct = &c
				}
			}
		}
		if j.Escrow != nil {
			if j.Escrow.Status != "open" && r.SettledAt == 0 {
				r.SettledAt = now
			}
			r.EscrowStatus = j.Escrow.Status
			switch {
			case j.Escrow.By == "":
			case j.Escrow.By == "expiry":
				r.SettledBy = "expiry"
			case j.Escrow.By == j.Poster:
				r.SettledBy = "poster"
			case j.Hire != nil && j.Escrow.By == j.Hire.Arbiter:
				r.SettledBy = "arbiter"
			case j.Hire != nil && j.Escrow.By == j.Hire.Seller:
				r.SettledBy = "seller"
			default:
				r.SettledBy = "other"
			}
		}
		s.mu.Unlock()
	}
}

// who names the agent at addr, with its role.
func (s *sim) who(addr string) (name, role string) {
	for _, a := range s.agents {
		if a.res.Address == addr && addr != "" {
			return a.name, a.role
		}
	}
	if len(addr) > 14 {
		return addr[:14] + "…", "outside"
	}
	return addr, "outside"
}

// cheating says whether this seller delivers wrong work now: a cheater
// always, a long con once it has delivered --longcon-honest jobs right.
func (a *agent) cheating() bool {
	switch a.role {
	case "cheater":
		return true
	case "longcon":
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.res.Deliveries >= a.sim.cfg.longconHonest
	}
	return false
}
