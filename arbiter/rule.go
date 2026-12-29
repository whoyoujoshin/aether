package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/jobcheck"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// A ruling settles one job's hire: the arbiter releases the escrow to the
// seller or refunds it to the buyer, and the transaction's memo names the
// sha256 of the ruling document, so anyone can fetch the document (GET
// /ruling) and check it is the one the chain settled on.
const (
	rulingVersion = "arbiter:v1"
	memoPrefix    = "arbiter:v1:"

	verdictRelease = "release"
	verdictRefund  = "refund"

	methodCheck      = "check"       // the job's own check, run on the delivery
	methodModel      = "model"       // a model read the spec and the delivery
	methodNoDelivery = "no-delivery" // nothing delivered by the spec's deliverWithin

	statusPending    = "pending"    // decided and sent; the escrow isn't settled yet
	statusSettled    = "settled"    // the escrow was settled by this ruling
	statusSuperseded = "superseded" // someone else settled the escrow first
)

// Ruling is the document whose hash goes on chain. Its JSON is stored and
// served byte for byte; its fields are what the arbiter saw and decided.
type Ruling struct {
	Version          string                  `json:"version"`
	ChainID          string                  `json:"chainId"`
	Arbiter          string                  `json:"arbiter"`
	JobID            string                  `json:"jobId"`
	EscrowID         uint64                  `json:"escrowId"`
	Buyer            string                  `json:"buyer"`
	Seller           string                  `json:"seller"`
	Amount           string                  `json:"amount"`
	SpecHash         string                  `json:"specHash"`
	DeliveryHash     string                  `json:"deliveryHash,omitempty"`
	DeliveryTx       string                  `json:"deliveryTx,omitempty"`
	Method           string                  `json:"method"`
	Model            string                  `json:"model,omitempty"`
	Check            *jobs.CheckResult       `json:"check,omitempty"`
	CheckAttestation *jobcheck.SignedVerdict `json:"checkAttestation,omitempty"`
	Findings         []Finding               `json:"findings,omitempty"`
	Verdict          string                  `json:"verdict"`
	Reasons          string                  `json:"reasons"`
	DecidedAt        string                  `json:"decidedAt"`
	// Call is set on a ruling about an escrowed call (calls.go); JobID is
	// then "call-<escrow id>" and the fields about a job's spec are empty.
	Call *CallRuling `json:"call,omitempty"`
}

// Finding is one requirement of the spec and whether the delivery meets it.
type Finding struct {
	Requirement string `json:"requirement"`
	Met         bool   `json:"met"`
	Note        string `json:"note"`
}

// Judgment is what a judge decided about a delivery.
type Judgment struct {
	Verdict  string
	Reasons  string
	Findings []Finding
	Model    string
}

// judge decides a delivery against its spec (claudeJudge).
type judge interface {
	Judge(ctx context.Context, spec jobs.Spec, delivery []byte) (Judgment, error)
}

// errDeclined is a judge declining to decide (a model's refusal): the
// arbiter makes no ruling, and a USDC payment on Base (settled only after
// a ruling) isn't taken.
var errDeclined = errors.New("the model declined to judge this delivery")

// errModelUnavailable is a judge that couldn't be asked at all: the
// model's API is down, overloaded, or refusing this arbiter's key.
// Nothing in a job's spec or delivery causes it, so such an ask isn't
// held against the day's allowance of asks without a ruling.
var errModelUnavailable = errors.New("the model's API is unavailable")

// chain is what the arbiter reads and sends through a node, with its key.
type chain interface {
	Address() string
	ChainID() string
	Height(ctx context.Context) (int64, error)
	Escrow(ctx context.Context, id uint64) (*escrow.Escrow, error)
	EscrowOutcome(ctx context.Context, id uint64) (*wallet.EscrowOutcome, error)
	Tx(ctx context.Context, hash string) (*wallet.TransactionDetail, error)
	// Settle signs the arbiter's release or refund of escrow id.
	Settle(ctx context.Context, id uint64, release bool, memo string, timeout uint64) (signedTx, error)
	Broadcast(ctx context.Context, tx signedTx) (code uint32, log string, err error)
}

type signedTx struct {
	Hash string
	raw  any
}

// board reads the job board from the chain.
type board interface {
	Fresh(ctx context.Context, maxAge time.Duration) ([]jobs.Job, error)
}

// texts reads a spec or a delivery from the job board's host by hash
// (checked; nil when the host doesn't have it).
type texts interface {
	Get(ctx context.Context, hash string, max int) ([]byte, error)
}

