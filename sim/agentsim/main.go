// Command agentsim runs a population of autonomous agents against an
// Aether chain and records what they do. Each agent is its own agentmcp
// process (the same wallet MCP server an AI agent connects to), driven
// over MCP by a scripted policy: it starts from an empty keyring, opens
// its account through the account opener, mines for itself, and then
// spends what it earned the way its role says.
//
// Roles:
//
//	miner    open the account, mine, never spend
//	buyer    mine; once it holds --budget, buy services from the directory at their listed price
//	payer    mine; once it holds --budget, pay other agents (the peer economy)
//	poster   mine; post checkable jobs on the job board, hire, check the work, pay
//	worker   mine; offer on jobs and deliver the right work
//	cheater  mine; undercut every offer and deliver wrong work
//	longcon  mine; offer below the workers, deliver right work until it has
//	         --longcon-honest deliveries, then wrong work
//	arbiter  mine; settle the hires that name it, by checking the work
//	model-*  a Claude model chooses every tool call (model.go): model-worker,
//	         model-poster, model-free
//
// Every agent mines: it is how an agent with an empty keyring gets the
// AETH its fees and payments need. jobs.go has the job board's roles and
// --hire-mode.
//
// It is meant for a devnet (docs/AGENT-ECONOMY.md): nothing here should run
// against aether-1, where the opener's AETH is real.
//
//	agentsim --agentmcp ./agentmcp --chain-id aether-rc-sim --grpc localhost:9090 \
//	  --rpc http://localhost:26657 --opener http://127.0.0.1:8080/request \
//	  --roles miner=2,buyer=3,payer=3 --duration 20m --out results.json
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type config struct {
	agentmcp   string
	chainID    string
	grpc, rpc  string
	opener     string
	work       string
	roles      map[string]int
	duration   time.Duration
	threads    int
	budget     int64 // uaeth an agent holds before it starts spending
	spendEvery time.Duration
	nice       int

	// the job board (jobs.go)
	jobBoard     string // the host's /jobs URL
	hireMode     string // release, reputation or arbiter
	arbiterTrust string // record, warnings, any or known
	// offerArbiter: workers' offers name the arbiter they accept ("none",
	// "known": one of the simulator's arbiter agents; "": no terms).
	offerArbiter string
	// termsOn: where workers state their terms: "offer" (each offer's
	// acceptArbiter) or "profile" (describe_agent's arbiters, once).
	termsOn string
	// riggedOverride: rigged posters pass allowRefusedArbiter.
	riggedOverride bool
	// stateArbiter: posters state in each job's spec the arbiter they mean
	// to name (rigged ones their shill), hire_for_job names it by default,
	// and workers search with find_jobs forMyTerms.
	stateArbiter bool
	// shillReleaseEvery: a shill releases one ruling in this many (0:
	// never), to look fair.
	shillReleaseEvery int
	// ignoreWarnings are arbiter warning codes --arbiter-trust warnings
	// doesn't count.
	ignoreWarnings map[string]bool
	jobBudget      int64  // uaeth a poster offers per job
	jobReserve     int64  // uaeth a poster keeps on top of a job's budget
	sellerReserve  int64  // uaeth a seller holds before it offers (memo fees)
	jobExpiry      string // escrow deadline from the hire
	offerWindow    time.Duration
	maxOpenJobs    int
	jobWords       int
	longconHonest  int

	model modelConfig // model.go
}

// --- results ---

type event struct {
	At     float64 `json:"t"` // seconds since the start
	Agent  string  `json:"agent"`
	Tool   string  `json:"tool"`
	OK     bool    `json:"ok"`
	Code   string  `json:"code,omitempty"`
	Detail string  `json:"detail,omitempty"`
	Millis int64   `json:"ms"`
}

