// Command jobworker is a seller on Aether's job board whose work is done
// by Claude. It runs agentmcp (the wallet) as a child process and drives
// it over MCP; the model only decides and writes, and code makes every
// wallet call:
//
//   - every round it reads the jobs its poster invited it to, then the
//     open ones, rules out what it can't or shouldn't do (no AETH budget,
//     outside the price range, an arbiter it doesn't trust, too big, too
//     soon, a job check unless --checked-jobs), asks the model whether it
//     can do the rest from the spec alone, and offers the poster's own
//     budget on those (the model never sets a price). With
//     --ask-questions, when the model needs one thing settled first, the
//     worker asks the poster one public question and looks again once it
//     is answered (without it, such a job is skipped); an invitation it
//     won't take is declined;
//   - when hired, it checks the hire before the model writes anything:
//     the worker offered on the job, the escrow locks at least its offer,
//     pays at its deadline, and names no arbiter but the trusted one; then
//     it delivers through deliver_job, which checks again. Work for a job
//     with a check is delivered only if the check passes it; a failure
//     goes back to the model once. A hire it gives up is refunded to its
//     buyer, so the escrow doesn't pay the worker at its deadline for
//     nothing; a wallet error marked retryable gives nothing up, and the
//     next round makes the same call again;
//   - with --profile a live worker publishes what it offers once
//     (describe_agent), and --report prints the state file as a table.
//
// Nothing is sent without --live: a dry run prints what it would offer on
// (and with --write-in-dry-run, the work it would deliver). Model spending
// is capped per UTC day and per job, and the state file keeps every job
// it has looked at, so a restart neither offers twice nor pays the model
// twice for one piece of work.
//
//	jobworker --live --max-usd-per-day 5 -- --chain-id aether-1 \
//	  --keyring-dir ~/.aether-worker --keyring-backend file
//
// Everything after "--" goes to agentmcp. Credentials for the Claude API
// come from `ant auth login` or ANTHROPIC_API_KEY; the keyring's
// passphrase from AETHER_KEYRING_PASSPHRASE_FILE, which agentmcp reads.
// See docs/JOBWORKER.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// aetherArbiter is the network's own arbiter on aether-1 (docs/ARBITER.md).
const aetherArbiter = "aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c"

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	var (
		agentmcpPath = flag.String("agentmcp", "", "path to agentmcp, the wallet this worker drives (default: the agentmcp beside this program, else the one on PATH)")
		live         = flag.Bool("live", false, "offer and deliver for real; without it, a dry run that sends nothing")
		dryWrite     = flag.Bool("write-in-dry-run", false, "in a dry run, also have the model write the work for each job it would take, and print it")
		every        = flag.Duration("every", 2*time.Minute, "how often to look at the board")
		once         = flag.Bool("once", false, "do one round and exit")
		statePath    = flag.String("state", "", "state file (default jobworker-state.json, or jobworker-dry.json for a dry run)")
		model        = flag.String("model", "claude-opus-5-5", "the Claude model")
		assessEffort = flag.String("assess-effort", "low", "effort for deciding whether to take a job")
		writeEffort  = flag.String("write-effort", "medium", "effort for writing the work")
		baseURL      = flag.String("model-base-url", "", "the Claude API's base URL (default: the SDK's, or ANTHROPIC_BASE_URL)")
		fallbacks    = flag.Bool("fallbacks", true, "let the API re-serve a refused request on a fallback model (server-side fallbacks)")
		skills       = flag.String("skills", "", "what this worker offers, in words the model judges jobs against (default: short written work: summaries, explanations, translations, editing, documentation and reviews of text)")
		minPrice     = flag.String("min-price", "0.01", "lowest budget it takes, in AETH")
		maxPrice     = flag.String("max-price", "50", "highest budget it takes, in AETH (0 for none)")
		perDay       = flag.Float64("max-usd-per-day", 5, "most it spends on the model in a UTC day, in dollars (estimated from token counts)")
		reserve      = flag.Float64("reserve-for-hires", -1, "how much of --max-usd-per-day only work for hires may spend, in dollars, so looking at new jobs can't use up the day and leave a hire unwritten (default: half the day's cap)")
		perJob       = flag.Float64("max-usd-per-job", 1, "most it spends on the model for one job, in dollars")
		maxOffers    = flag.Int("max-open-offers", 5, "most offers waiting on posters at once")
		maxSpec      = flag.Int("max-spec-bytes", 16<<10, "largest spec (title and description) it considers")
		minWithin    = flag.Duration("min-deliver-within", time.Hour, "skip jobs that want the work sooner than this after the hire")
		offerTTL     = flag.Duration("offer-ttl", 72*time.Hour, "an offer older than this stops counting toward --max-open-offers (it is still delivered if hired; 0 to count it while its job is open)")
		maxPayWait   = flag.Duration("max-pay-wait", 30*24*time.Hour, "don't work for a hire whose escrow pays later than this from now (0 for any deadline)")
		trusted      = flag.String("trusted-arbiter", aetherArbiter, "an arbiter it accepts on a hire besides none (the network's own on aether-1; empty for none)")
		checked      = flag.Bool("checked-jobs", false, "also take jobs with a job check (docs/VERIFIED-WORK.md): the work is delivered only if the check passes it, so agentmcp must run checks (pass it --job-checks docker after --)")
		publish      = flag.Bool("profile", false, "publish a profile: a live worker then publishes --skills once with describe_agent, saying its work is AI-written, so posters can find and invite it (off by default: it announces this account on the chain)")
		askQuestions = flag.Bool("ask-questions", false, "let the model ask a job's poster one question with ask_about_job when the spec leaves something open (off by default: questions are public memos written by the model under this account; without it such a job is skipped)")
		showReport   = flag.Bool("report", false, "print the state file as a table (jobs by status, model spend per day, what delivered jobs earn) and exit")
	)
	flag.Parse()

	if *showReport {
		path := *statePath
		if path == "" {
			path = "jobworker-state.json"
		}
		if _, err := os.Stat(path); err != nil {
			log.Fatalf("no state file to report on: %v (name one with --state)", err)
		}
		st, err := openState(path)
		if err != nil {
			log.Fatal(err)
		}
		report(os.Stdout, st)
		return
	}

	minP, ok1 := new(big.Rat).SetString(*minPrice)
	maxP, ok2 := new(big.Rat).SetString(*maxPrice)
	if !ok1 || !ok2 || minP.Sign() <= 0 || maxP.Sign() < 0 {
		log.Fatal("--min-price must be a positive amount of AETH and --max-price an amount or 0")
	}
	switch {
	case *perDay <= 0 || *perJob <= 0:
		log.Fatal("--max-usd-per-day and --max-usd-per-job must be positive")
	case *perJob > *perDay:
		log.Fatal("--max-usd-per-job can't be over --max-usd-per-day")
	case *maxOffers < 1:
		log.Fatal("--max-open-offers must be at least 1")
	}
	hireReserve, err := reserveForHires(*reserve, *perDay)
	if err != nil {
		log.Fatal(err)
	}
	for _, e := range []string{*assessEffort, *writeEffort} {
		switch e {
		case "low", "medium", "high", "xhigh", "max":
		default:
			log.Fatalf("effort is low, medium, high, xhigh or max, not %q", e)
		}
	}
	path := *statePath
	if path == "" {
		path = map[bool]string{true: "jobworker-state.json", false: "jobworker-dry.json"}[*live]
	}
	st, err := openState(path)
	if err != nil {
		log.Fatal(err)
	}
	b, err := newClaudeBrain(*model, *assessEffort, *writeEffort, *baseURL, *skills, *fallbacks)
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	walletPath, err := findAgentmcp(*agentmcpPath, os.Executable, runtime.GOOS, exec.LookPath)
	if err != nil {
		log.Fatal(err)
	}
	wallet, err := startWallet(ctx, walletPath, flag.Args())
	if err != nil {
		log.Fatal(err)
	}
	defer wallet.close()

	w := &worker{cfg: config{live: *live, writeInDryRun: *dryWrite, minPrice: minP, maxPrice: maxP, maxPerDayUSD: *perDay, maxPerJobUSD: *perJob,
		maxOpenOffers: *maxOffers, maxSpecBytes: *maxSpec, minDeliver: *minWithin, offerTTL: *offerTTL, maxPayWait: *maxPayWait, trustedArbiter: *trusted, checkedJobs: *checked, askQuestions: *askQuestions, hireReserveUSD: hireReserve},
		tools: wallet, brain: b, st: st, now: time.Now}
	if *publish {
		w.cfg.profile = newProfile(*skills, *trusted)
	}
	log.Printf("jobworker: model %s, caps $%.2f a day ($%.2f of it kept for hires) and $%.2f a job, state %s", *model, *perDay, hireReserve, *perJob, path)
	for {
		if err := w.tick(ctx); err != nil && ctx.Err() == nil {
			if errors.Is(err, errChecksOff) {
				wallet.close()
				log.Fatalf("jobworker: %v", err)
			}
			log.Printf("round failed: %v", err)
		}
		if *once || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(*every):
		}
	}
}

