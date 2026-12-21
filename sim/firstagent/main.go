// Command firstagent checks, on aether-1 itself, that a brand-new agent
// can go from nothing to a funded account, a purchase and its own mined
// AETH with no human step: it runs one agentmcp (--network mainnet, an
// encrypted keyring the agent makes on first use) and drives it over MCP.
//
//  1. get_agent_address: agentmcp makes the agent's key on first use;
//  2. open_account: the network's opener sends 0.001 AETH, once;
//  3. find_services + fetch_paid: buys the cheapest listed service
//     ("hello", 1 uaeth plus a 40 uaeth fee) by x402, from the opener's
//     grant alone;
//  4. start_mining: native mining until the chain accepts a find (each
//     pays 4.25 AETH, or 3.1875 while merged mining is active), or until
//     --max-mine.
//
// Every step is printed as it happens and the whole run is written to
// --out. It spends real AETH (the purchase and fees, a few dozen uaeth)
// and asks the opener once per new key, so run it once, not in a loop.
// docs/AGENT-ECONOMY.md "A fresh agent on aether-1" has the commands.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type step struct {
	At     string         `json:"at"`
	Step   string         `json:"step"`
	OK     bool           `json:"ok"`
	Detail map[string]any `json:"detail,omitempty"`
	Error  string         `json:"error,omitempty"`
}

type report struct {
	Started        time.Time `json:"started"`
	Address        string    `json:"address"`
	OpenedAfter    float64   `json:"openedAfterSeconds"`
	PurchasedAfter float64   `json:"purchasedAfterSeconds"`
	FirstFindAfter float64   `json:"firstAcceptedFindAfterSeconds"`
	StartBalance   int64     `json:"balanceAfterOpeningUaeth"`
	FinalBalance   int64     `json:"finalBalanceUaeth"`
	Steps          []step    `json:"steps"`
}

type toolError struct {
	Code              string `json:"code"`
	Retryable         bool   `json:"retryable"`
	RetryAfterSeconds int64  `json:"retryAfterSeconds"`
	Message           string `json:"message"`
	TxHash            string `json:"txHash"`
}

func (e *toolError) Error() string { return e.Code + ": " + e.Message }

type runner struct {
	sess  *mcp.ClientSession
	start time.Time
	rep   *report
	out   string
}

func (r *runner) since() float64 { return time.Since(r.start).Seconds() }

func (r *runner) note(name string, err error, detail map[string]any) {
	s := step{At: time.Now().UTC().Format(time.RFC3339), Step: name, OK: err == nil, Detail: detail}
	if err != nil {
		s.Error = err.Error()
		log.Printf("%-14s FAILED  %v", name, err)
	} else {
		b, _ := json.Marshal(detail)
		log.Printf("%-14s ok      %s", name, b)
	}
	r.rep.Steps = append(r.rep.Steps, s)
	r.save()
}

func (r *runner) save() {
	b, _ := json.MarshalIndent(r.rep, "", "  ")
	_ = os.WriteFile(r.out, b, 0o644)
}

// call runs one tool and decodes its structured result into out.
func (r *runner) call(ctx context.Context, tool string, args map[string]any, out any) error {
	res, err := r.sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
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
		raw, _ = json.Marshal(res.StructuredContent)
	}
	return json.Unmarshal(raw, out)
}

type amount struct {
	Uaeth string `json:"uaeth"`
	Base  string `json:"base"`
}