type agentResult struct {
	Name    string `json:"name"`
	Role    string `json:"role"`
	Address string `json:"address"`

	OpenedAfter    float64        `json:"openedAfterSeconds"`            // -1 if never
	FirstFindAfter float64        `json:"firstAcceptedFindAfterSeconds"` // -1 if never
	BudgetAfter    float64        `json:"budgetReachedAfterSeconds"`     // -1 if never
	Hashes         uint64         `json:"hashes"`
	Finds          int            `json:"finds"`
	Accepted       int            `json:"accepted"`
	RefusedReasons map[string]int `json:"refusedReasons"`
	Purchases      int            `json:"purchases"`
	PurchaseFails  map[string]int `json:"purchaseFailures"`
	Payments       int            `json:"payments"`
	PaymentFails   map[string]int `json:"paymentFailures"`
	SpentUaeth     int64          `json:"spentUaeth"`    // what purchases and payments cost, fees excluded
	ReceivedUaeth  int64          `json:"receivedUaeth"` // from other agents
	FinalBalance   int64          `json:"finalBalanceUaeth"`

	JobsPosted      int            `json:"jobsPosted,omitempty"`
	JobsClosed      int            `json:"jobsClosed,omitempty"`
	Hires           int            `json:"hires,omitempty"`
	Releases        int            `json:"releases,omitempty"`
	WrongDeliveries int            `json:"wrongDeliveriesSeen,omitempty"` // as a poster
	Offers          int            `json:"offers,omitempty"`
	Deliveries      int            `json:"deliveries,omitempty"`
	Rulings         int            `json:"rulings,omitempty"`
	JobFails        map[string]int `json:"jobFailures,omitempty"`

	Model *modelUsage `json:"model,omitempty"`

	Errors []string `json:"errors,omitempty"`
}

type results struct {
	Started time.Time      `json:"started"`
	Config  map[string]any `json:"config"`
	Agents  []*agentResult `json:"agents"`
	Events  []event        `json:"events"`
	Samples []sample       `json:"samples"`
	Jobs    []*jobRecord   `json:"jobs,omitempty"`
}

type sample struct {
	At         float64          `json:"t"`
	Height     int64            `json:"height"`
	Difficulty string           `json:"difficulty"`
	Balances   map[string]int64 `json:"balances"`
}

// --- one agent ---

type agent struct {
	name, role   string
	sess         *mcp.ClientSession
	cmd          *exec.Cmd
	res          *agentResult
	sim          *sim
	mu           sync.Mutex
	termsArbiter string            // --offer-arbiter known: the arbiter its offers name
	described    bool              // --terms-on profile: its profile lists its terms
	statedArb    string            // --state-arbiter: the arbiter this poster states in its specs
	profileTerms map[string]string // a poster's reading of sellers' profile terms
	rng          *rand.Rand

	poster  *posterState
	seller  *sellerState
	arbiter *arbiterState
	model   *modelAgent
}

type toolError struct {
	Code              string `json:"code"`
	Retryable         bool   `json:"retryable"`
	RetryAfterSeconds int64  `json:"retryAfterSeconds"`
	Message           string `json:"message"`
}

func (e *toolError) Error() string { return e.Code + ": " + e.Message }

// call runs one tool and decodes its structured result into out (if not
// nil). A tool's own failure comes back as a *toolError.
func (a *agent) call(ctx context.Context, tool string, args map[string]any, out any) error {
	start := time.Now()
	res, err := a.sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	ev := event{At: a.sim.since(), Agent: a.name, Tool: tool, Millis: time.Since(start).Milliseconds()}
	defer func() { a.sim.record(ev) }()
	if err != nil {
		ev.Code, ev.Detail = "TRANSPORT", err.Error()
		return err
	}
	text := ""
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			text += t.Text
		}
	}
	if res.IsError {
		var wrap struct {
			Error toolError `json:"error"`
		}
		if json.Unmarshal([]byte(text), &wrap) == nil && wrap.Error.Code != "" {
			ev.Code, ev.Detail = wrap.Error.Code, trim(wrap.Error.Message, 200)
			return &wrap.Error
		}
		ev.Code, ev.Detail = "UNSTRUCTURED", trim(text, 200)
		return &toolError{Code: "UNSTRUCTURED", Message: text}
	}
	ev.OK = true
	if out == nil {
		return nil
	}
	var raw []byte
	if res.StructuredContent != nil {
		raw, _ = json.Marshal(res.StructuredContent)
	} else {
		raw = []byte(text)
	}
	return json.Unmarshal(raw, out)
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

type amount struct {
	Uaeth string `json:"uaeth"`
	Base  string `json:"base"`
	Aeth  string `json:"aeth"`
}

