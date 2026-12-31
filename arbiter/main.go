// Command arbiter is the Aether Arbiter (docs/ARBITER.md): a neutral
// arbiter for the job board. A buyer names its address as the arbiter when
// hiring; when the buyer and the seller disagree, either of them (or
// anyone) asks it for a ruling, and it releases the escrow to the seller
// or refunds it to the buyer:
//
//   - a job with a check (docs/VERIFIED-WORK.md) is decided by running the
//     check on the latest delivery, when checks are on (--job-checks);
//   - any other job is decided by Claude, reading the spec and the latest
//     delivery;
//   - a hire with nothing delivered is refunded once the spec's
//     deliverWithin has passed.
//
// Every ruling is a JSON document whose sha256 is in the memo of the
// settling transaction (arbiter:v1:<job id>:<sha256>), and GET /ruling
// serves the document, so anyone can check what was decided and why.
//
// It runs behind cmd/paywall, which charges for POST / (a ruling) and
// passes /ruling, /rulings and /help through free. It answers 2xx only
// for a ruling it made, so a request it turns down costs nothing.
//
//	AETHER_KEYRING_PASSPHRASE_FILE=... ANTHROPIC_API_KEY=... \
//	arbiter --listen 127.0.0.1:8502 --grpc localhost:9190 \
//	  --keyring-dir /var/lib/aether-arbiter/keyring --dir /var/lib/aether-arbiter/rulings \
//	  --job-board http://127.0.0.1:8404/jobs --public-url https://explorer.aethchain.org/svc/arbiter \
//	  --job-checks runner --job-check-runner https://jobcheck.example:8503 \
//	  --job-check-secret-file /path/to/hmac --job-check-pubkey <hex>
//
// Three runners, separated by commas in each of the three flags, make a
// 2-of-3 quorum (quorum.go): a checked job is ruled only when two of them
// return matching signed verdicts.
//
// The isolated runner (jobcheckd) lives on its own dedicated server,
// never on Tokyo, London, or sync4. --job-checks docker runs the
// poster's code on this host and is for development only.
//
// It holds a key that can settle only escrows naming it, with only enough
// AETH for fees, in an encrypted keyring (arbiter init-key).
//
// It is its own Go module (arbiter/go.mod) so that the Anthropic SDK's
// dependencies never move the main module's.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/internal/metrics"
	"github.com/whoyoujoshin/aether/jobcheck"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

func init() { app.SetAddressPrefixes() }