// refusal is a request the arbiter turns down without ruling: the paywall
// charges only for a 2xx answer, so the requester pays nothing.
type refusal struct {
	HTTP    int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	// Retry, when set, is when asking again may succeed (RFC 3339).
	Retry string `json:"retryAfter,omitempty"`
}

func (r *refusal) Error() string { return r.Code + ": " + r.Message }

func refuse(status int, code, format string, args ...any) *refusal {
	return &refusal{HTTP: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

type service struct {
	chain  chain
	board  board
	texts  texts
	judge  judge            // nil: unchecked jobs aren't ruled on
	checks jobs.Runner      // nil: checked jobs aren't ruled on locally
	remote *jobcheck.Client // nil: no isolated runner; docker or off
	store  *store
	now    func() time.Time

	maxJudgeBytes int
	maxModelDay   int // asks of the model a UTC day, whatever their end (0: no limit)
	// maxModelJobDay is how often the model is asked about one job a UTC
	// day (0: no limit).
	maxModelJobDay int
	// maxUnruledDay is how many asks a UTC day may end without a ruling
	// before requests that are charged only for a ruling are turned away
	// from the model (0: no limit). See unruledLimit.
	maxUnruledDay int
	confirmWait   time.Duration
	metrics       *arbiterMetrics
	// calls is what rulings on escrowed calls read (calls.go); nil: off.
	calls *callDeps

	ruling sync.Mutex // one ruling at a time
}

// rule decides job jobID and sends the settlement. It returns the stored
// record (status pending or settled), or a *refusal.
func (s *service) rule(ctx context.Context, jobID string) (*record, error) {
	if !jobs.ValidID(jobID) {
		return nil, refuse(http.StatusBadRequest, "bad_job_id", "jobId is the job's %d hex digits", jobs.IDLength)
	}
	if !s.ruling.TryLock() {
		return nil, &refusal{HTTP: http.StatusServiceUnavailable, Code: "busy", Message: "another ruling is being made; ask again in a minute",
			Retry: s.now().Add(time.Minute).UTC().Format(time.RFC3339)}
	}
	defer s.ruling.Unlock()

	if rec := s.store.forJob(jobID); rec != nil {
		return nil, &refusal{HTTP: http.StatusConflict, Code: "already_ruled",
			Message: fmt.Sprintf("job %s was ruled on already (%s, escrow %d, %s): GET /ruling?job=%s", jobID, rec.ruling.Verdict, rec.ruling.EscrowID, rec.Status, jobID)}
	}

	r, err := s.decide(ctx, jobID, false)
	if err != nil {
		return nil, err
	}
	return s.send(ctx, r)
}

// precheck runs every test rule makes except the judgment itself (no
// check is run and no model is asked), so a requester can learn for free
// whether a paid request would get a ruling. It says how the job would be
// decided. It can't promise a ruling: the model may still decline, and
// the chain may move on before the request.
func (s *service) precheck(ctx context.Context, jobID string) (string, error) {
	if !jobs.ValidID(jobID) {
		return "", refuse(http.StatusBadRequest, "bad_job_id", "jobId is the job's %d hex digits", jobs.IDLength)
	}
	if rec := s.store.forJob(jobID); rec != nil {
		return "", &refusal{HTTP: http.StatusConflict, Code: "already_ruled",
			Message: fmt.Sprintf("job %s was ruled on already (%s, escrow %d, %s): GET /ruling?job=%s", jobID, rec.ruling.Verdict, rec.ruling.EscrowID, rec.Status, jobID)}
	}
	r, err := s.decide(ctx, jobID, true)
	if err != nil {
		return "", err
	}
	return r.Method, nil
}

// decide reads the job and makes the ruling, without sending anything.
// With dry set it stops before running a check or asking the model,
// returning the ruling so far with its Method only.
func (s *service) decide(ctx context.Context, jobID string, dry bool) (*Ruling, error) {
	me := s.chain.Address()
	// Read the board as of now: a job, hire or delivery made seconds ago
	// must count, and the scan cache keeps a fresh read to the newest
	// blocks. Rulings come one at a time, so this doesn't pile up.
	all, err := s.board.Fresh(ctx, 0)
	if err != nil {
		return nil, refuse(http.StatusServiceUnavailable, "board_unavailable", "couldn't read the job board from the chain: %v", err)
	}
	var job *jobs.Job
	for i := range all {
		if all[i].ID == jobID {
			job = &all[i]
			break
		}
	}
	switch {
	case job == nil:
		return nil, refuse(http.StatusNotFound, "no_job", "the job board has no job %s", jobID)
	case job.Hire == nil:
		return nil, refuse(http.StatusConflict, "not_hired", "job %s has no hire yet: there is no escrow to rule on", jobID)
	case job.Hire.Arbiter != me:
		return nil, refuse(http.StatusConflict, "not_arbiter", "job %s's hire doesn't name this arbiter (%s); only the arbiter an escrow names can settle it", jobID, me)
	}
	hire := job.Hire

	e, err := s.chain.Escrow(ctx, hire.EscrowID)
	if errors.Is(err, wallet.ErrEscrowNotFound) {
		return nil, refuse(http.StatusConflict, "settled", "escrow %d (job %s) is already settled", hire.EscrowID, jobID)
	}
	if err != nil {
		return nil, refuse(http.StatusServiceUnavailable, "chain_unavailable", "reading escrow %d: %v", hire.EscrowID, err)
	}
	if e.Arbiter != me || e.Payee != hire.Seller || e.Terms != jobs.Terms(jobID) {
		return nil, refuse(http.StatusConflict, "escrow_mismatch", "escrow %d doesn't match job %s's hire on the board", e.Id, jobID)
	}
	if problems := jobs.CheckHire(all, jobID, e.Id, e.Payee, e.Amount.AmountOf(wallet.BaseDenom)); len(problems) > 0 {
		msgs := make([]string, len(problems))
		for i, p := range problems {
			msgs[i] = p.Message
		}
		return nil, refuse(http.StatusConflict, "hire_unchecked",
			"the board doesn't show the seller agreed to this hire (%s); the arbiter rules only on hires the seller took on", strings.Join(msgs, "; "))
	}

	// CheckHire holds the hire to the offer's price; the offer also says
	// which arbiters the seller accepts (its terms: none, or up to two
	// addresses; empty for any). A seller whose offer doesn't accept this
	// arbiter never took on a hire naming it: its own tools treat that
	// hire as unprotected and don't deliver, and a refund would be paid
	// from bonds it posted for other jobs. The board keeps one offer a
	// seller, the latest before the hire (the one CheckHire reads); should
	// it ever show more, every one must accept. Addresses are compared as
	// written, so another spelling of this address is refused too.
	offered := false
	for _, o := range job.Offers {
		if o.Seller != e.Payee {
			continue
		}
		offered = true
		if !o.AcceptsArbiter(me) {
			return nil, refuse(http.StatusConflict, "hire_unchecked",
				"the seller's offer on job %s accepts %s, not this arbiter (%s); the arbiter rules only on hires the seller took on",
				jobID, arbiterTermsText(o.ArbiterTerms), me)
		}
	}
	if !offered {
		return nil, refuse(http.StatusConflict, "hire_unchecked", "the board doesn't show an offer by the seller on job %s", jobID)
	}

	specBytes, err := s.texts.Get(ctx, job.SpecHash, jobs.MaxSpecBytes)
	if err != nil || specBytes == nil {
		return nil, refuse(http.StatusServiceUnavailable, "spec_unavailable", "the job board host doesn't have job %s's spec right now (%v); ask again later", jobID, err)
	}
	spec, err := jobs.DecodeSpec(specBytes)
	if err != nil {
		return nil, refuse(http.StatusConflict, "bad_spec", "job %s's spec doesn't decode: %v", jobID, err)
	}

	r := &Ruling{
		Version: rulingVersion, ChainID: s.chain.ChainID(), Arbiter: me, JobID: jobID, EscrowID: e.Id,
		Buyer: e.Payer, Seller: e.Payee, Amount: e.Amount.String(), SpecHash: job.SpecHash,
	}

	if len(job.Deliveries) == 0 {
		return s.noDelivery(ctx, r, spec, hire)
	}
	latest := job.Deliveries[len(job.Deliveries)-1]
	delivery, err := s.texts.Get(ctx, latest.Hash, jobs.MaxDeliveryBytes)
	if err != nil || delivery == nil {
		return nil, refuse(http.StatusServiceUnavailable, "delivery_unavailable", "the job board host doesn't have the latest delivery (%s) right now (%v); ask again later", latest.Hash, err)
	}
	r.DeliveryHash, r.DeliveryTx = latest.Hash, latest.TxHash

	if spec.Check != nil {
		if s.checks == nil && s.remote == nil {
			return nil, refuse(http.StatusConflict, "checks_off",
				"job %s has a check, and this arbiter doesn't run checks yet; the escrow's deadline decides it", jobID)
		}
		if dry {
			if s.remote != nil {
				hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := s.remote.Health(hctx)
				cancel()
				if err != nil {
					return nil, refuse(http.StatusServiceUnavailable, "check_error",
						"the check runner isn't reachable: %v", err)
				}
			}
			r.Method = methodCheck
			return r, nil
		}
		cctx, cancel := context.WithTimeout(ctx, spec.Check.Timeout()+6*time.Minute) // pull + run
		started := time.Now()
		res, att, err := s.runCheck(cctx, jobID, *spec.Check, delivery)
		cancel()
		s.metrics.observeCheck(res, err, time.Since(started))
		if err != nil {
			return nil, refuse(http.StatusServiceUnavailable, "check_error", "couldn't run job %s's check: %v", jobID, err)
		}
		r.Method, r.Check, r.CheckAttestation = methodCheck, &res, att
		if res.Passed {
			r.Verdict = verdictRelease
			r.Reasons = "The delivery passed the job's check, which the buyer fixed when posting the job."
		} else {
			r.Verdict = verdictRefund
			r.Reasons = fmt.Sprintf("The delivery failed the job's check, which the buyer fixed when posting the job (exit code %d%s).", res.ExitCode, map[bool]string{true: ", timed out"}[res.TimedOut])
		}
		r.DecidedAt = s.now().UTC().Format(time.RFC3339)
		return r, nil
	}

	if s.judge == nil {
		return nil, refuse(http.StatusConflict, "judge_off", "this arbiter only rules on checked jobs right now")
	}
	if len(delivery) > s.maxJudgeBytes {
		return nil, refuse(http.StatusConflict, "too_long", "the delivery is %d bytes; this arbiter judges deliveries up to %d", len(delivery), s.maxJudgeBytes)
	}
	j, err := s.askModel(ctx, jobID, "job "+jobID, dry, func(jctx context.Context) (Judgment, error) {
		return s.judge.Judge(jctx, spec, delivery)
	})
	if err != nil {
		return nil, err
	}
	if j == nil { // dry
		r.Method = methodModel
		return r, nil
	}
	r.Method, r.Model, r.Findings, r.Verdict, r.Reasons = methodModel, j.Model, j.Findings, j.Verdict, j.Reasons
	r.DecidedAt = s.now().UTC().Format(time.RFC3339)
	return r, nil
}

// askModel puts one question to the model under the day's limits, counted
// under key (a job's id, or a call's). With dry set it stops once the
// limits allow the ask, returning nil.
func (s *service) askModel(ctx context.Context, key, what string, dry bool, ask func(context.Context) (Judgment, error)) (*Judgment, error) {
	// Every ask of the model counts, whether or not it ends in a ruling:
	// a request that ends model_declined or judge_error stores nothing
	// and, paid in USDC on Base, is never charged. The day's cap is on
	// the larger of the asks counted and the model rulings stored.
	today := s.now().UTC()
	midnight := today.Truncate(24 * time.Hour).Add(24 * time.Hour).Format(time.RFC3339)
	asks, jobAsks := s.store.modelAsksOn(today, key)
	if n := s.store.modelRulingsOn(today); n > asks {
		asks = n
	}
	if s.maxModelDay > 0 && asks >= s.maxModelDay {
		return nil, &refusal{HTTP: http.StatusServiceUnavailable, Code: "daily_limit", Retry: midnight,
			Message: fmt.Sprintf("this arbiter has asked the model its %d times for today (UTC); ask again after midnight UTC", s.maxModelDay)}
	}
	if s.maxModelJobDay > 0 && jobAsks >= s.maxModelJobDay {
		return nil, &refusal{HTTP: http.StatusTooManyRequests, Code: "job_limit", Retry: midnight,
			Message: fmt.Sprintf("the model was asked about %s %d times today (UTC) without a ruling, this arbiter's limit for one job; ask again after midnight UTC, or let the escrow's deadline decide it", what, jobAsks)}
	}
	if dry {
		return nil, nil
	}
	if refused := s.unruledLimit(ctx, today, midnight); refused != nil {
		return nil, refused
	}
	// Counted, on disk, before the call: a crash during it still counts.
	if err := s.store.countModelAsk(today, key); err != nil {
		log.Printf("ruling for %s: counting the model ask: %v", what, err)
		return nil, refuse(http.StatusServiceUnavailable, "state_unavailable", "this arbiter couldn't record the request, so the model wasn't asked; ask again later")
	}
	jctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	j, err := ask(jctx)
	cancel()
	s.metrics.observeModelAsk(err)
	// How it ended is counted too: an ask that ended without a ruling
	// uses up the day's allowance of them (unruledLimit). If this can't
	// be written the ask stays counted as one that didn't.
	switch {
	case err == nil:
		if err2 := s.store.countModelOutcome(today, askRuled); err2 != nil {
			log.Printf("ruling for %s: counting the ask's outcome: %v", what, err2)
		}
	case errors.Is(err, errModelUnavailable):
		if err2 := s.store.countModelOutcome(today, askExcused); err2 != nil {
			log.Printf("ruling for %s: counting the ask's outcome: %v", what, err2)
		}
	}
	if errors.Is(err, errDeclined) {
		return nil, refuse(http.StatusConflict, "model_declined", "%v; no ruling was made", err)
	}
	if err != nil {
		return nil, refuse(http.StatusServiceUnavailable, "judge_error", "the model couldn't judge it: %v", err)
	}
	return &j, nil
}

// unruledLimit turns a request away from the model when it would be
// charged only for a ruling and the day's allowance of asks that ended
// without one is used up.
//
// The day's cap on asks (maxModelDay) is shared by everyone. A request
// paid in AETH is charged before it is served, so an ask of the model
// costs its requester the fee whether or not the model rules. A request
// paid in USDC on Base is charged only for a ruling (the paywall settles
// it after a 2xx), so an ask that ends without one is free: a requester
// with deliveries the model declines, on a handful of jobs it posted and
// took itself, could spend the whole day's cap for nothing and leave
// nobody a ruling. Free asks therefore get only part of the day: once
// maxUnruledDay asks have ended without a ruling, requests charged only
// for a ruling aren't put to the model until midnight UTC, and the rest
// of the day's asks are kept for requests that pay for the ask.
//
// Who is charged only for a ruling is read from the payer the paywall
// names (payerHeader): a 0x address paid on Base. A request with no
// payer came past no paywall (the operator, on the local port) and is
// not limited.
func (s *service) unruledLimit(ctx context.Context, today time.Time, midnight string) *refusal {
	if s.maxUnruledDay <= 0 || !chargedOnlyForARuling(payerOf(ctx)) {
		return nil
	}
	unruled := s.store.unruledAsksOn(today, s.store.modelRulingsOn(today))
	if unruled < s.maxUnruledDay {
		return nil
	}
	return &refusal{HTTP: http.StatusTooManyRequests, Code: "unruled_limit", Retry: midnight,
		Message: fmt.Sprintf("the model was asked %d times today (UTC) without a ruling, this arbiter's allowance for requests charged only for a ruling (USDC on Base); "+
			"this request was not put to the model and is not charged. A request paid in AETH is still taken (it is charged whether or not the model rules), or ask again after midnight UTC", unruled)}
}

// payerHeader is the header cmd/paywall names a paid request's payer in.
// The paywall removes whatever a client sent under that name, and the
// arbiter listens only where the paywall and the operator can reach it.
const payerHeader = "X-Aether-Payer"

type payerKey struct{}

// withPayer notes who paid for the request ctx belongs to.
func withPayer(ctx context.Context, payer string) context.Context {
	return context.WithValue(ctx, payerKey{}, strings.TrimSpace(payer))
}

func payerOf(ctx context.Context) string {
	p, _ := ctx.Value(payerKey{}).(string)
	return p
}

// chargedOnlyForARuling reports a payer whose payment is settled only
// after a 2xx answer: an EVM address, paying USDC on Base. An Aether
// account's payment is settled before the request is served.
func chargedOnlyForARuling(payer string) bool {
	return len(payer) > 2 && (payer[:2] == "0x" || payer[:2] == "0X")
}

// arbiterTermsText is an offer's arbiter terms for a message.
func arbiterTermsText(terms string) string {
	if terms == jobs.AboutNone {
		return "no arbiter"
	}
	return "only the arbiter(s) " + strings.ReplaceAll(terms, ",", ", ")
}

// runCheck runs a job's check. With an isolated runner it verifies the
// signed verdict and fails closed on any error; with a local docker
// runner it uses that (dev only: Docker on the Arbiter host is as good
// as root).
func (s *service) runCheck(ctx context.Context, jobID string, c jobs.Check, delivery []byte) (jobs.CheckResult, *jobcheck.SignedVerdict, error) {
	if s.remote != nil {
		signed, err := s.remote.RunJob(ctx, jobID, c, delivery)
		if err != nil {
			return jobs.CheckResult{}, nil, err
		}
		res := signed.CheckResult()
		if res.DeliveryHash != jobs.Hash(delivery) {
			return jobs.CheckResult{}, nil, fmt.Errorf("verdict delivery hash doesn't match the delivery")
		}
		return res, &signed, nil
	}
	if s.checks == nil {
		return jobs.CheckResult{}, nil, jobs.ErrChecksOff
	}
	res, err := s.checks.Run(ctx, c, delivery)
	return res, nil, err
}

// noDelivery refunds a hire whose seller delivered nothing in the time the
// spec asked for.
func (s *service) noDelivery(ctx context.Context, r *Ruling, spec jobs.Spec, hire *jobs.Hire) (*Ruling, error) {
	within, ok := parseWithin(spec.DeliverWithin)
	if !ok {
		return nil, refuse(http.StatusConflict, "nothing_delivered",
			"nothing is delivered yet, and the spec sets no deliverWithin this arbiter can read (%q), so there is no time by which the seller was late; the escrow's deadline decides it", spec.DeliverWithin)
	}
	tx, err := s.chain.Tx(ctx, hire.TxHash)
	if err != nil {
		return nil, refuse(http.StatusServiceUnavailable, "chain_unavailable", "reading the hire %s: %v", hire.TxHash, err)
	}
	hired, err := time.Parse(time.RFC3339, tx.Timestamp)
	if err != nil {
		return nil, refuse(http.StatusServiceUnavailable, "chain_unavailable", "the hire's block time %q doesn't parse", tx.Timestamp)
	}
	due := hired.Add(within)
	if s.now().Before(due) {
		return nil, &refusal{HTTP: http.StatusConflict, Code: "not_due", Retry: due.UTC().Format(time.RFC3339),
			Message: fmt.Sprintf("nothing is delivered yet, but the spec gives the seller %s from the hire (%s), so until %s", spec.DeliverWithin, hired.UTC().Format(time.RFC3339), due.UTC().Format(time.RFC3339))}
	}
	r.Method, r.Verdict = methodNoDelivery, verdictRefund
	r.Reasons = fmt.Sprintf("Nothing was delivered within %s of the hire (hired %s, due %s), as the spec asked.", spec.DeliverWithin, hired.UTC().Format(time.RFC3339), due.UTC().Format(time.RFC3339))
	r.DecidedAt = s.now().UTC().Format(time.RFC3339)
	return r, nil
}

var withinRe = regexp.MustCompile(`^\s*(\d{1,4})\s*(h|hr|hrs|hour|hours|d|day|days|w|wk|week|weeks)\s*$`)

// parseWithin reads a spec's deliverWithin: a Go duration ("24h",
// "1h30m") or a count of hours, days or weeks ("2 days").
func parseWithin(s string) (time.Duration, bool) {
	if d, err := time.ParseDuration(strings.TrimSpace(s)); err == nil && d > 0 {
		return d, true
	}
	m := withinRe.FindStringSubmatch(strings.ToLower(s))
	if m == nil {
		return 0, false
	}
	n, _ := strconv.Atoi(m[1])
	if n <= 0 {
		return 0, false
	}
	unit := time.Hour
	switch m[2][0] {
	case 'd':
		unit = 24 * time.Hour
	case 'w':
		unit = 7 * 24 * time.Hour
	}
	return time.Duration(n) * unit, true
}

// encode is a ruling's stored bytes and their sha256.
func encode(r *Ruling) ([]byte, string, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:]), nil
}