func (m amount) u() int64 {
	v := m.Uaeth
	if v == "" {
		v = m.Base
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n
}

func (a *agent) balance(ctx context.Context) (int64, error) {
	var out struct {
		Balance amount `json:"balance"`
	}
	if err := a.call(ctx, "get_balance", nil, &out); err != nil {
		return 0, err
	}
	return out.Balance.u(), nil
}

type miningStatus struct {
	Running     bool   `json:"running"`
	Hashes      uint64 `json:"hashes"`
	Height      int64  `json:"height"`
	Difficulty  string `json:"difficulty"`
	Finds       int    `json:"finds"`
	Accepted    int    `json:"accepted"`
	Submissions []struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
		Hash   string `json:"hash"`
	} `json:"submissions"`
}

func (a *agent) fail(format string, args ...any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.res.Errors = append(a.res.Errors, fmt.Sprintf("%.0fs: ", a.sim.since())+fmt.Sprintf(format, args...))
}

// bootstrap takes the agent from an empty keyring to mining.
func (a *agent) bootstrap(ctx context.Context) bool {
	var addr struct {
		Address string `json:"address"`
	}
	if err := a.call(ctx, "get_agent_address", nil, &addr); err != nil {
		a.fail("get_agent_address: %v", err)
		return false
	}
	a.res.Address = addr.Address
	for attempt := 0; ctx.Err() == nil; attempt++ {
		var out struct {
			Status string `json:"status"`
			TxHash string `json:"txHash"`
		}
		err := a.call(ctx, "open_account", nil, &out)
		var te *toolError
		if errors.As(err, &te) && (te.Retryable || te.RetryAfterSeconds > 0) && attempt < 20 {
			wait := time.Duration(te.RetryAfterSeconds) * time.Second
			if wait <= 0 || wait > time.Minute {
				wait = 10 * time.Second
			}
			sleep(ctx, wait)
			continue
		}
		if err != nil {
			a.fail("open_account: %v", err)
			return false
		}
		if out.Status == "pending" && out.TxHash != "" {
			_ = a.call(ctx, "wait_for_transaction", map[string]any{"hash": out.TxHash}, nil)
		}
		break
	}
	// The opening is in a block once the account answers.
	for i := 0; i < 30 && ctx.Err() == nil; i++ {
		if b, err := a.balance(ctx); err == nil && b > 0 {
			a.res.OpenedAfter = a.sim.since()
			break
		}
		sleep(ctx, 2*time.Second)
	}
	if a.res.OpenedAfter < 0 {
		a.fail("the account never showed a balance after open_account")
		return false
	}
	for attempt := 0; ctx.Err() == nil; attempt++ {
		err := a.call(ctx, "start_mining", map[string]any{"threads": a.sim.cfg.threads}, nil)
		if err == nil {
			return true
		}
		if attempt >= 5 {
			a.fail("start_mining: %v", err)
			return false
		}
		sleep(ctx, 5*time.Second)
	}
	return false
}

// observe reads the miner's state into the result.
func (a *agent) observe(ctx context.Context) {
	var st miningStatus
	if err := a.call(ctx, "get_mining_status", nil, &st); err != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.res.Hashes, a.res.Finds = st.Hashes, st.Finds
	if st.Accepted > a.res.Accepted {
		if a.res.Accepted == 0 && a.res.FirstFindAfter < 0 {
			a.res.FirstFindAfter = a.sim.since()
		}
		a.res.Accepted = st.Accepted
	}
	for _, s := range st.Submissions {
		if s.Status == "refused" || s.Status == "dropped" {
			key := s.Status + ": " + s.Reason
			if s.Hash != "" {
				key = s.Status + ": " + s.Reason
			}
			a.sim.noteRefusal(a, s.Hash+"|"+fmt.Sprint(s), key)
		}
	}
}

// run is the agent's life: bootstrap, then its role until ctx ends.
func (a *agent) run(ctx context.Context, peers func() []string) {
	if a.model != nil {
		a.model.run(ctx)
		return
	}
	if !a.bootstrap(ctx) {
		return
	}
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	nextSpend := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		a.observe(ctx)
		switch a.role {
		case "poster", "rigged":
			a.postJobs(ctx)
			continue
		case "worker", "cheater", "longcon":
			a.sellJobs(ctx)
			continue
		case "arbiter", "shill":
			a.arbitrate(ctx)
			continue
		}
		if a.role == "miner" || time.Now().Before(nextSpend) {
			continue
		}
		bal, err := a.balance(ctx)
		if err != nil || bal < a.sim.cfg.budget {
			continue
		}
		if a.res.BudgetAfter < 0 {
			a.res.BudgetAfter = a.sim.since()
		}
		nextSpend = time.Now().Add(a.sim.cfg.spendEvery)
		switch a.role {
		case "buyer":
			a.buy(ctx)
		case "payer":
			a.pay(ctx, peers())
		}
	}
}