func main() {
	useCredentials()
	if len(os.Args) > 1 && os.Args[1] == "init-key" {
		initKey(os.Args[2:])
		return
	}
	listen := flag.String("listen", "127.0.0.1:8502", "address to serve on (loopback: the paywall is in front)")
	grpcEndpoint := flag.String("grpc", "localhost:9190", "node gRPC endpoint")
	chainID := flag.String("chain-id", "aether-1", "chain ID")
	keyringDir := flag.String("keyring-dir", "", "keyring directory holding --key")
	keyringBackend := flag.String("keyring-backend", "file", "keyring backend (file: encrypted, opened with $"+wallet.KeyringPassphraseFileEnv+")")
	key := flag.String("key", "arbiter", "keyring account the arbiter settles from")
	dir := flag.String("dir", "", "state directory (the rulings)")
	jobBoard := flag.String("job-board", "", "the job board host, e.g. http://127.0.0.1:8404/jobs (specs and deliveries)")
	publicURL := flag.String("public-url", "", "the arbiter's public URL (the paywall's --public-url), for ruling links")
	model := flag.String("model", "claude-opus-5-5", "Claude model that judges unchecked jobs")
	effort := flag.String("effort", "medium", "the model's effort: low, medium, high, xhigh or max")
	modelBaseURL := flag.String("model-base-url", "", "the Anthropic API's base URL (default: the SDK's)")
	fallbacks := flag.Bool("model-fallbacks", true, "let the Claude API re-serve a refused request on another model (server-side fallbacks)")
	noJudge := flag.Bool("no-judge", false, "rule only on checked jobs (no model, no API key)")
	jobChecks := flag.String("job-checks", "off", `run checked jobs' checks: "runner" calls the isolated jobcheckd (docs/JOB-CHECK-RUNNER.md; the hosted Arbiter's path), "docker" runs them with the docker CLI on this host (dev only: Docker is as good as root), "off" turns checked jobs down`)
	jobCheckRunner := flag.String("job-check-runner", "", "jobcheckd base URL, e.g. https://jobcheck.example:8503 (required with --job-checks runner). Three, separated by commas, make a quorum: a checked job is ruled only when two of the three runners return matching signed verdicts")
	jobCheckSecret := flag.String("job-check-secret-file", "", "file holding the HMAC secret shared with jobcheckd (or systemd credential jobcheck-hmac). With three runners: three files separated by commas, in the runners' order (or credentials jobcheck-hmac-1, jobcheck-hmac-2, jobcheck-hmac-3), a different secret for each")
	jobCheckPub := flag.String("job-check-pubkey", "", "hex Ed25519 public key jobcheckd signs verdicts with. With three runners: three keys separated by commas, in the runners' order")
	maxJudge := flag.Int("max-delivery-bytes", 64<<10, "longest delivery the model judges")
	maxModelDay := flag.Int("max-model-rulings-per-day", 40, "times the model is asked in a UTC day, whether or not the ask ends in a ruling (0: no limit)")
	maxModelJobDay := flag.Int("max-model-asks-per-job-per-day", defaultModelAsksPerJobDay, "times the model is asked about one job in a UTC day (0: no limit)")
	maxUnruledDay := flag.Int("max-unruled-asks-per-day", defaultUnruledAsksPerDay, "asks of the model in a UTC day that may end without a ruling before requests charged only for a ruling (paid in USDC on Base) are refused unruled_limit until midnight UTC; requests paid in AETH are still taken, up to --max-model-rulings-per-day (0: no limit)")
	baseSettledFirst := flag.Bool("base-settled-first", false, "the paywall in front settles USDC payments on Base before the request reaches the arbiter (paywall --base-settle-first): every payer is then charged whether or not a ruling is made, so --max-unruled-asks-per-day no longer applies to anyone and /help says so")
	confirmWait := flag.Duration("confirm-wait", 30*time.Second, "how long a ruling request waits for its settlement's block before answering 202")
	noCalls := flag.Bool("no-calls", false, "don't rule on escrowed calls (docs/ESCROWED-CALLS.md), only on the job board's hires")
	callGrace := flag.Duration("call-evidence-grace", 10*time.Minute, "how long a seller whose record of an escrowed call can't be read has, from the first request about it, before the call is ruled on without the record")
	callNotarizeWithin := flag.Duration("call-notarize-within", 15*time.Minute, "how soon after a call's receipt is signed its hash must be notarized on chain for the notarization to pin it")
	callNotaries := flag.String("call-notaries", "", "notary accounts trusted beside the network's own (comma-separated), for a devnet")
	callAllowPrivate := flag.Bool("call-allow-private", false, "read sellers' call records from private and loopback addresses too (local devnets only)")
	minDeliver := flag.Duration("min-deliver-within", minDeliverWithin, "the least time after a hire before a job with nothing delivered is refunded as late, whatever its spec's deliverWithin says")
	feeSetting := wallet.FeeFlags(flag.CommandLine)
	metricsAddr := flag.String("metrics-addr", "", "loopback address for Prometheus /metrics (empty: off). A bare port binds 127.0.0.1")
	flag.Parse()

	if *keyringDir == "" || *dir == "" || *jobBoard == "" {
		log.Fatal("--keyring-dir, --dir and --job-board are required")
	}
	if err := feeSetting.Validate(); err != nil {
		log.Fatal(err)
	}
	w := openWallet(*keyringBackend, *keyringDir)
	acc, err := w.GetAccount(*key)
	if err != nil {
		log.Fatalf("--key %q: %v (make it with: arbiter init-key)", *key, err)
	}
	client, err := wallet.NewClient(*grpcEndpoint)
	if err != nil {
		log.Fatalf("connecting to %s: %v", *grpcEndpoint, err)
	}
	defer client.Close()
	st, err := openStore(*dir)
	if err != nil {
		log.Fatalf("loading %s: %v", *dir, err)
	}

	svc := &service{
		chain:            &walletChain{w: w, c: client, key: *key, addr: acc.Address, chainID: *chainID, fee: *feeSetting},
		board:            jobs.FromClient(func() (*wallet.Client, error) { return wallet.NewClient(*grpcEndpoint) }),
		texts:            &hostTexts{base: strings.TrimRight(*jobBoard, "/"), http: &http.Client{Timeout: 20 * time.Second}},
		store:            st,
		now:              time.Now,
		maxJudgeBytes:    *maxJudge,
		maxModelDay:      *maxModelDay,
		maxModelJobDay:   *maxModelJobDay,
		maxUnruledDay:    *maxUnruledDay,
		baseSettledFirst: *baseSettledFirst,
		confirmWait:      *confirmWait,
		minDeliver:       *minDeliver,
	}
	if !*noCalls {
		svc.calls = newCallDeps(client, w, *key, acc.Address, *chainID, *callGrace, *callNotarizeWithin, strings.Split(*callNotaries, ","), *callAllowPrivate)
	}
	var am *arbiterMetrics
	if *metricsAddr != "" {
		am = newArbiterMetrics()
		svc.metrics = am
		if _, err := metrics.Start(*metricsAddr, am.reg.Handler()); err != nil {
			log.Fatalf("--metrics-addr: %v", err)
		}
		log.Printf("arbiter metrics on %s", *metricsAddr)
	}
	if !*noJudge {
		apiKey := os.Getenv("ANTHROPIC_API_KEY")
		if apiKey == "" {
			log.Fatal("set ANTHROPIC_API_KEY (or systemd's credential \"anthropic\"), or pass --no-judge to rule only on checked jobs")
		}
		svc.judge = newClaudeJudge(apiKey, *modelBaseURL, *model, *effort, *fallbacks)
	}
	switch *jobChecks {
	case "runner":
		clients, err := checkRunnerClients(*jobCheckRunner, *jobCheckSecret, *jobCheckPub, os.Getenv("CREDENTIALS_DIRECTORY"))
		if err != nil {
			log.Fatal(err)
		}
		if len(clients) == 1 {
			svc.remote = clients[0]
		} else if svc.quorum, err = newCheckQuorum(clients); err != nil {
			log.Fatal(err)
		}
	case "docker":
		svc.checks = jobs.DockerRunner{}
	case "off", "":
	default:
		log.Fatalf(`--job-checks %q: "runner", "docker" or "off"`, *jobChecks)
	}
	if _, _, err := client.GetAccountInfo(acc.Address); err != nil {
		log.Printf("warning: %s isn't on chain yet (%v): open and fund it before it can settle anything", acc.Address, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go svc.run(ctx, 10*time.Second)
	go svc.runProbes(ctx)

	h := &handler{svc: svc, publicURL: strings.TrimRight(*publicURL, "/"), checksOn: svc.checks != nil || svc.remote != nil || svc.quorum != nil,
		checkSlots: make(chan struct{}, maxChecksInFlight)}
	srv := &http.Server{Addr: *listen, Handler: h.routes(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	judging := "off"
	if svc.judge != nil {
		judging = *model
	}
	log.Printf("arbiter %s on %s (model %s, checks %s) through %s", acc.Address, *listen, judging, *jobChecks, *grpcEndpoint)
	if svc.remote != nil {
		log.Printf("checked jobs run on the isolated runner at %s (this host does not run the poster's code)", *jobCheckRunner)
	}
	if svc.quorum != nil {
		log.Printf("checked jobs run on %d isolated runners (%s); %d must return matching signed verdicts (this host does not run the poster's code)", len(svc.quorum.members), *jobCheckRunner, svc.quorum.need)
	}
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// useCredentials points the keyring and the API key at systemd's
// credentials "keyring" and "anthropic" (LoadCredentialEncrypted=...),
// so a unit needs no Environment= line and the key is never in one.
func useCredentials() {
	d := os.Getenv("CREDENTIALS_DIRECTORY")
	if d == "" {
		return
	}
	if os.Getenv(wallet.KeyringPassphraseFileEnv) == "" {
		if p := filepath.Join(d, "keyring"); fileExists(p) {
			_ = os.Setenv(wallet.KeyringPassphraseFileEnv, p)
		}
	}
	if os.Getenv("ANTHROPIC_API_KEY") == "" {
		if b, err := os.ReadFile(filepath.Join(d, "anthropic")); err == nil {
			_ = os.Setenv("ANTHROPIC_API_KEY", strings.TrimSpace(string(b)))
		}
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func openWallet(backend, dir string) *wallet.Wallet {
	registry := codectypes.NewInterfaceRegistry()
	mldsa.RegisterInterfaces(registry)
	w, err := wallet.NewWallet("aetherd", backend, dir, codec.NewProtoCodec(registry))
	if err != nil {
		log.Fatalf("opening the keyring: %v", err)
	}
	return w
}

// initKey makes the arbiter's key and prints only its address.
func initKey(args []string) {
	fs := flag.NewFlagSet("init-key", flag.ExitOnError)
	keyringDir := fs.String("keyring-dir", "", "keyring directory to make it in")
	keyringBackend := fs.String("keyring-backend", "file", "keyring backend (file: encrypted, with the passphrase in $"+wallet.KeyringPassphraseFileEnv+")")
	key := fs.String("key", "arbiter", "name of the key")
	ifMissing := fs.Bool("if-missing", false, "if the key exists, print its address instead of failing")
	_ = fs.Parse(args)
	if *keyringDir == "" {
		log.Fatal("--keyring-dir is required")
	}
	if *keyringBackend == "file" && os.Getenv(wallet.KeyringPassphraseFileEnv) == "" {
		log.Fatalf("set %s to the passphrase file (0600, at least 8 characters), or run it with systemd's credential \"keyring\"", wallet.KeyringPassphraseFileEnv)
	}
	w := openWallet(*keyringBackend, *keyringDir)
	if acc, err := w.GetAccount(*key); err == nil {
		if *ifMissing {
			fmt.Printf("Arbiter key %q: %s (already there)\n", acc.Name, acc.Address)
			return
		}
		log.Fatalf("%q already exists: %s", *key, acc.Address)
	}
	acc, _, err := w.CreateAccount(*key)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Arbiter key %q: %s\n", acc.Name, acc.Address)
	fmt.Println("Its words aren't shown: it only ever holds fee money. If it's lost, make a new one; escrows that")
	fmt.Println("name this address can then only be settled by their parties or their deadline. Open and fund it first.")
}

// walletChain is chain over a node's gRPC with the arbiter's key.
type walletChain struct {
	w       *wallet.Wallet
	c       *wallet.Client
	key     string
	addr    string
	chainID string
	fee     wallet.FeeSetting
}

func (c *walletChain) Address() string { return c.addr }
func (c *walletChain) ChainID() string { return c.chainID }

func (c *walletChain) Height(context.Context) (int64, error) { return c.c.GetLatestHeight() }

// TipTime is when the node's newest block was made.
func (c *walletChain) TipTime(ctx context.Context) (time.Time, error) {
	st, err := c.c.ChainStatus(ctx)
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, st.BlockTime)
}

func (c *walletChain) Escrow(ctx context.Context, id uint64) (*escrow.Escrow, error) {
	return c.c.Escrow(ctx, id)
}

func (c *walletChain) EscrowOutcome(ctx context.Context, id uint64) (*wallet.EscrowOutcome, error) {
	return c.c.EscrowOutcome(ctx, id)
}

func (c *walletChain) Tx(_ context.Context, hash string) (*wallet.TransactionDetail, error) {
	return c.c.GetTransactionByHash(hash)
}

// probeGas is the gas limit of the transaction simulated to size a
// settlement: a refund that takes from the seller's bonds (x/escrow
// bonds, from BondTakeHeight) uses more the more bonds name the arbiter.
// It has room for the most bonds a seller can hold (about 5.8 million
// gas for 200); under that, a seller with enough bonds would make every
// refund of its hires fail to simulate.
const probeGas = maxSettleGas

// A settlement's gas limit is fixed when it is signed, from one
// simulation: used x 1.3 + 20,000. A refund gets refundBondHeadroom on
// top. An arbiter's refund of a hire walks the seller's bonds that name
// it (x/escrow takeBonds), about 28,500 gas a bond with the real bank,
// and a bond of 1 uaeth is a bond; a seller may hold
// escrow.MaxOpenPerPayer (200) open escrows and can open bonds between
// the simulation and the refund's block. The headroom is a full set of
// such bonds at bondGasEach, which leaves 40% over the measured figure.
// At the minimum gas price it adds 800 uaeth to a refund's fee (8,000 at
// the wallet's ceiling price). A release takes no bonds and gets none.
//
// maxSettleGas bounds the sum (the largest real case, 200 bonds already
// in the simulation, comes to about 15.5 million); a simulation that
// itself is over it keeps the plain rule. A refund that still runs out is
// seen failed in its block and signed again from a fresh simulation
// (reconcileOne).
const (
	bondGasEach        = 40_000
	refundBondHeadroom = escrow.MaxOpenPerPayer * bondGasEach
	maxSettleGas       = 20_000_000
)

func settleGasLimit(used uint64, release bool) uint64 {
	base := used*13/10 + 20_000
	if release {
		return base
	}
	if limit := base + refundBondHeadroom; limit <= maxSettleGas {
		return limit
	}
	if base > maxSettleGas {
		return base
	}
	return maxSettleGas
}

func (c *walletChain) Settle(ctx context.Context, id uint64, release bool, memo string, timeout uint64) (signedTx, error) {
	number, sequence, err := c.c.GetAccountInfo(c.addr)
	if err != nil {
		return signedTx{}, fmt.Errorf("reading %s: %w", c.addr, err)
	}
	var msg sdk.Msg = &escrow.MsgRefundEscrow{Sender: c.addr, Id: id}
	if release {
		msg = &escrow.MsgReleaseEscrow{Sender: c.addr, Id: id}
	}
	params := wallet.TxParams{ChainID: c.chainID, AccountNumber: number, Sequence: sequence, GasLimit: probeGas, Memo: memo, TimeoutHeight: timeout}
	probe, err := c.w.BuildAndSignMsgTx(c.key, msg, params)
	if err != nil {
		return signedTx{}, err
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	used, err := c.c.Simulate(sctx, probe.Bytes)
	cancel()
	if err != nil {
		return signedTx{}, fmt.Errorf("simulating it: %w", err)
	}
	params.GasLimit = settleGasLimit(used, release)
	fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	params.Fees, err = c.c.Fee(fctx, c.fee, params.GasLimit, wallet.BaseDenom)
	cancel()
	if err != nil {
		return signedTx{}, err
	}
	signed, err := c.w.BuildAndSignMsgTx(c.key, msg, params)
	if err != nil {
		return signedTx{}, err
	}
	return signedTx{Hash: wallet.TxHash(signed), raw: signed}, nil
}

func (c *walletChain) Broadcast(_ context.Context, tx signedTx) (uint32, string, error) {
	signed, ok := tx.raw.(wallet.SignedTx)
	if !ok {
		return 0, "", errors.New("the signed transaction was lost (the arbiter restarted); it is signed again once its timeout passes")
	}
	res, err := c.c.BroadcastTx(signed)
	if err != nil {
		return 0, "", err
	}
	return res.Code, res.RawLog, nil
}

// hostTexts reads specs and deliveries from the job board's host.
type hostTexts struct {
	base string
	http *http.Client
}

// Stored asks the host whether it ever stored hash
// (GET /blobs/<hash>/stored). A host without that record (404 on the
// path, from before it was added) can't tell, which is an error.
func (h *hostTexts) Stored(ctx context.Context, hash string) (bool, time.Time, error) {
	if !jobs.ValidHash(hash) {
		return false, time.Time{}, fmt.Errorf("%q isn't a sha256", hash)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.base+"/blobs/"+hash+"/stored", nil)
	if err != nil {
		return false, time.Time{}, err
	}
	res, err := h.http.Do(req)
	if err != nil {
		return false, time.Time{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return false, time.Time{}, fmt.Errorf("the host answered %d (does it keep a record of stored texts?)", res.StatusCode)
	}
	var got struct {
		Hash        string `json:"hash"`
		Stored      *bool  `json:"stored"`
		RecordSince string `json:"recordSince"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&got); err != nil {
		return false, time.Time{}, fmt.Errorf("the host's answer doesn't decode: %w", err)
	}
	if got.Hash != hash || got.Stored == nil {
		return false, time.Time{}, errors.New("the host's answer isn't about this text")
	}
	since, err := time.Parse(time.RFC3339, got.RecordSince)
	if err != nil {
		return false, time.Time{}, fmt.Errorf("the host's recordSince %q doesn't parse", got.RecordSince)
	}
	return *got.Stored, since, nil
}

func (h *hostTexts) Get(ctx context.Context, hash string, max int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.base+"/blobs/"+hash, nil)
	if err != nil {
		return nil, err
	}
	res, err := h.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the host answered %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if jobs.Hash(b) != hash {
		return nil, errors.New("the host returned a text that isn't the one on chain")
	}
	return b, nil
}

// --- HTTP ---

type handler struct {
	svc       *service
	publicURL string
	checksOn  bool
	// checkSlots bounds the free /check requests in flight (nil: no bound).
	checkSlots chan struct{}
}

// maxChecksInFlight is how many free /check requests run at once; the
// rest are answered busy. Each reads the board, an escrow and up to two
// texts.
const maxChecksInFlight = 4

func (h *handler) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /{$}", h.ruleRequest)
	mux.HandleFunc("GET /ruling", h.ruling)
	mux.HandleFunc("GET /rulings", h.rulings)
	mux.HandleFunc("GET /check", h.check)
	mux.HandleFunc("POST /check", h.checkPost)
	mux.HandleFunc("GET /help", h.help)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// rulingOut is a ruling as the endpoints show it: Ruling to read, and
// RulingJSON, the exact text whose sha256 is on chain.
type rulingOut struct {
	Status     string          `json:"status"`
	Ruling     json.RawMessage `json:"ruling"`
	RulingJSON string          `json:"rulingJson"`
	Hash       string          `json:"rulingSha256"`
	Memo       string          `json:"memo"`
	TxHash     string          `json:"txHash"`
	Height     int64           `json:"height,omitempty"`
	Note       string          `json:"note,omitempty"`
	Failures   int             `json:"settlementFailures,omitempty"`
	RulingURL  string          `json:"rulingUrl,omitempty"`
	Check      string          `json:"check"`
}

const howToCheck = "sha256 of rulingJson (its UTF-8 bytes) equals rulingSha256, and the transaction txHash on aether-1 succeeded, settled escrowId, and has memo arbiter:v1:<jobId>:<rulingSha256> (for an escrowed call, jobId is call-<escrowId>)"

func (h *handler) out(rec *record) rulingOut {
	o := rulingOut{Status: rec.Status, Ruling: json.RawMessage(rec.Doc), RulingJSON: rec.Doc, Hash: rec.Hash, Memo: memoFor(rec.ruling.JobID, rec.Hash),
		TxHash: rec.TxHash, Height: rec.Height, Note: rec.Note, Failures: rec.Failures, Check: howToCheck}
	if h.publicURL != "" {
		q := url.Values{"job": {rec.ruling.JobID}}
		if rec.ruling.Call != nil {
			q = url.Values{"call": {strconv.FormatUint(rec.ruling.EscrowID, 10)}}
		}
		o.RulingURL = h.publicURL + "/ruling?" + q.Encode()
	}
	return o
}

func (h *handler) refused(w http.ResponseWriter, err error) {
	var r *refusal
	if !errors.As(err, &r) {
		log.Printf("ruling: %v", err)
		r = refuse(http.StatusInternalServerError, "internal", "%v", err)
	}
	if r.Retry != "" {
		if t, err := time.Parse(time.RFC3339, r.Retry); err == nil {
			secs := int(time.Until(t).Seconds())
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", fmt.Sprint(secs))
		}
	}
	writeJSON(w, r.HTTP, map[string]any{"error": r, "ruled": false})
}

// ruleRequest is the paid request: {"jobId": "<16 hex>"} for a job's
// hire, or {"escrowId": N, ...} for an escrowed call (calls.go).
func (h *handler) ruleRequest(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxCallRequest+1))
	if err != nil || len(body) > maxCallRequest {
		h.refused(w, refuse(http.StatusBadRequest, "bad_request", "the body is JSON of at most %d bytes", maxCallRequest))
		return
	}
	var req struct {
		JobID string `json:"jobId"`
		callRequest
	}
	if err := json.Unmarshal(body, &req); err != nil || (req.JobID != "" && req.EscrowID != 0) {
		h.refused(w, refuse(http.StatusBadRequest, "bad_request", `the body is JSON: {"jobId": "<the job's 16 hex digits>"} for a job, or {"escrowId": <id>, ...} for an escrowed call (GET /help)`))
		return
	}
	ctx := withPayer(r.Context(), r.Header.Get(payerHeader))
	if req.EscrowID != 0 {
		rec, ans, err := h.svc.ruleCall(ctx, req.callRequest)
		if err != nil {
			h.refused(w, err)
			return
		}
		h.svc.metrics.observeRuling(rec.ruling.Verdict, rec.ruling.Method)
		log.Printf("ruled call %d: %s (%s), tx %s, %s", rec.ruling.EscrowID, rec.ruling.Verdict, rec.ruling.Method, rec.TxHash, rec.Status)
		code := http.StatusOK
		if rec.Status == statusPending {
			code = http.StatusAccepted
		}
		out := struct {
			rulingOut
			*callAnswer
		}{h.out(rec), ans}
		writeJSON(w, code, out)
		return
	}
	rec, err := h.svc.rule(ctx, strings.ToLower(strings.TrimSpace(req.JobID)))
	if err != nil {
		h.refused(w, err)
		return
	}
	h.svc.metrics.observeRuling(rec.ruling.Verdict, rec.ruling.Method)
	log.Printf("ruled job %s: %s (%s), tx %s, %s", rec.ruling.JobID, rec.ruling.Verdict, rec.ruling.Method, rec.TxHash, rec.Status)
	code := http.StatusOK
	if rec.Status == statusPending {
		code = http.StatusAccepted
	}
	writeJSON(w, code, h.out(rec))
}

// callHow says how each method decides a call.
var callHow = map[string]string{
	methodNoReceipt:     "by a refund: the seller signed no receipt for this escrow",
	methodServerError:   "by a refund: the seller's receipt says it answered with a server error",
	methodNoResponse:    "by a refund: the seller can't show the response its receipt commits to",
	methodHashMismatch:  "by a refund: the response the seller shows isn't the one its receipt commits to",
	methodPromiseBroken: "by a refund: the response breaks the answer promise of the seller's signed offer for this call",
	methodRefused:       "by a refund: the seller's receipt says it refused the call",
	methodUnpinned:      "by a refund: nothing but the seller's own record shows what it answered",
	methodDelivered:     "by a release: the seller kept the response its receipt commits to, and it is handed to the buyer",
	methodModel:         "by Claude reading the request and the response against what the service says it sells (it may decline, and then no ruling is made)",
}

// checkCall is free: whether a paid request about this call would get a
// ruling, and how. POST it the same body as the paid request.
// checkSlot takes one of the free checks' slots, or answers busy: a free
// check of a job or of a call reads the chain and other hosts, so only a
// few run at once. release gives the slot back.
func (h *handler) checkSlot(w http.ResponseWriter) (release func(), ok bool) {
	if h.checkSlots == nil {
		return func() {}, true
	}
	select {
	case h.checkSlots <- struct{}{}:
		return func() { <-h.checkSlots }, true
	default:
		h.refused(w, &refusal{HTTP: http.StatusServiceUnavailable, Code: "busy", Message: "busy with other checks; ask again shortly",
			Retry: time.Now().Add(5 * time.Second).UTC().Format(time.RFC3339)})
		return nil, false
	}
}

func (h *handler) checkCall(w http.ResponseWriter, r *http.Request, req callRequest) {
	release, ok := h.checkSlot(w)
	if !ok {
		return
	}
	defer release()
	method, err := h.svc.precheckCall(r.Context(), req)
	if err != nil {
		h.refused(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ready": true, "escrowId": req.EscrowID, "method": method, "decidedBy": callHow[method],
		"note": "the call can still change before you ask (a settlement, the seller's record); the paid request reads it again"})
}

func (h *handler) checkPost(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxCallRequest+1))
	var req callRequest
	if err != nil || len(body) > maxCallRequest || json.Unmarshal(body, &req) != nil || req.EscrowID == 0 {
		h.refused(w, refuse(http.StatusBadRequest, "bad_request", `POST /check takes the paid request's body for an escrowed call: {"escrowId": <id>, ...}`))
		return
	}
	h.checkCall(w, r, req)
}

// check is free: whether a paid request for this job would get a ruling,
// with every test but the judgment itself.
func (h *handler) check(w http.ResponseWriter, r *http.Request) {
	if call := r.URL.Query().Get("call"); call != "" {
		n, _ := strconv.ParseUint(call, 10, 64)
		h.checkCall(w, r, callRequest{EscrowID: n})
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("job")))
	release, ok := h.checkSlot(w)
	if !ok {
		return
	}
	defer release()
	cctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	method, err := h.svc.precheck(cctx, id)
	if err != nil {
		h.refused(w, err)
		return
	}
	how := map[string]string{
		methodCheck:      "by running the job's check on the latest delivery",
		methodModel:      "by Claude reading the spec and the latest delivery (it may decline, and then no ruling is made)",
		methodNoDelivery: "by a refund: nothing was delivered within the spec's deliverWithin",
	}[method]
	writeJSON(w, http.StatusOK, map[string]any{"ready": true, "jobId": id, "method": method, "decidedBy": how,
		"note": "the job can still change before you ask (a new delivery, a settlement); the paid request reads it again"})
}

// ruling is free: a job's ruling, with whether the chain shows it.
func (h *handler) ruling(w http.ResponseWriter, r *http.Request) {
	id := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("job")))
	if call := r.URL.Query().Get("call"); call != "" {
		n, err := strconv.ParseUint(call, 10, 64)
		if err != nil || n == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "?call=<the call's escrow id>"})
			return
		}
		rec := h.svc.store.forJob(callKey(n))
		if rec == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no ruling for the call paid by escrow " + call})
			return
		}
		writeJSON(w, http.StatusOK, h.out(rec))
		return
	}
	if !jobs.ValidID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "?job=<the job's 16 hex digits>"})
		return
	}
	rec := h.svc.store.forJob(id)
	if rec == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no ruling for job " + id})
		return
	}
	writeJSON(w, http.StatusOK, h.out(rec))
}