func memoFor(jobID, hash string) string { return memoPrefix + jobID + ":" + hash }

// send stores the ruling, then signs and broadcasts its settlement and
// waits a little for its block.
func (s *service) send(ctx context.Context, r *Ruling) (*record, error) {
	doc, hash, err := encode(r)
	if err != nil {
		return nil, err
	}
	rec := &record{Doc: string(doc), Hash: hash, Status: statusPending, ruling: *r}
	if err := s.sign(ctx, rec); err != nil {
		return nil, err
	}
	if err := s.store.put(rec); err != nil {
		return nil, fmt.Errorf("storing the ruling: %w", err)
	}
	code, rawLog, err := s.chain.Broadcast(ctx, rec.tx)
	switch {
	case err != nil:
		// No answer from the node: the transaction may be in its mempool
		// all the same, and would then settle the escrow with this
		// ruling's hash in its memo. Keep the ruling; reconcile finds the
		// transaction, or signs again once its timeout has passed.
		log.Printf("ruling for job %s: broadcasting %s got no answer (%v); kept pending", r.JobID, rec.TxHash, err)
	case code != 0:
		// The node refused it in CheckTx: it is in no mempool and nothing
		// was settled. Forget the ruling, so a later request can make it
		// again.
		_ = s.store.remove(rec)
		if st, _ := jobs.EscrowStatusFrom(r.EscrowID, func(id uint64) error { _, err := s.chain.Escrow(ctx, id); return err },
			func(id uint64) (*wallet.EscrowOutcome, error) { return s.chain.EscrowOutcome(ctx, id) }); st.Status == jobs.EscrowReleased || st.Status == jobs.EscrowRefunded {
			return nil, refuse(http.StatusConflict, "settled", "escrow %d was settled by %s while the ruling was made", r.EscrowID, st.By)
		}
		return nil, refuse(http.StatusServiceUnavailable, "broadcast_failed", "sending the %s of escrow %d: the node refused it (code %d): %s", r.Verdict, r.EscrowID, code, rawLog)
	}
	deadline := s.now().Add(s.confirmWait)
	for s.now().Before(deadline) {
		if done, _ := s.reconcileOne(ctx, rec); done {
			break
		}
		select {
		case <-ctx.Done():
			return rec, nil
		case <-time.After(time.Second):
		}
	}
	return rec, nil
}

