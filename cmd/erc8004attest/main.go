// Command erc8004attest writes Aether job outcomes to ERC-8004's
// Reputation Registry on Base (docs/ERC-8004.md, step 3): for each hire on
// Aether's job board whose seller linked its account to an ERC-8004 agent
// from both sides, once the escrow is settled by the buyer or the job's
// arbiter, it posts giveFeedback on that agent: 100 when the work was paid
// (tag2 released-by-buyer or released-by-arbiter), 0 when an arbiter
// refunded it (refunded-by-arbiter). The entry's feedbackURI is the
// settling transaction on the explorer, and its feedbackHash commits to
// evidence anyone can read back from Aether.
//
// It is a one-shot run, for a systemd timer. Without --publish it posts
// nothing: it prints, one JSON line per job, what it would post and why it
// skips the rest.
//
//	erc8004attest --grpc localhost:9190 --key-file %d/base-feedback-key
//	erc8004attest ... --publish --state /var/lib/aether-svc/erc8004attest.json
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

func main() {
	app.SetAddressPrefixes()
	grpc := flag.String("grpc", "localhost:9090", "Aether node gRPC")
	aetherChain := flag.String("aether-chain-id", "aether-1", "the Aether chain, as written into each entry's evidence")
	rpcURL := flag.String("rpc", "https://mainnet.base.org", "JSON-RPC of the chain feedback goes to")
	chainID := flag.Uint64("chain-id", erc8004.ChainBase, "that chain's ID (8453 Base, 84532 Base Sepolia); links on other chains are ignored")
	keyFile := flag.String("key-file", "", "the reporter's key: one line, 0x and 64 hex digits, mode 600 (a systemd credential). Needed to publish; in a dry run it also checks the registry would take the feedback")
	publishFlag := flag.Bool("publish", false, "post the feedback. Without it nothing is sent")
	statePath := flag.String("state", "", "file recording what was posted, so nothing is posted twice (needed with --publish)")
	maxPerDay := flag.Int("max-per-day", 20, "at most this many entries posted in any 24 hours")
	minBalance := flag.String("min-balance", "0.0002", "refuse to publish when the reporter holds less ETH than this")
	explorer := flag.String("explorer", "https://explorer.aethchain.org", "explorer the feedbackURI points at")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	rpc := &erc8004.RPC{URL: *rpcURL}
	got, err := rpc.ChainID(ctx)
	if err != nil {
		log.Fatalf("reading %s: %v", *rpcURL, err)
	}
	if got != *chainID {
		log.Fatalf("%s is chain %d, not --chain-id %d", *rpcURL, got, *chainID)
	}
	identity, reputation := erc8004.Registries(*chainID)

	var key *secp256k1.PrivateKey
	reporter := ""
	if *keyFile != "" {
		if key, err = erc8004.LoadKey(*keyFile); err != nil {
			log.Fatal(err)
		}
		reporter = erc8004.Address(key)
	}
	if *publishFlag && (key == nil || *statePath == "") {
		log.Fatal("--publish needs --key-file and --state")
	}
	st, err := loadState(*statePath)
	if err != nil {
		log.Fatal(err)
	}

	// The board, from Aether.
	client, err := wallet.NewClient(*grpc)
	if err != nil {
		log.Fatalf("connecting to %s: %v", *grpc, err)
	}
	defer client.Close()
	var hist jobs.History
	payments, escrows, err := hist.Read(
		func(from int64) ([]wallet.IncomingPayment, error) {
			return client.GetIncomingPayments(jobs.Address(), from, jobs.ScanLimit)
		},
		func(from int64) ([]wallet.EscrowCreated, error) {
			return client.EscrowsCreatedWithTerms(ctx, jobs.TermsPrefix, from, jobs.ScanLimit)
		})
	if err != nil {
		log.Fatalf("reading the job board: %v", err)
	}

	in := Inputs{
		AetherChain: *aetherChain, Explorer: strings.TrimRight(*explorer, "/"), ChainID: *chainID,
		Identity: identity, Reporter: reporter,
		Board: jobs.Derive(payments, escrows), Links: jobs.Links(payments),
		Escrow: func(h jobs.Hire) (jobs.EscrowState, error) { return jobs.EscrowStatus(ctx, client, h.EscrowID) },
		Chain:  rpc,
		Registration: func(ctx context.Context, uri string) (*erc8004.Registration, error) {
			return erc8004.FetchRegistration(ctx, &http.Client{Timeout: 20 * time.Second}, uri)
		},
		Done: st.done,
	}

	if *publishFlag {
		if err := st.settlePending(ctx, rpc, time.Now()); err != nil {
			log.Printf("checking pending feedback: %v", err)
		}
		if err := st.save(); err != nil {
			log.Fatal(err)
		}
	}
	decisions := Decide(ctx, in)

	var budget int
	if *publishFlag {
		min, err := parseETH(*minBalance)
		if err != nil {
			log.Fatalf("--min-balance: %v", err)
		}
		bal, err := rpc.Balance(ctx, reporter)
		if err != nil {
			log.Fatalf("reading the reporter's balance: %v", err)
		}
		if bal.Cmp(min) < 0 {
			log.Fatalf("the reporter %s holds %s wei, under --min-balance: top it up", reporter, bal)
		}
		budget = *maxPerDay - st.postedSince(time.Now().Add(-24*time.Hour))
	}

	enc := json.NewEncoder(os.Stdout)
	counts := map[string]int{}
	for _, d := range decisions {
		if d.Action == "would-post" && key != nil {
			// Ask the chain whether the call would go through: it would
			// revert for an agent that doesn't exist, among others.
			if _, err := rpc.EstimateGas(ctx, reporter, reputation, d.feedback.Calldata()); err != nil {
				d.Action, d.Reason = "skip", "the registry would refuse it: "+err.Error()
			}
		}
		if d.Action == "would-post" && *publishFlag {
			if budget <= 0 {
				d.Action, d.Reason = "skip", fmt.Sprintf("--max-per-day %d reached; posted on a later run", *maxPerDay)
			} else {
				hash, status, err := publish(ctx, rpc, key, *chainID, reputation, st, d)
				switch {
				case err != nil:
					d.Action, d.Reason = "error", err.Error()
				default:
					d.Action, d.Tx = status, hash
					budget--
				}
			}
		}
		counts[d.Action]++
		_ = enc.Encode(d)
	}
	mode := "dry run (nothing posted; --publish posts)"
	if *publishFlag {
		mode = "published"
	}
	log.Printf("erc8004attest: %s on chain %d as %s: %v", mode, *chainID, orNone(reporter), counts)
}