func (m amount) u() int64 {
	v := m.Uaeth
	if v == "" {
		v = m.Base
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n
}

func (r *runner) balance(ctx context.Context) (int64, error) {
	var out struct {
		Balance amount `json:"balance"`
	}
	err := r.call(ctx, "get_balance", nil, &out)
	return out.Balance.u(), err
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (r *runner) open(ctx context.Context) error {
	for attempt := 0; ; attempt++ {
		var out struct {
			Status  string `json:"status"`
			TxHash  string `json:"txHash"`
			Message string `json:"message"`
		}
		err := r.call(ctx, "open_account", nil, &out)
		var te *toolError
		if errors.As(err, &te) && (te.Retryable || te.RetryAfterSeconds > 0) && attempt < 10 {
			wait := time.Duration(te.RetryAfterSeconds) * time.Second
			if wait <= 0 || wait > 2*time.Minute {
				wait = 15 * time.Second
			}
			log.Printf("open_account: %v; again in %s", err, wait)
			sleep(ctx, wait)
			continue
		}
		if err != nil {
			r.note("open_account", err, nil)
			return err
		}
		if out.Status == "pending" && out.TxHash != "" {
			_ = r.call(ctx, "wait_for_transaction", map[string]any{"hash": out.TxHash}, nil)
		}
		// The opening is in a block once the account shows a balance.
		for i := 0; i < 60 && ctx.Err() == nil; i++ {
			if b, err := r.balance(ctx); err == nil && b > 0 {
				r.rep.OpenedAfter, r.rep.StartBalance = r.since(), b
				r.note("open_account", nil, map[string]any{"status": out.Status, "txHash": out.TxHash, "balanceUaeth": b})
				return nil
			}
			sleep(ctx, 2*time.Second)
		}
		err = fmt.Errorf("opened (%s, tx %s) but the account showed no balance within 2 minutes", out.Status, out.TxHash)
		r.note("open_account", err, nil)
		return err
	}
}

type service struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Price amount `json:"price"`
	PayTo string `json:"payTo"`
}

func (r *runner) buy(ctx context.Context, maxPrice int64, resume map[string]string) error {
	var list struct {
		Services []service `json:"services"`
	}
	if err := r.call(ctx, "find_services", map[string]any{"maxPrice": fmt.Sprintf("%duaeth", maxPrice)}, &list); err != nil {
		r.note("find_services", err, nil)
		return err
	}
	var pick *service
	for i := range list.Services {
		s := &list.Services[i]
		if s.Price.u() <= 0 || strings.Contains(s.Name, "address") {
			continue // address needs ?addr=; the rest take no input
		}
		if pick == nil || s.Price.u() < pick.Price.u() {
			pick = s
		}
	}
	if pick == nil {
		err := fmt.Errorf("no listed service at %d uaeth or less (found %d)", maxPrice, len(list.Services))
		r.note("find_services", err, nil)
		return err
	}
	r.note("find_services", nil, map[string]any{"found": len(list.Services), "picked": pick.Name, "url": pick.URL, "priceUaeth": pick.Price.u(), "payTo": pick.PayTo})

	// A purchase an earlier run paid for but never collected is resumed
	// under its own key: fetch_paid then serves it without paying again.
	key, resumed := resume[pick.URL]
	if !resumed {
		key = fmt.Sprintf("firstagent-%d", time.Now().UnixNano())
	}
	args := map[string]any{"url": pick.URL, "maxAmount": fmt.Sprintf("%duaeth", pick.Price.u()), "idempotencyKey": key}
	if resumed {
		log.Printf("fetch_paid: resuming the earlier purchase (idempotencyKey %s)", key)
	}
	for attempt := 0; attempt < 10 && ctx.Err() == nil; attempt++ {
		var out struct {
			Status     string `json:"status"`
			HTTPStatus int    `json:"httpStatus"`
			Body       string `json:"body"`
			Payment    *struct {
				TxHash string `json:"txHash"`
			} `json:"payment"`
			Message string `json:"message"`
		}
		if err := r.call(ctx, "fetch_paid", args, &out); err != nil {
			// A retryable error (the server dropped the connection after
			// the payment, say) is retried with the same key: it never
			// pays twice.
			var te *toolError
			if errors.As(err, &te) && te.Code == "PAYMENT_ALREADY_REDEEMED" {
				// The seller served this payment to an earlier call whose
				// reply was lost: the purchase is complete, only the
				// response is gone.
				r.rep.PurchasedAfter = r.since()
				r.note("fetch_paid", nil, map[string]any{"service": pick.Name, "paymentTx": te.TxHash,
					"note": "paid and served to an earlier call whose reply was lost; the seller serves a payment once"})
				return nil
			}
			if errors.As(err, &te) && te.Retryable && attempt < 9 {
				log.Printf("fetch_paid: %v; again in 15s with the same idempotencyKey", err)
				sleep(ctx, 15*time.Second)
				continue
			}
			r.note("fetch_paid", err, nil)
			return err
		}
		if out.Status == "payment_pending" {
			sleep(ctx, 6*time.Second) // same idempotencyKey: never pays twice
			continue
		}
		if out.Status != "paid" {
			err := fmt.Errorf("status %q: %s", out.Status, out.Message)
			r.note("fetch_paid", err, nil)
			return err
		}
		body := out.Body
		if len(body) > 200 {
			body = body[:200] + "…"
		}
		tx := ""
		if out.Payment != nil {
			tx = out.Payment.TxHash
		}
		r.rep.PurchasedAfter = r.since()
		r.note("fetch_paid", nil, map[string]any{"service": pick.Name, "httpStatus": out.HTTPStatus, "paymentTx": tx, "body": body})
		return nil
	}
	err := errors.New("the payment stayed pending")
	r.note("fetch_paid", err, nil)
	return err
}

type miningStatus struct {
	Running                bool   `json:"running"`
	HashRate               string `json:"hashRate"`
	Hashes                 uint64 `json:"hashes"`
	Height                 int64  `json:"height"`
	Difficulty             string `json:"difficulty"`
	ExpectedSecondsPerFind int64  `json:"expectedSecondsPerFind"`
	Finds                  int    `json:"finds"`
	Accepted               int    `json:"accepted"`
	Error                  string `json:"error"`
	Submissions            []struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
		Hash   string `json:"hash"`
	} `json:"submissions"`
}