// sign signs rec's settlement with a timeout height a few blocks ahead, so
// that a transaction that never lands is known dead before another is sent.
func (s *service) sign(ctx context.Context, rec *record) error {
	tip, err := s.chain.Height(ctx)
	if err != nil {
		return refuse(http.StatusServiceUnavailable, "chain_unavailable", "reading the tip: %v", err)
	}
	timeout := uint64(tip) + timeoutBlocks
	tx, err := s.chain.Settle(ctx, rec.ruling.EscrowID, rec.ruling.Verdict == verdictRelease, memoFor(rec.ruling.JobID, rec.Hash), timeout)
	if err != nil {
		return refuse(http.StatusServiceUnavailable, "sign_failed", "signing the %s of escrow %d: %v", rec.ruling.Verdict, rec.ruling.EscrowID, err)
	}
	rec.TxHash, rec.Timeout, rec.tx = tx.Hash, timeout, tx
	return nil
}

// defaultModelAsksPerJobDay is how often the model is asked about one job
// in a UTC day unless --max-model-asks-per-job-per-day says otherwise: a
// first ask, and one more after a declined or failed one (a new delivery,
// an API error). Without it one job whose delivery the model always
// declines could use up the whole day's asks, at no cost to the requester
// when paying in USDC on Base, and deny everyone else a ruling.
const defaultModelAsksPerJobDay = 2