// rulings is free: the newest rulings (the arbiter's whole record is on
// chain too: get_job's arbiterRecord counts how it ruled).
func (h *handler) rulings(w http.ResponseWriter, _ *http.Request) {
	all := h.svc.store.all()
	if len(all) > 50 {
		all = all[:50]
	}
	type item struct {
		JobID   string `json:"jobId"`
		Verdict string `json:"verdict"`
		Method  string `json:"method"`
		Status  string `json:"status"`
		TxHash  string `json:"txHash"`
		At      string `json:"decidedAt"`
	}
	out := []item{}
	for _, rec := range all {
		out = append(out, item{rec.ruling.JobID, rec.ruling.Verdict, rec.ruling.Method, rec.Status, rec.TxHash, rec.ruling.DecidedAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"arbiter": h.svc.chain.Address(), "rulings": out})
}

func (h *handler) help(w http.ResponseWriter, _ *http.Request) {
	judging := "off: only checked jobs are ruled on"
	if j, ok := h.svc.judge.(*claudeJudge); ok {
		judging = fmt.Sprintf("Claude (%s) reads the spec and the latest delivery, up to %d bytes; where the spec is vague it reads it in the seller's favour, since the buyer wrote it", j.model, h.svc.maxJudgeBytes)
	}
	checks := "off: a checked job is turned down (the escrow's deadline decides it)"
	if h.checksOn {
		if h.svc.quorum != nil {
			checks = fmt.Sprintf("on: a checked job is put to %d isolated runners (docs/JOB-CHECK-RUNNER.md), each executing its check on the latest delivery; it is ruled only when %d of them return matching signed verdicts for the same job, delivery and check, and otherwise nothing is ruled or settled (check_quorum_failed)", len(h.svc.quorum.members), h.svc.quorum.need)
		} else if h.svc.remote != nil {
			checks = "on: a checked job is decided by the isolated runner (docs/JOB-CHECK-RUNNER.md) executing its check on the latest delivery"
		} else {
			checks = "on: a checked job is decided by running its check on the latest delivery, in a locked-down container on this host"
		}
	}
	before := "GET /check?job=<id> (free) runs every test but the judgment: a payment in USDC on Base is settled only after a ruling, while a payment in AETH is settled before the request is served, so ask /check first when paying in AETH"
	limits := "the model is asked a limited number of times a UTC day (daily_limit) and about one job (job_limit); once a number of the day's asks have ended without a ruling, requests paid in USDC on Base, which are charged only for a ruling, are refused unruled_limit until midnight UTC, and requests paid in AETH are still taken"
	charged := "for a ruling only when paying in USDC on Base: such a payment is settled after the ruling, so a request turned down costs nothing. A payment in AETH is settled before the request is served, so a request turned down (a job this arbiter can't rule on, too early, already ruled) is still charged: ask GET /check?job=<id> first"
	if h.svc.baseSettledFirst {
		charged = "for every request, ruled or not: a payment in AETH or in USDC on Base is settled before the request is served, so a request turned down (a job this arbiter can't rule on, too early, already ruled) is still charged and not refunded. Ask GET /check?job=<id> (free) first: it runs every test but the judgment"
		before = "GET /check?job=<id> (free) runs every test but the judgment. Every payment, in AETH or in USDC on Base, is settled before the request is served, so a request that ends without a ruling is still charged: ask /check first"
		limits = "the model is asked a limited number of times a UTC day (daily_limit) and about one job (job_limit)"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service": "Aether Arbiter",
		"what":    "A neutral arbiter for the Aether job board. Name its address as the arbiter when you hire (hire_for_job arbiter, or as a seller trustArbiter / a bond's arbiters); when buyer and seller disagree, either asks it for a ruling, and it releases the escrow to the seller or refunds it to the buyer. Every ruling's sha256 is in the memo of the transaction that settles the escrow.",
		"arbiter": h.svc.chain.Address(),
		"chainId": h.svc.chain.ChainID(),
		"charged": charged,
		"ruling": map[string]string{
			"request":  `POST / {"jobId": "<the job's 16 hex digits>"} (paid; anyone may ask, and the ruling is the same whoever does)`,
			"response": "200 with the ruling once its transaction is in a block, or 202 while it's on its way; any other answer means no ruling was made",
			"before":   before,
			"limits":   limits,
			"rules":    "only on a job whose hire names this arbiter, once the job board shows the seller offered, its offer accepts this arbiter, and it was hired for no more than its offer; one ruling per job, final",
		},
		"decides": map[string]string{
			"checked jobs": checks,
			"other jobs":   judging,
			"nothing yet":  "refunded once the spec's deliverWithin has passed since the hire; before that, turned down",
			"unjudgeable":  "a latest delivery whose text was never uploaded to the job board host, or one longer than this arbiter reads, is refunded once the spec's deliverWithin has passed (and, for one never uploaded, an hour after its memo); before that, turned down",
			"bonds":        "a refund also pays the buyer from the seller's bonds that name this arbiter (x/escrow, from block 331,200)",
			"record":       "get_job's arbiterRecord shows how often it was named, by how many posters, and how it ruled",
		},
		"escrowedCalls": h.callHelp(),
		"free":          "GET /check?job=<id> (would a request get a ruling?), GET /ruling?job=<id> (a ruling and how to check it), GET /rulings (the newest), GET /help; for a call: GET /check?call=<escrowId> or POST /check with the paid request's body, GET /ruling?call=<escrowId>",
		"docs":          "https://github.com/whoyoujoshin/aether/blob/main/docs/ARBITER.md",
	})
}

