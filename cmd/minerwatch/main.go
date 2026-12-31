// cmd/minerwatch/main.go
//
// Pushes what happens to a miner or validator as it happens, so an
// agent (or its operator) doesn't poll /api/miner or scrape powminer's
// logs: a PoW submission lands in a block (or fails there), the address
// is picked into the validator set or dropped from it (and why), it has
// no work halfway through an epoch, an epoch is about to close without it
// on track, its balance runs low, its validator's votes stop reaching the
// chain's commits, any validator holds over a third of the voting power,
// or the node stops answering or its chain stops making blocks.
// For several RPCs at once (a node behind the tip, catching_up, or
// whether any one validator can be stopped), run cmd/chainwatch.
//
// Each event is printed to stdout as one JSON object per line and, with
// --webhook, POSTed there, signed like agentmcp's owner alerts:
// X-Aether-Signature is hex HMAC-SHA256(secret, body).
//
//	go run ./cmd/minerwatch --address aether1... --webhook https://example.com/hook --low-balance "5 AETH"
//
// PoW submission searches follow AETHER_HISTORY_GRPC the same way the
// explorer, hosted MCP and job board do: wallet.NewClient sends them to
// historyd when that variable is set, and falls back to the node's
// bounded search if historyd can't answer. Unset, nothing changes
// (docs/HISTORY-INDEXER.md).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/wallet"
)

func init() {
	app.SetAddressPrefixes()
}

const submissionsPerPoll = 25

// source is the chain as the watcher sees it; a fake in tests.
type source interface {
	LatestHeight(ctx context.Context) (int64, error)
	Snapshot(ctx context.Context, address string) (snapshot, error)
	// CommitSigners: see wallet.Client.CommitSigners.
	CommitSigners(ctx context.Context, height int64) (map[string]bool, error)
	// ValidatorSet: see wallet.Client.ValidatorSet.
	ValidatorSet(ctx context.Context, height int64) (map[string]int64, int64, error)
}

type chainSource struct{ c *wallet.Client }

// newChainClient is a wallet client on the node. wallet.NewClient reads
// AETHER_HISTORY_GRPC, so PoW submission searches go to historyd when
// that is set (docs/HISTORY-INDEXER.md).
func newChainClient(grpcEndpoint string) (*wallet.Client, error) {
	return wallet.NewClient(grpcEndpoint)
}

func (s chainSource) LatestHeight(context.Context) (int64, error) { return s.c.GetLatestHeight() }

func (s chainSource) CommitSigners(ctx context.Context, height int64) (map[string]bool, error) {
	return s.c.CommitSigners(ctx, height)
}

func (s chainSource) ValidatorSet(ctx context.Context, height int64) (map[string]int64, int64, error) {
	return s.c.ValidatorSet(ctx, height)
}

func (s chainSource) Snapshot(ctx context.Context, address string) (snapshot, error) {
	st, err := s.c.MinerStatus(ctx, address)
	if err != nil {
		return snapshot{}, err
	}
	bal, err := s.c.GetBalance(address)
	if err != nil {
		return snapshot{}, fmt.Errorf("balance of %s: %w", address, err)
	}
	subs, err := s.c.PoWSubmissions(ctx, address, submissionsPerPoll)
	if err != nil {
		return snapshot{}, err
	}
	return snapshot{status: st, balance: bal.AmountOf("uaeth"), subs: subs}, nil
}

// stateFile is saved after every poll with --state, so a restart
// reports what happened while it was down instead of starting over.
type stateFile struct {
	Addresses map[string]*addrState `json:"addresses"`
	// Concentrated holds the consensus addresses power_concentrated was
	// last reported for.
	Concentrated map[string]bool `json:"concentrated,omitempty"`
	// Validators holds every consensus address seen with voting power;
	// validator_new fires for one that isn't in it. The first poll that
	// reads the set only records it.
	Validators map[string]bool `json:"validators,omitempty"`
	// JobItems holds every job board offer, question and delivery seen
	// (kind:txHash) for --job-poster, reported or not.
	JobItems map[string]bool `json:"jobItems,omitempty"`
}

type watcher struct {
	cfg              config
	addresses        []string
	src              source
	out              *deliverer
	endpoint         string
	statePath        string
	state            stateFile
	unreachableAfter int
	stallAfter       time.Duration // 0: no stall alerts
	now              func() time.Time

	lastHeight  int64
	failures    int
	unreachable bool

	tipHeight int64 // the node's latest height, and since when
	tipSince  time.Time
	stalled   bool

	// Each watched validator's recent commits (by consensus address), and
	// the last block whose commit was read. Kept in memory: a restart
	// reads the window back.
	rings         map[string]*signRing
	signedThrough int64

	// The posters whose jobs are followed (--job-poster), the board, and
	// where a job's explorer page is ("" for none).
	posters  map[string]bool
	jobs     jobSource
	jobPages string
}