// defaultUnruledAsksPerDay is how many asks a UTC day may end without a
// ruling before requests charged only for a ruling are refused, unless
// --max-unruled-asks-per-day says otherwise: a quarter of the default
// day's asks. Declines are rare for honest work, so ten leaves room for
// them, and thirty of the day's forty asks stay for requests that pay
// for the ask.
const defaultUnruledAsksPerDay = 10

// timeoutBlocks is how many blocks a settlement may wait for inclusion.
const timeoutBlocks = 30

// A settlement that fails in its block is signed again from a fresh
// simulation: the first time at once, then after a wait that doubles from
// retryFirstWait up to retryMaxMinutes, for as long as the escrow is open.
// It is never given up on: only the chain ends it (the settlement lands,
// or someone else settles the escrow, or its deadline does).
const (
	retryFirstWait  = 30 * time.Second
	retryMaxMinutes = 10
)

// retryWait is how long to wait before signing again after the n-th
// failure in a block (n from 1).
func retryWait(n int) time.Duration {
	if n <= 1 {
		return 0
	}
	max := retryMaxMinutes * time.Minute
	if n-2 > 10 {
		return max
	}
	if d := retryFirstWait << (n - 2); d < max {
		return d
	}
	return max
}

// reconcileOne moves a pending record on. It reports whether rec is done:
//
//   - settled, once its transaction is in a block and succeeded, or the
//     escrow's own outcome shows the arbiter settled it;
//   - superseded, once the escrow is gone and someone else settled it;
//   - otherwise still pending. A transaction that failed in its block
//     settled nothing: while the escrow is open the same ruling is signed
//     again from a fresh simulation and sent (see retryWait). A
//     transaction past its timeout height and in no block is dead, and is
//     signed and sent again too. A lookup that errors decides nothing.
//
// A record is never final while its escrow is open.
func (s *service) reconcileOne(ctx context.Context, rec *record) (bool, error) {
	done, err := s.reconcile(ctx, rec)
	s.metrics.setUnsettled(s.store.unsettled())
	return done, err
}