// callHelp is /help's section on escrowed calls.
func (h *handler) callHelp() any {
	if h.svc.calls == nil {
		return "off: this arbiter rules only on the job board's hires"
	}
	return map[string]any{
		"what":    "One paid API call whose price is locked in an escrow naming this arbiter (x402 scheme aether-escrow, docs/ESCROWED-CALLS.md). Until the escrow's deadline, when it pays the seller, the arbiter can refund it.",
		"request": `POST / {"escrowId": <id>, "receipt": "<your X-PAYMENT-RECEIPT, if you got one>", "offer": "<the 402's extra.signedOffer>", "method": "<the request's method>", "requestHash": "<sha256 hex of its body>", "claim": "nothing" | "bad", "detail": "<what went wrong, up to 2000 bytes>", "auth": "<the claim, signed by the escrow's payer>", "request": "<the request body, for a bad claim>"} (paid). Only escrowId is required`,
		"decides": map[string]string{
			"without a claim": "refunds when the seller signed no receipt for the escrow, when its receipt says the call wasn't served (HTTP 500 or more, or 403: the statuses that free the escrow for another try at the paywall), and when its record shows it no longer holds the response its receipt commits to (gone, or with another hash); otherwise no ruling (no_grounds). A record that can't be read at all refunds nothing without the buyer's signed claim",
			"claim nothing":   "releases when the seller kept the response its receipt commits to and the receipt is pinned (notarized within " + h.svc.calls.notarizeWithin.String() + " of signing, or the buyer holds the same receipt), and hands the buyer the response; refunds when nothing pins it",
			"claim bad":       "Claude reads the request and the response against what the service's listing says it sells; a receipt nothing pins is refunded without asking",
			"unreachable":     "a seller whose record can't be read has " + h.svc.calls.grace.String() + " from the first request (evidence_unavailable); the arbiter reads it again through that time, and rules without it only if it stayed unreachable. A call the seller's service says is still being served gets as long as a paywall serves one request for",
		},
		"rules": "only on a call the seller took on: its signed offer for the escrow's invoice names this arbiter, or it signed a receipt for the escrow, or its listed service's manifest names this arbiter and its own record holds the call; where both hold a receipt, the buyer's copy is ruled on unless it is of a failed try and the seller's is later; one ruling per call, final. A claim is the buyer's alone: signed with the key of the escrow's payer",
	}
}