func (r *runner) mine(ctx context.Context, threads int, maxMine time.Duration) error {
	var st miningStatus
	if err := r.call(ctx, "start_mining", map[string]any{"threads": threads}, &st); err != nil {
		r.note("start_mining", err, nil)
		return err
	}
	r.note("start_mining", nil, map[string]any{"threads": threads})
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = r.call(stop, "stop_mining", nil, nil)
	}()
	deadline := time.Now().Add(maxMine)
	lastLog := time.Time{}
	for ctx.Err() == nil && time.Now().Before(deadline) {
		sleep(ctx, 15*time.Second)
		if err := r.call(ctx, "get_mining_status", nil, &st); err != nil {
			log.Printf("get_mining_status: %v", err)
			continue
		}
		if time.Since(lastLog) >= 5*time.Minute {
			lastLog = time.Now()
			log.Printf("mining: %s, %d hashes, difficulty %s, about %s a find, %d found, %d accepted",
				st.HashRate, st.Hashes, st.Difficulty, time.Duration(st.ExpectedSecondsPerFind)*time.Second, st.Finds, st.Accepted)
		}
		if st.Accepted > 0 {
			r.rep.FirstFindAfter = r.since()
			detail := map[string]any{"finds": st.Finds, "accepted": st.Accepted, "hashes": st.Hashes, "difficulty": st.Difficulty}
			for _, s := range st.Submissions {
				if s.Status == "accepted" {
					detail["txHash"] = s.Hash
					break
				}
			}
			r.note("first_find", nil, detail)
			return nil
		}
	}
	err := fmt.Errorf("no accepted find in %s (%d hashes, %d found, difficulty %s)", maxMine, st.Hashes, st.Finds, st.Difficulty)
	if ctx.Err() != nil {
		err = fmt.Errorf("stopped by hand after %d hashes, %d found", st.Hashes, st.Finds)
	}
	r.note("first_find", err, nil)
	return err
}