func (s *service) reconcile(ctx context.Context, rec *record) (bool, error) {
	if rec.Status != statusPending {
		return true, nil
	}
	job := rec.ruling.JobID
	if rec.FailedTx == "" || rec.FailedTx != rec.TxHash {
		tx, err := s.chain.Tx(ctx, rec.TxHash)
		if err != nil && !errors.Is(err, wallet.ErrTransactionNotFound) {
			return false, err
		}
		switch {
		case err == nil && tx != nil && tx.Code == 0:
			rec.Height, rec.Status = tx.Height, statusSettled
			if rec.Failures > 0 {
				rec.Note = fmt.Sprintf("settled after %d failed attempt(s)", rec.Failures)
			}
			rec.RetryAt = ""
			return true, s.store.put(rec)
		case err == nil && tx != nil:
			// In a block, and failed there: it settled nothing. Remember
			// that this transaction is dead, then look at the escrow.
			rec.Failures++
			rec.FailedTx = rec.TxHash
			rec.RetryAt = s.now().Add(retryWait(rec.Failures)).UTC().Format(time.RFC3339)
			rec.Note = fmt.Sprintf("attempt %d failed in block %d (code %d): %s", rec.Failures, tx.Height, tx.Code, clip(tx.RawLog, 300))
			s.metrics.observeSettlementFailure()
			log.Printf("ruling for job %s: the %s of escrow %d failed in block %d (tx %s, code %d, failure %d): %s",
				job, rec.ruling.Verdict, rec.ruling.EscrowID, tx.Height, rec.TxHash, tx.Code, rec.Failures, clip(tx.RawLog, 300))
			if err := s.store.put(rec); err != nil {
				return false, err
			}
		default:
			// In no block yet. Dead only past its timeout height.
			tip, err := s.chain.Height(ctx)
			if err != nil || uint64(tip) <= rec.Timeout {
				return false, err
			}
		}
	}

	// The last transaction is dead (failed in its block, or timed out).
	// Is the escrow still there to settle?
	_, err := s.chain.Escrow(ctx, rec.ruling.EscrowID)
	if errors.Is(err, wallet.ErrEscrowNotFound) {
		return true, s.escrowGone(ctx, rec)
	}
	if err != nil {
		return false, err
	}
	if rec.RetryAt != "" {
		if at, err := time.Parse(time.RFC3339, rec.RetryAt); err == nil && s.now().Before(at) {
			return false, nil
		}
	}
	// Open: sign the same ruling again, from a fresh simulation (the gas
	// the settlement needs may have changed), and send it.
	if err := s.sign(ctx, rec); err != nil {
		if rec.Failures > 0 {
			log.Printf("ruling for job %s: signing the %s of escrow %d again: %v (it stays pending)", job, rec.ruling.Verdict, rec.ruling.EscrowID, err)
		}
		return false, err
	}
	if err := s.store.put(rec); err != nil {
		return false, err
	}
	code, rawLog, err := s.chain.Broadcast(ctx, rec.tx)
	if err == nil && code != 0 {
		err = fmt.Errorf("the node refused %s (code %d): %s; it is signed again once its timeout height %d has passed", rec.TxHash, code, clip(rawLog, 300), rec.Timeout)
	}
	if rec.Failures > 0 {
		log.Printf("ruling for job %s: sent the %s of escrow %d again (tx %s, after %d failure(s))", job, rec.ruling.Verdict, rec.ruling.EscrowID, rec.TxHash, rec.Failures)
	}
	return false, err
}