func orNone(s string) string {
	if s == "" {
		return "no reporter key"
	}
	return s
}

// parseETH reads a decimal ETH amount into wei.
func parseETH(s string) (*big.Int, error) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok || r.Sign() < 0 {
		return nil, fmt.Errorf("invalid ETH amount %q", s)
	}
	r.Mul(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)))
	return new(big.Int).Quo(r.Num(), r.Denom()), nil
}

// publish signs and sends d's feedback, recording it as pending before
// the broadcast, so a crash between the two never posts it twice.
func publish(ctx context.Context, rpc *erc8004.RPC, key *secp256k1.PrivateKey, chainID uint64, reputation string, st *state, d Decision) (hash, status string, err error) {
	from := erc8004.Address(key)
	data := d.feedback.Calldata()
	gas, err := rpc.EstimateGas(ctx, from, reputation, data)
	if err != nil {
		return "", "", fmt.Errorf("estimating gas: %w", err)
	}
	nonce, err := rpc.PendingNonce(ctx, from)
	if err != nil {
		return "", "", err
	}
	tip, max, err := rpc.Fees(ctx)
	if err != nil {
		return "", "", err
	}
	tx := erc8004.Tx{ChainID: chainID, Nonce: nonce, MaxPriorityFeePerGas: tip, MaxFeePerGas: max, Gas: gas * 12 / 10, To: reputation, Data: data}
	raw, hash, err := tx.Sign(key)
	if err != nil {
		return "", "", err
	}
	st.Entries[d.Job] = entry{Status: "pending", Tx: hash, Raw: hex.EncodeToString(raw), At: time.Now().UTC()}
	if err := st.save(); err != nil {
		return "", "", err
	}
	if _, err := rpc.SendRaw(ctx, raw); err != nil {
		return hash, "pending", fmt.Errorf("broadcasting %s (kept as pending; rebroadcast next run): %w", hash, err)
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		found, ok, err := rpc.Receipt(ctx, hash)
		if err == nil && found {
			e := st.Entries[d.Job]
			e.Status = "posted"
			if !ok {
				e.Status = "reverted"
			}
			e.Raw = ""
			st.Entries[d.Job] = e
			if err := st.save(); err != nil {
				return hash, e.Status, err
			}
			if !ok {
				return hash, "", errors.New("the transaction reverted: " + hash)
			}
			return hash, "posted", nil
		}
		time.Sleep(3 * time.Second)
	}
	return hash, "pending", nil
}

// state is what was posted, by job id.
type state struct {
	path    string
	Entries map[string]entry `json:"entries"`
}

type entry struct {
	Status string    `json:"status"` // pending, posted, reverted
	Tx     string    `json:"tx"`
	Raw    string    `json:"raw,omitempty"` // a pending transaction, to rebroadcast
	At     time.Time `json:"at"`
}

func loadState(path string) (*state, error) {
	st := &state{path: path, Entries: map[string]entry{}}
	if path == "" {
		return st, nil
	}
	bz, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(bz, st); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if st.Entries == nil {
		st.Entries = map[string]entry{}
	}
	return st, nil
}

func (s *state) save() error {
	if s.path == "" {
		return nil
	}
	bz, _ := json.MarshalIndent(s, "", "  ")
	tmp := s.path + ".tmp"
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, bz, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// done: a job already posted, pending, or reverted (a revert is looked at
// by a person, not retried).
func (s *state) done(job string) bool { _, ok := s.Entries[job]; return ok }

func (s *state) postedSince(t time.Time) int {
	n := 0
	for _, e := range s.Entries {
		if e.At.After(t) {
			n++
		}
	}
	return n
}

// settlePending looks up each pending transaction: mined ones are marked,
// and one still unknown after ten minutes is broadcast again.
func (s *state) settlePending(ctx context.Context, rpc *erc8004.RPC, now time.Time) error {
	for job, e := range s.Entries {
		if e.Status != "pending" {
			continue
		}
		found, ok, err := rpc.Receipt(ctx, e.Tx)
		if err != nil {
			return err
		}
		if found {
			e.Status, e.Raw = "posted", ""
			if !ok {
				e.Status = "reverted"
			}
			s.Entries[job] = e
			continue
		}
		if now.Sub(e.At) > 10*time.Minute && e.Raw != "" {
			raw, err := hex.DecodeString(e.Raw)
			if err == nil {
				_, err = rpc.SendRaw(ctx, raw)
			}
			if err != nil {
				log.Printf("rebroadcasting %s for job %s: %v", e.Tx, job, err)
			}
		}
	}
	return nil
}