func main() {
	agentmcp := flag.String("agentmcp", "agentmcp", "the agentmcp binary (v1.0.12 or later)")
	dir := flag.String("keyring-dir", "firstagent-keyring", "a new, empty directory for the agent's encrypted keyring")
	passFile := flag.String("passphrase-file", "", "file holding the keyring's passphrase, 8 characters or more (required; agentmcp reads it as AETHER_KEYRING_PASSPHRASE_FILE)")
	threads := flag.Int("threads", 2, "mining threads")
	maxMine := flag.Duration("max-mine", 12*time.Hour, "how long to mine for the first accepted find before giving up")
	maxPrice := flag.Int64("max-price", 1000, "the most uaeth the purchase may cost (fee not included)")
	skipMine := flag.Bool("skip-mine", false, "stop after the purchase")
	out := flag.String("out", "firstagent-result.json", "where to write the run")
	// For a rehearsal on a devnet (scripts/agentsim/devnet.sh FIRSTAGENT=yes)
	// instead of aether-1.
	chainID := flag.String("chain-id", "", "a devnet's chain ID, in place of aether-1 (needs --grpc, --rpc and --opener)")
	grpc := flag.String("grpc", "", "with --chain-id: the node's gRPC")
	rpc := flag.String("rpc", "", "with --chain-id: the node's CometBFT RPC")
	openerURL := flag.String("opener", "", "with --chain-id: the account opener's /request URL")
	resume := flag.Bool("resume", false, "continue an earlier run in the same --keyring-dir: no new account is opened if this one is funded, and a purchase it paid for but didn't collect is collected without paying again")
	flag.Parse()
	if *passFile == "" {
		log.Fatal("--passphrase-file is required: the agent's key is kept in an encrypted keyring")
	}
	if fi, err := os.Stat(*passFile); err != nil || fi.Size() < 8 {
		log.Fatalf("--passphrase-file %s: missing or under 8 characters", *passFile)
	}
	if entries, err := os.ReadDir(*dir); err == nil && len(entries) > 0 && !*resume {
		log.Fatalf("--keyring-dir %s isn't empty: this check is for a fresh agent (the opener opens each key once); --resume continues an earlier run", *dir)
	}
	var pending map[string]string
	if *resume {
		pending = unfinishedPurchases(filepath.Join(*dir, "agentmcp-spend.json"))
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		log.Fatal(err)
	}
	pass, _ := filepath.Abs(*passFile)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	args := []string{"--network", "mainnet"}
	if *chainID != "" {
		if *grpc == "" || *rpc == "" || *openerURL == "" {
			log.Fatal("--chain-id needs --grpc, --rpc and --opener")
		}
		args = []string{"--chain-id", *chainID, "--grpc", *grpc, "--rpc", *rpc, "--opener", *openerURL, "--directory-allow-private", "--fetch-allow-private"}
	}
	args = append(args, "--keyring-backend", "file", "--keyring-dir", *dir,
		"--mining-max-threads", strconv.Itoa(*threads), "--per-tx-limit", "10000", "--daily-limit", "100000")
	cmd := exec.Command(*agentmcp, args...)
	cmd.Env = append(os.Environ(), "AETHER_KEYRING_PASSPHRASE_FILE="+pass)
	logf, err := os.OpenFile(filepath.Join(*dir, "agentmcp.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	defer logf.Close()
	cmd.Stderr = logf
	client := mcp.NewClient(&mcp.Implementation{Name: "firstagent", Version: "1"}, nil)
	sess, err := client.Connect(context.Background(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		log.Fatalf("starting agentmcp: %v (its log: %s)", err, logf.Name())
	}
	defer sess.Close()

	r := &runner{sess: sess, start: time.Now(), out: *out,
		rep: &report{Started: time.Now().UTC(), OpenedAfter: -1, PurchasedAfter: -1, FirstFindAfter: -1}}
	defer func() {
		bctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if b, err := r.balance(bctx); err == nil {
			r.rep.FinalBalance = b
		}
		r.save()
		log.Printf("result written to %s", *out)
	}()

	var addr struct {
		Address string `json:"address"`
	}
	if err := r.call(ctx, "get_agent_address", nil, &addr); err != nil {
		r.note("address", err, nil)
		return
	}
	r.rep.Address = addr.Address
	r.note("address", nil, map[string]any{"address": addr.Address})

	opened := false
	if *resume {
		if b, err := r.balance(ctx); err == nil && b > 0 {
			r.rep.StartBalance, opened = b, true
			r.note("open_account", nil, map[string]any{"status": "already open (resumed)", "balanceUaeth": b})
		}
	}
	if !opened && r.open(ctx) != nil {
		return
	}
	if r.buy(ctx, *maxPrice, pending) != nil {
		return
	}
	if *skipMine {
		return
	}
	_ = r.mine(ctx, *threads, *maxMine)
}

// unfinishedPurchases reads agentmcp's state file for fetch_paid
// purchases a run quoted (and maybe paid) but whose response it never
// collected: URL to idempotency key. A key that turns out finished is
// harmless: fetch_paid serves it again without paying.
func unfinishedPurchases(stateFile string) map[string]string {
	bz, err := os.ReadFile(stateFile)
	if err != nil {
		return nil
	}
	var st struct {
		Fetches map[string]struct {
			URL       string    `json:"url"`
			CreatedAt time.Time `json:"createdAt"`
		} `json:"fetches"`
	}
	if json.Unmarshal(bz, &st) != nil {
		return nil
	}
	out := map[string]string{}
	newest := map[string]time.Time{}
	for key, f := range st.Fetches {
		if !strings.HasPrefix(key, "firstagent-") || f.URL == "" {
			continue
		}
		if t, ok := newest[f.URL]; !ok || f.CreatedAt.After(t) {
			out[f.URL], newest[f.URL] = key, f.CreatedAt
		}
	}
	return out
}