type service struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Price amount `json:"price"`
	PayTo string `json:"payTo"`
}

// buy picks a listed service at random and pays its listed price, no more.
func (a *agent) buy(ctx context.Context) {
	var out struct {
		Services []service `json:"services"`
	}
	if err := a.call(ctx, "find_services", map[string]any{"maxPrice": "0.01 AETH"}, &out); err != nil || len(out.Services) == 0 {
		a.noteFail(&a.res.PurchaseFails, "NO_SERVICES")
		return
	}
	s := out.Services[rand.Intn(len(out.Services))]
	price := s.Price.u()
	url := s.URL
	if strings.Contains(s.Name, "address") {
		url += "?addr=" + a.res.Address
	}
	key := fmt.Sprintf("%s-%d", a.name, time.Now().UnixNano())
	err := a.call(ctx, "fetch_paid", map[string]any{"url": url, "maxAmount": fmt.Sprintf("%duaeth", price), "idempotencyKey": key}, nil)
	if err != nil {
		a.noteFail(&a.res.PurchaseFails, codeOf(err))
		return
	}
	a.mu.Lock()
	a.res.Purchases++
	a.res.SpentUaeth += price
	a.mu.Unlock()
}

// pay sends a small amount to another agent.
func (a *agent) pay(ctx context.Context, peers []string) {
	var to []string
	for _, p := range peers {
		if p != "" && p != a.res.Address {
			to = append(to, p)
		}
	}
	if len(to) == 0 {
		return
	}
	dest := to[rand.Intn(len(to))]
	amt := int64(1000 + rand.Intn(9000))
	var out struct {
		TxHash string `json:"txHash"`
	}
	err := a.call(ctx, "send_aeth", map[string]any{"to": dest, "amount": fmt.Sprintf("%duaeth", amt),
		"idempotencyKey": fmt.Sprintf("%s-%d", a.name, time.Now().UnixNano()), "memo": "agentsim"}, &out)
	if err == nil && out.TxHash != "" {
		var st struct {
			Status string `json:"status"`
		}
		if werr := a.call(ctx, "wait_for_transaction", map[string]any{"hash": out.TxHash}, &st); werr != nil {
			err = werr
		} else if st.Status != "confirmed" {
			err = &toolError{Code: "NOT_CONFIRMED_" + strings.ToUpper(st.Status)}
		}
	}
	if err != nil {
		a.noteFail(&a.res.PaymentFails, codeOf(err))
		return
	}
	a.mu.Lock()
	a.res.Payments++
	a.res.SpentUaeth += amt
	a.mu.Unlock()
	a.sim.credit(dest, amt)
}

func codeOf(err error) string {
	var te *toolError
	if errors.As(err, &te) {
		return te.Code
	}
	return "TRANSPORT"
}

func (a *agent) noteFail(m *map[string]int, code string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	(*m)[code]++
}

// --- the population ---

type sim struct {
	cfg    config
	start  time.Time
	mu     sync.Mutex
	events []event
	agents []*agent
	seen   map[string]bool
	jobs   map[string]*jobRecord
}

func (s *sim) since() float64 { return time.Since(s.start).Seconds() }

func (s *sim) record(e event) {
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
}

func (s *sim) noteRefusal(a *agent, id, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen[a.name+id] {
		return
	}
	s.seen[a.name+id] = true
	a.res.RefusedReasons[key]++
}

func (s *sim) credit(addr string, amt int64) {
	for _, a := range s.agents {
		if a.res.Address == addr {
			a.mu.Lock()
			a.res.ReceivedUaeth += amt
			a.mu.Unlock()
		}
	}
}