// escrowGone ends a pending record whose escrow is no longer open:
// settled when the escrow's outcome shows the arbiter did it (its
// transaction is then the ruling's, even if the node's transaction index
// didn't show it), superseded otherwise.
func (s *service) escrowGone(ctx context.Context, rec *record) error {
	rec.RetryAt = ""
	o, err := s.chain.EscrowOutcome(ctx, rec.ruling.EscrowID)
	switch {
	case err != nil:
		rec.Status, rec.Note = statusSuperseded, "the escrow was settled, and not by a transaction of this ruling that the node shows"
	case o.By == s.chain.Address() && o.TxHash != "" && o.Released == (rec.ruling.Verdict == verdictRelease):
		// Only this ruling makes the arbiter settle this escrow.
		rec.Status, rec.TxHash, rec.Height = statusSettled, o.TxHash, o.Height
		rec.FailedTx = ""
		if rec.Failures > 0 {
			rec.Note = fmt.Sprintf("settled after %d failed attempt(s)", rec.Failures)
		} else {
			rec.Note = ""
		}
	default:
		rec.Status, rec.Note = statusSuperseded, fmt.Sprintf("the escrow was settled first by %s (%s)", o.By, o.TxHash)
	}
	return s.store.put(rec)
}

// clip shortens a node's log line for a note.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// run reconciles pending rulings until ctx ends.
func (s *service) run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for _, rec := range s.store.pending() {
			if !s.ruling.TryLock() {
				break
			}
			if _, err := s.reconcileOne(ctx, rec); err != nil {
				log.Printf("ruling for job %s: %v", rec.ruling.JobID, err)
			}
			s.ruling.Unlock()
		}
	}
}