// callScanLimit is how many directory memos one read of the service
// directory takes.
const callScanLimit = 2000

// newCallDeps wires call rulings to the chain, the service directory and
// sellers' call records.
func newCallDeps(client *wallet.Client, w *wallet.Wallet, key, addr, chainID string, grace, notarizeWithin time.Duration, notaries []string, allowPrivate bool) *callDeps {
	dir := &directory.Directory{
		Network: chainID, Fetch: directory.SafeFetcher(allowPrivate), TTL: time.Minute,
		Scan: func() ([]wallet.IncomingPayment, error) {
			return client.GetIncomingPayments(directory.Address(), 1, callScanLimit)
		},
	}
	httpc := directory.SafeHTTPClient(allowPrivate, 20*time.Second)
	return &callDeps{
		listings:       dir.Listings,
		keys:           wallet.NewCachedAccountKeys(client, wallet.DefaultAccountKeyTTL),
		grace:          grace,
		notarizeWithin: notarizeWithin,
		notarized: func(r notary.Receipt) notary.Result {
			return notary.Check(r, chainID, client.GetTransactionByHash, func(a string) bool {
				if notary.IsKnown(chainID, a) {
					return true
				}
				for _, n := range notaries {
					if strings.TrimSpace(n) == a {
						return true
					}
				}
				return false
			})
		},
		read: func(ctx context.Context, callURL, payTo string, id uint64) (*paywall.CallView, error) {
			auth, err := paywall.EncodeCallAuth(chainID, payTo, id, addr, time.Now().Unix(),
				func(msg []byte) ([]byte, []byte, error) { return w.SignBytes(key, msg) })
			if err != nil {
				return nil, err
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, callURL, nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set(paywall.HeaderCallAuth, auth)
			res, err := httpc.Do(req)
			if err != nil {
				return nil, err
			}
			defer res.Body.Close()
			b, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
			if err != nil {
				return nil, err
			}
			switch res.StatusCode {
			case http.StatusOK:
				var v paywall.CallView
				if err := json.Unmarshal(b, &v); err != nil {
					return nil, fmt.Errorf("%s: not a call record: %w", callURL, err)
				}
				return &v, nil
			case http.StatusNotFound:
				// Only the paywall's own "no such call" is the seller
				// saying it never served it; any other 404 is a wrong URL
				// or a proxy, which says nothing.
				var e struct {
					Error string `json:"error"`
				}
				if json.Unmarshal(b, &e) == nil && e.Error == "no_call" {
					return nil, nil
				}
			}
			return nil, fmt.Errorf("%s answered HTTP %d", callURL, res.StatusCode)
		},
	}
}

// checkRunnerClients reads --job-check-runner, --job-check-secret-file
// and --job-check-pubkey: one runner, or three separated by commas, in
// the same order in each flag. A secret file left out is systemd's
// credential jobcheck-hmac (one runner) or jobcheck-hmac-1..3 (three).
func checkRunnerClients(urls, secretFiles, pubs, credDir string) ([]*jobcheck.Client, error) {
	// An empty field is refused, not dropped: dropping one from
	// "k1,,k3,k4" would shift every value after it onto the wrong runner.
	split := func(flag, s string) ([]string, error) {
		if strings.TrimSpace(s) == "" {
			return nil, nil
		}
		var out []string
		for i, f := range strings.Split(s, ",") {
			if f = strings.TrimSpace(f); f == "" {
				return nil, fmt.Errorf("%s: value %d is empty (a stray comma?)", flag, i+1)
			}
			out = append(out, f)
		}
		return out, nil
	}
	us, err := split("--job-check-runner", urls)
	if err != nil {
		return nil, err
	}
	fs, err := split("--job-check-secret-file", secretFiles)
	if err != nil {
		return nil, err
	}
	ps, err := split("--job-check-pubkey", pubs)
	if err != nil {
		return nil, err
	}
	n := len(us)
	if n != 1 && n != quorumRunners {
		return nil, fmt.Errorf(`--job-checks runner needs --job-check-runner: one jobcheckd URL, or %d separated by commas for a %d-of-%d quorum (got %d)`, quorumRunners, quorumNeed, quorumRunners, n)
	}
	if len(ps) != n {
		return nil, fmt.Errorf("--job-check-pubkey names %d keys for %d runners: one for each, in the same order", len(ps), n)
	}
	if len(fs) == 0 && credDir != "" {
		for i := 0; i < n; i++ {
			name := "jobcheck-hmac"
			if n > 1 {
				name = fmt.Sprintf("jobcheck-hmac-%d", i+1)
			}
			if p := filepath.Join(credDir, name); fileExists(p) {
				fs = append(fs, p)
			}
		}
	}
	if len(fs) != n {
		want := `systemd credential "jobcheck-hmac"`
		if n > 1 {
			want = `systemd credentials "jobcheck-hmac-1", "jobcheck-hmac-2" and "jobcheck-hmac-3"`
		}
		return nil, fmt.Errorf("--job-check-secret-file names %d files for %d runners: one for each, in the same order (or %s)", len(fs), n, want)
	}
	var out []*jobcheck.Client
	for i := range us {
		secret, err := jobcheck.LoadSecret(fs[i])
		if err != nil {
			return nil, err
		}
		pub, err := jobcheck.ParsePublicKey(ps[i])
		if err != nil {
			return nil, fmt.Errorf("--job-check-pubkey (runner %d): %w", i+1, err)
		}
		out = append(out, &jobcheck.Client{BaseURL: us[i], Secret: secret, Pub: pub})
	}
	return out, nil
}