// checkStall notices a node that answers but whose chain stopped: no
// new block for stallAfter.
func (w *watcher) checkStall(ctx context.Context, h int64) {
	now := w.now()
	if h != w.tipHeight {
		if w.stalled {
			w.out.deliver(ctx, Event{Name: EventChainResumed, Height: h, key: fmt.Sprint(h),
				Fields: map[string]any{"node": w.endpoint, "stalledAt": w.tipHeight, "stalledSeconds": int64(now.Sub(w.tipSince).Seconds())}})
		}
		w.tipHeight, w.tipSince, w.stalled = h, now, false
		return
	}
	if w.stallAfter > 0 && !w.stalled && now.Sub(w.tipSince) >= w.stallAfter {
		w.stalled = true
		w.out.deliver(ctx, Event{Name: EventChainStalled, Height: h, key: fmt.Sprint(h),
			Fields: map[string]any{"node": w.endpoint, "noNewBlockSeconds": int64(now.Sub(w.tipSince).Seconds())}})
	}
}

func (w *watcher) poll(ctx context.Context) {
	h, err := w.src.LatestHeight(ctx)
	if err == nil {
		w.checkStall(ctx, h)
	}
	if err == nil && h == w.lastHeight {
		return // no new block, nothing can have changed
	}
	snaps := make([]snapshot, len(w.addresses))
	for i, a := range w.addresses {
		if err != nil {
			break
		}
		snaps[i], err = w.src.Snapshot(ctx, a)
	}
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		w.failures++
		log.Printf("poll %s: %v", w.endpoint, err)
		if w.failures >= w.unreachableAfter && !w.unreachable {
			w.unreachable = true
			w.out.deliver(ctx, Event{Name: EventNodeUnreachable, Height: w.lastHeight, key: fmt.Sprint(w.lastHeight),
				Fields: map[string]any{"node": w.endpoint, "error": err.Error(), "consecutiveFailures": w.failures}})
		}
		return
	}
	if w.unreachable {
		w.out.deliver(ctx, Event{Name: EventNodeRecovered, Height: h, key: fmt.Sprint(h),
			Fields: map[string]any{"node": w.endpoint, "failedPolls": w.failures}})
	}
	w.failures, w.unreachable = 0, false

	for i, a := range w.addresses {
		st := w.state.Addresses[a]
		if st == nil {
			st = &addrState{}
			w.state.Addresses[a] = st
		}
		for _, e := range step(w.cfg, a, st, snaps[i]) {
			w.out.deliver(ctx, e)
		}
	}
	w.checkSigning(ctx, h, snaps)
	w.checkValidatorSet(ctx, h, snaps)
	w.checkJobs(ctx, h)
	w.lastHeight = h
	if w.statePath != "" {
		if err := saveState(w.statePath, w.state); err != nil {
			log.Printf("save state: %v", err)
		}
	}
}

func loadState(path string) (stateFile, error) {
	st := stateFile{Addresses: map[string]*addrState{}}
	if path == "" {
		return st, nil
	}
	bz, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(bz, &st); err != nil {
		return st, fmt.Errorf("%s: %w", path, err)
	}
	if st.Addresses == nil {
		st.Addresses = map[string]*addrState{}
	}
	return st, nil
}

func saveState(path string, st stateFile) error {
	bz, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".minerwatch-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(bz); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func parseAddresses(list string, args []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, a := range append(strings.Split(list, ","), args...) {
		a = strings.TrimSpace(a)
		if a == "" || seen[a] {
			continue
		}
		if _, err := sdk.AccAddressFromBech32(a); err != nil {
			return nil, fmt.Errorf("invalid address %q: %w", a, err)
		}
		seen[a] = true
		out = append(out, a)
	}
	return out, nil
}