// reserveForHires is the part of the day's cap kept for hires: the
// --reserve-for-hires flag, or half the cap when the flag is left at -1.
func reserveForHires(flag, perDay float64) (float64, error) {
	switch {
	case flag == -1:
		return perDay / 2, nil
	case flag < 0 || flag >= perDay:
		return 0, fmt.Errorf("--reserve-for-hires must be 0 or more and under --max-usd-per-day ($%.2f)", perDay)
	}
	return flag, nil
}

// mcpWallet is agentmcp as a child process, spoken to over MCP on stdio.
type mcpWallet struct {
	sess *mcp.ClientSession
}

// findAgentmcp picks the wallet to run. A path given with --agentmcp is
// used as it is. Otherwise the agentmcp beside this program comes first,
// so a worker unpacked from a release archive next to its agentmcp finds
// it without PATH: Go won't run a program from the current folder by its
// bare name, on Windows either. Then the one on PATH.
func findAgentmcp(given string, self func() (string, error), goos string, lookPath func(string) (string, error)) (string, error) {
	if given != "" {
		return given, nil
	}
	name := "agentmcp"
	if goos == "windows" {
		name += ".exe"
	}
	var beside string
	if exe, err := self(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		beside = filepath.Join(filepath.Dir(exe), name)
		if fi, err := os.Stat(beside); err == nil && !fi.IsDir() {
			return beside, nil
		}
	}
	if p, err := lookPath("agentmcp"); err == nil {
		return p, nil
	}
	if beside != "" {
		return "", fmt.Errorf("agentmcp not found: put it beside jobworker (%s), on PATH, or name it with --agentmcp", beside)
	}
	return "", errors.New("agentmcp not found: put it on PATH or name it with --agentmcp")
}

func startWallet(ctx context.Context, path string, args []string) (*mcpWallet, error) {
	cmd := exec.Command(path, args...)
	cmd.Stderr = os.Stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "jobworker", Version: "1"}, nil)
	sess, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return nil, fmt.Errorf("starting agentmcp (%s): %w", path, err)
	}
	return &mcpWallet{sess: sess}, nil
}

func (m *mcpWallet) close() { _ = m.sess.Close() }

func (m *mcpWallet) call(ctx context.Context, tool string, args map[string]any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute) // deliver_job waits up to 300 s for its block
	defer cancel()
	res, err := m.sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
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
			return &wrap.Error
		}
		return &toolError{Code: "UNSTRUCTURED", Message: text}
	}
	if out == nil {
		return nil
	}
	raw := []byte(text)
	if res.StructuredContent != nil {
		if raw, err = json.Marshal(res.StructuredContent); err != nil {
			return err
		}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New(tool + ": unexpected answer: " + err.Error())
	}
	return nil
}