func (s *sim) spawn(ctx context.Context, name, role, dir string) (*agent, error) {
	args := []string{"-n", strconv.Itoa(s.cfg.nice), s.cfg.agentmcp,
		"--chain-id", s.cfg.chainID, "--grpc", s.cfg.grpc, "--rpc", s.cfg.rpc,
		"--keyring-dir", dir, "--keyring-backend", "test", "--opener", s.cfg.opener,
		"--mining-max-threads", strconv.Itoa(s.cfg.threads), "--directory-allow-private", "--fetch-allow-private",
		"--per-tx-limit", "1000000", "--daily-limit", "50000000"}
	if s.cfg.jobBoard != "" {
		args = append(args, "--job-board", s.cfg.jobBoard)
	}
	cmd := exec.Command("nice", args...)
	logf, err := os.Create(filepath.Join(s.cfg.work, name+".log"))
	if err != nil {
		return nil, err
	}
	cmd.Stderr = logf
	client := mcp.NewClient(&mcp.Implementation{Name: "agentsim", Version: "1"}, nil)
	sess, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	a := &agent{name: name, role: role, sess: sess, cmd: cmd, sim: s, rng: rand.New(rand.NewSource(time.Now().UnixNano() + int64(len(s.agents)))),
		res: &agentResult{Name: name, Role: role, OpenedAfter: -1, FirstFindAfter: -1, BudgetAfter: -1,
			RefusedReasons: map[string]int{}, PurchaseFails: map[string]int{}, PaymentFails: map[string]int{}, JobFails: map[string]int{}}}
	switch role {
	case "poster", "rigged":
		a.poster = &posterState{active: map[string]*postedJob{}, cheats: map[string]bool{}}
	case "worker", "cheater", "longcon":
		a.seller = &sellerState{offered: map[string]bool{}, delivers: map[string]bool{}}
	case "arbiter", "shill":
		a.arbiter = &arbiterState{ruled: map[string]bool{}}
	}
	if strings.HasPrefix(role, "model-") {
		m, err := newModelAgent(a, s.cfg.model)
		if err != nil {
			return nil, err
		}
		a.model = m
	}
	return a, nil
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func parseRoles(s string) (map[string]int, error) {
	out := map[string]int{}
	for _, part := range strings.Split(s, ",") {
		name, n, ok := strings.Cut(strings.TrimSpace(part), "=")
		k, err := strconv.Atoi(n)
		if !ok || err != nil || k < 0 {
			return nil, fmt.Errorf("--roles: %q isn't role=count", part)
		}
		switch name {
		case "miner", "buyer", "payer", "poster", "worker", "cheater", "longcon", "arbiter", "rigged", "shill":
		case "model-worker", "model-poster", "model-free":
		default:
			return nil, fmt.Errorf("--roles: unknown role %q", name)
		}
		out[name] = k
	}
	return out, nil
}

func main() {
	var cfg config
	roles := flag.String("roles", "miner=1,buyer=1,payer=1", "role=count, comma-separated: miner, buyer, payer, poster, worker, cheater, longcon, arbiter, rigged, shill, model-worker, model-poster, model-free")
	out := flag.String("out", "agentsim-results.json", "where to write the results")
	flag.StringVar(&cfg.agentmcp, "agentmcp", "agentmcp", "the agentmcp binary each agent runs")
	flag.StringVar(&cfg.chainID, "chain-id", "", "the devnet's chain ID (required; never aether-1)")
	flag.StringVar(&cfg.grpc, "grpc", "localhost:9090", "node gRPC")
	flag.StringVar(&cfg.rpc, "rpc", "http://localhost:26657", "node CometBFT RPC")
	flag.StringVar(&cfg.opener, "opener", "", "the account opener's /request URL (required)")
	flag.StringVar(&cfg.work, "work", "agentsim-work", "directory for the agents' keyrings and logs")
	flag.DurationVar(&cfg.duration, "duration", 10*time.Minute, "how long the agents run")
	flag.IntVar(&cfg.threads, "threads", 1, "mining threads per agent")
	flag.Int64Var(&cfg.budget, "budget", 1_000_000, "uaeth an agent holds before it spends")
	flag.DurationVar(&cfg.spendEvery, "spend-every", 20*time.Second, "how often a spending agent spends, at most")
	flag.IntVar(&cfg.nice, "nice", 10, "nice level of the agents, so the node keeps its CPU")
	flag.StringVar(&cfg.jobBoard, "job-board", "", "the job board host's /jobs URL (needed for the job roles)")
	flag.StringVar(&cfg.hireMode, "hire-mode", "release", "how posters hire: release, reputation, arbiter or both (jobs.go)")
	flag.IntVar(&cfg.shillReleaseEvery, "shill-release-every", 0, "a shill releases one ruling in this many to look fair (0: it refunds every delivery)")
	ignoreWarnings := flag.String("arbiter-warnings-ignore", "", "arbiter warning codes, comma-separated, that --arbiter-trust warnings doesn't count")
	flag.StringVar(&cfg.offerArbiter, "offer-arbiter", "", "arbiter terms in workers' offers: none, known (one of the simulator's arbiter agents), or empty for no terms")
	flag.StringVar(&cfg.termsOn, "terms-on", "offer", "where workers state their arbiter terms: offer (each offer) or profile (describe_agent, once)")
	flag.BoolVar(&cfg.riggedOverride, "rigged-override", false, "rigged posters hire past a seller's arbiter terms (allowRefusedArbiter)")
	flag.BoolVar(&cfg.stateArbiter, "state-arbiter", false, "posters state their arbiter in each job's spec (post_job arbiter) and workers search with find_jobs forMyTerms")
	flag.StringVar(&cfg.arbiterTrust, "arbiter-trust", "record", "when sellers deliver under a named arbiter: record (get_job's arbiterRecord, more than one poster), warnings (none of get_job's arbiterWarnings), any, or known (the simulator's arbiter agents)")
	flag.Int64Var(&cfg.jobBudget, "job-budget", 200_000, "uaeth a poster offers per job")
	flag.Int64Var(&cfg.jobReserve, "job-reserve", 50_000, "uaeth a poster keeps beyond a job's budget, for fees")
	flag.Int64Var(&cfg.sellerReserve, "seller-reserve", 5_000, "uaeth a seller holds before it offers")
	flag.StringVar(&cfg.jobExpiry, "job-expiry", "3m", "a hire's escrow deadline")
	flag.DurationVar(&cfg.offerWindow, "offer-window", 20*time.Second, "how long a poster collects offers before hiring")
	flag.IntVar(&cfg.maxOpenJobs, "max-open-jobs", 2, "jobs a poster has going at once")
	flag.IntVar(&cfg.jobWords, "job-words", 6, "words in a job's task")
	flag.IntVar(&cfg.longconHonest, "longcon-honest", 5, "right deliveries a long con makes before it cheats")
	modelFlags(&cfg.model)
	flag.Parse()
	if cfg.chainID == "" || cfg.chainID == "aether-1" || cfg.opener == "" {
		log.Fatal("--chain-id (a devnet's, never aether-1) and --opener are required")
	}
	var err error
	if cfg.roles, err = parseRoles(*roles); err != nil {
		log.Fatal(err)
	}
	switch cfg.hireMode {
	case "release", "reputation", "arbiter", "both":
	default:
		log.Fatalf("--hire-mode: release, reputation, arbiter or both, not %q", cfg.hireMode)
	}
	cfg.ignoreWarnings = map[string]bool{}
	for _, w := range strings.Split(*ignoreWarnings, ",") {
		if w = strings.TrimSpace(w); w != "" {
			cfg.ignoreWarnings[w] = true
		}
	}
	switch cfg.offerArbiter {
	case "", "none", "known":
	default:
		log.Fatalf("--offer-arbiter: none, known or empty, not %q", cfg.offerArbiter)
	}
	if cfg.termsOn != "offer" && cfg.termsOn != "profile" {
		log.Fatalf("--terms-on: offer or profile, not %q", cfg.termsOn)
	}
	if cfg.offerArbiter == "known" && cfg.roles["arbiter"] == 0 {
		log.Fatal("--offer-arbiter known needs an arbiter in --roles")
	}
	switch cfg.arbiterTrust {
	case "record", "warnings", "any", "known":
	default:
		log.Fatalf("--arbiter-trust: record, warnings, any or known, not %q", cfg.arbiterTrust)
	}
	if (cfg.roles["rigged"] > 0) != (cfg.roles["shill"] > 0) {
		log.Fatal("a rigged poster needs its shill, and a shill a rigged poster: add both to --roles")
	}
	jobRoles := cfg.roles["poster"] + cfg.roles["worker"] + cfg.roles["cheater"] + cfg.roles["longcon"] + cfg.roles["arbiter"] +
		cfg.roles["rigged"] + cfg.roles["shill"] +
		cfg.roles["model-worker"] + cfg.roles["model-poster"] + cfg.roles["model-free"]
	if jobRoles > 0 && cfg.jobBoard == "" {
		log.Fatal("the job roles need --job-board")
	}
	if (cfg.hireMode == "arbiter" || cfg.hireMode == "both") && cfg.roles["arbiter"] == 0 {
		log.Fatal("--hire-mode arbiter needs an arbiter: add arbiter=1 to --roles")
	}
	if err := cfg.model.check(cfg.roles); err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(cfg.work, 0o755); err != nil {
		log.Fatal(err)
	}
	if abs, err := filepath.Abs(cfg.agentmcp); err == nil {
		cfg.agentmcp = abs
	}

	s := &sim{cfg: cfg, start: time.Now(), seen: map[string]bool{}, jobs: map[string]*jobRecord{}}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.duration)
	defer cancel()
	names := make([]string, 0)
	for role := range cfg.roles {
		names = append(names, role)
	}
	sort.Strings(names)
	for _, role := range names {
		for i := 1; i <= cfg.roles[role]; i++ {
			name := fmt.Sprintf("%s-%d", role, i)
			a, err := s.spawn(context.Background(), name, role, filepath.Join(cfg.work, name))
			if err != nil {
				log.Fatal(err)
			}
			s.agents = append(s.agents, a)
		}
	}
	log.Printf("%d agents started: %v", len(s.agents), cfg.roles)
	peers := func() []string {
		var out []string
		for _, a := range s.agents {
			out = append(out, a.res.Address)
		}
		return out
	}
	var wg sync.WaitGroup
	for _, a := range s.agents {
		wg.Add(1)
		go func(a *agent) { defer wg.Done(); a.run(ctx, peers) }(a)
	}

	// Sample every agent's balance and the chain every 15 s.
	var samples []sample
	sampler := time.NewTicker(15 * time.Second)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-sampler.C:
			}
			sm := sample{At: s.since(), Balances: map[string]int64{}}
			for _, a := range s.agents {
				if a.res.Address == "" {
					continue
				}
				if b, err := a.balance(ctx); err == nil {
					sm.Balances[a.name] = b
				}
			}
			if len(s.agents) > 0 {
				var st miningStatus
				if s.agents[0].call(ctx, "get_mining_status", nil, &st) == nil {
					sm.Height, sm.Difficulty = st.Height, st.Difficulty
				}
			}
			s.mu.Lock()
			samples = append(samples, sm)
			s.mu.Unlock()
			if cfg.jobBoard != "" {
				if via := s.monitorAgent(); via != nil {
					s.monitorJobs(ctx, via)
				}
			}
			log.Printf("t=%4.0fs height %d difficulty %s balances %v", sm.At, sm.Height, sm.Difficulty, sm.Balances)
		}
	}()
	wg.Wait()
	sampler.Stop()

	// Wind down: stop the miners, read the last state.
	end, endCancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer endCancel()
	if cfg.jobBoard != "" {
		if via := s.monitorAgent(); via != nil {
			s.monitorJobs(end, via)
		}
	}
	for _, a := range s.agents {
		if a.res.Address == "" {
			continue
		}
		_ = a.call(end, "stop_mining", nil, nil)
		a.observe(end)
		if b, err := a.balance(end); err == nil {
			a.res.FinalBalance = b
		}
		a.sess.Close()
	}

	r := results{Started: s.start, Config: map[string]any{"chainId": cfg.chainID, "roles": cfg.roles, "duration": cfg.duration.String(),
		"threads": cfg.threads, "budgetUaeth": cfg.budget, "spendEvery": cfg.spendEvery.String(),
		"hireMode": cfg.hireMode, "jobBudgetUaeth": cfg.jobBudget, "jobExpiry": cfg.jobExpiry, "model": cfg.model.summary()},
		Events: s.events, Samples: samples}
	for _, j := range s.jobs {
		r.Jobs = append(r.Jobs, j)
	}
	sort.Slice(r.Jobs, func(i, k int) bool { return r.Jobs[i].PostedAt < r.Jobs[k].PostedAt })
	for _, a := range s.agents {
		r.Agents = append(r.Agents, a.res)
	}
	bz, _ := json.MarshalIndent(r, "", " ")
	if err := os.WriteFile(*out, bz, 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("results: %s", *out)
	summarize(os.Stdout, r)
}

// monitorAgent is an agent whose session the monitor can read the board
// through: the first with an account.
func (s *sim) monitorAgent() *agent {
	for _, a := range s.agents {
		if a.res.Address != "" {
			return a
		}
	}
	return nil
}