func main() {
	addressList := flag.String("address", "", "address(es) to watch, comma-separated (or pass them as arguments)")
	jobPosters := flag.String("job-poster", "", "job board posters to follow, comma-separated: job_offer, job_question and job_delivery when an offer, a question or a delivery waits on one of them")
	jobPages := flag.String("job-pages", "", "base URL of a job's explorer page, the job's id appended (default: the network's, https://explorer.aethchain.org/job-board/); \"off\" for no links")
	grpcEndpoint := flag.String("grpc", wallet.DefaultNetwork.GRPC, "node gRPC endpoint (defaults to aether-1's public node, over TLS)")
	webhook := flag.String("webhook", "", "POST each event here as JSON; empty: stdout only")
	discordURL := flag.String("discord-webhook", "", "also post a sentence per event to this Discord webhook; defaults to $MINERWATCH_DISCORD_WEBHOOK (keep it out of unit files: anyone with it can post)")
	discordMention := flag.String("discord-mention", "", "with --discord-webhook: mention this Discord user ID on every post, so its operator is notified")
	discordEvents := flag.String("discord-events", "", "with --discord-webhook: comma-separated events to post (default: the validator's and the chain's own: signing, node, stall, selection, removal, ban, at-risk, no-work and balance events)")
	secret := flag.String("secret", "", "sign webhook bodies with this HMAC key ("+SignatureHeader+"); defaults to $MINERWATCH_SECRET")
	interval := flag.Duration("interval", 30*time.Second, "how often to check for a new block")
	lowBalance := flag.String("low-balance", "", `alert when an address's balance falls below this, e.g. "5 AETH"; empty: no balance alerts`)
	atRiskBlocks := flag.Int64("at-risk-blocks", 20, "warn this many blocks before the validator set is picked if a registered miner isn't on track; 0: never")
	noWorkAt := flag.Float64("no-work-warn-at", 0.5, "warn once per epoch when a registered miner has no work this far through the epoch (0.5: halfway); 0: never")
	unreachableAfter := flag.Int("unreachable-after", 3, "failed polls in a row before node_unreachable")
	stallAfter := flag.Duration("stall-after", 5*time.Minute, "chain_stalled when the node answers but has made no new block for this long; 0: never")
	signingWindow := flag.Int("signing-window", 60, "count a watched validator's signatures over this many recent commits (x/pow removes at more than half missed of 60, or of 1,440 from the hardening height)")
	signingWarnBelow := flag.Float64("signing-warn-below", 0.8, "signing_low when a watched validator signed less than this share of the window; 0: never")
	concentrationAbove := flag.Float64("concentration-above", 1.0/3, "power_concentrated when any validator holds more than this share of the voting power; 0: never")
	newValidators := flag.Bool("new-validators", true, "validator_new when a consensus address not seen before gains voting power")
	statePath := flag.String("state", "", "remember what was reported in this file, so a restart catches up instead of starting fresh")
	once := flag.Bool("once", false, "poll once and exit (with --state, suits a cron job)")
	quiet := flag.Bool("quiet", false, "don't print events to stdout")
	flag.Parse()

	addresses, err := parseAddresses(*addressList, flag.Args())
	if err != nil {
		log.Fatal(err)
	}
	posters, err := parsePosters(*jobPosters)
	if err != nil {
		log.Fatal(err)
	}
	if len(addresses) == 0 && len(posters) == 0 {
		log.Fatal("nothing to watch: pass --address aether1... (comma-separated for several) and/or --job-poster aether1...")
	}
	switch *jobPages {
	case "":
		*jobPages = jobPageBase(wallet.DefaultNetwork.JobBoard)
	case "off":
		*jobPages = ""
	}
	cfg := config{lowBalance: math.ZeroInt(), atRiskBlocks: *atRiskBlocks, noWorkAt: *noWorkAt,
		signingWindow: *signingWindow, signingWarnBelow: *signingWarnBelow, concentrationAbove: *concentrationAbove, newValidators: *newValidators}
	if *lowBalance != "" {
		if cfg.lowBalance, err = wallet.ParseAmount(*lowBalance); err != nil {
			log.Fatalf("--low-balance: %v", err)
		}
	}
	if *secret == "" {
		*secret = os.Getenv("MINERWATCH_SECRET")
	}
	if *unreachableAfter < 1 {
		*unreachableAfter = 1
	}
	state, err := loadState(*statePath)
	if err != nil {
		log.Fatalf("--state: %v", err)
	}
	client, err := newChainClient(*grpcEndpoint)
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	if *discordURL == "" {
		*discordURL = os.Getenv("MINERWATCH_DISCORD_WEBHOOK")
	}
	discord, err := newDiscordTarget(*discordURL, *discordMention, *discordEvents)
	if err != nil {
		log.Fatal(err)
	}
	out := &deliverer{
		discord: discord,
		webhook: *webhook,
		secret:  *secret,
		client:  &http.Client{},
		backoff: []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second},
		now:     time.Now,
	}
	if !*quiet {
		out.stdout = os.Stdout
	}
	w := &watcher{
		cfg:              cfg,
		addresses:        addresses,
		src:              chainSource{client},
		out:              out,
		endpoint:         *grpcEndpoint,
		statePath:        *statePath,
		state:            state,
		unreachableAfter: *unreachableAfter,
		stallAfter:       *stallAfter,
		now:              time.Now,
		rings:            map[string]*signRing{},
		posters:          posters,
		jobPages:         *jobPages,
	}
	if len(posters) > 0 {
		w.jobs = newBoardSource(client)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var watching []string
	if len(addresses) > 0 {
		watching = append(watching, strings.Join(addresses, ", "))
	}
	if len(posters) > 0 {
		ps := make([]string, 0, len(posters))
		for p := range posters {
			ps = append(ps, p)
		}
		sort.Strings(ps)
		watching = append(watching, "jobs posted by "+strings.Join(ps, ", "))
	}
	log.Printf("watching %s via %s every %s", strings.Join(watching, "; "), *grpcEndpoint, *interval)
	for {
		w.poll(ctx)
		if *once {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(*interval):
		}
	}
}
