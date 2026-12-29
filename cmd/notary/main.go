// Command notary is Aether's notary (docs/NOTARY.md): it takes SHA-256
// hashes, gathers them for a few seconds into a Merkle tree, and writes
// the tree's root on aether-1 in the memo of a 1 uaeth send from its own
// account to itself. Each hash gets a receipt anyone can check against the
// chain without trusting this server.
//
// It runs behind cmd/paywall, which charges for POST / (notarize) and
// passes /help, /receipt and /verify through free (--free):
//
//	AETHER_KEYRING_PASSPHRASE_FILE=/run/credentials/.../keyring \
//	notary --listen 127.0.0.1:8501 --grpc localhost:9190 \
//	  --keyring-dir /var/lib/aether-notary/keyring --key notary \
//	  --dir /var/lib/aether-notary/state --public-url https://explorer.aethchain.org/svc/notary
//
// It holds a key, unlike the other paid services: only enough AETH for
// fees (about 41 uaeth a batch), in an encrypted file keyring.
//
//	notary init-key --keyring-dir DIR --key notary
//
// makes that key (its words are never shown: if it's lost, make a new one
// and fund it; old receipts still check against the old address).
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
	"strings"
	"syscall"
	"time"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/wallet"
)

func init() { app.SetAddressPrefixes() }

// sendGas is the anchoring send's gas limit (a send uses ~157-214k).
const sendGas = 400_000

func main() {
	useCredential()
	if len(os.Args) > 1 && os.Args[1] == "init-key" {
		initKey(os.Args[2:])
		return
	}
	listen := flag.String("listen", "127.0.0.1:8501", "address to serve on (loopback: the paywall is in front)")
	grpcEndpoint := flag.String("grpc", "localhost:9190", "node gRPC endpoint")
	chainID := flag.String("chain-id", "aether-1", "chain ID")
	keyringDir := flag.String("keyring-dir", "", "keyring directory holding --key")
	keyringBackend := flag.String("keyring-backend", "file", "keyring backend (file: encrypted, opened with $"+wallet.KeyringPassphraseFileEnv+")")
	key := flag.String("key", "notary", "keyring account the notary sends from")
	dir := flag.String("dir", "", "state directory (pending hashes and batches)")
	publicURL := flag.String("public-url", "", "the notary's public URL (the paywall's --public-url), for receipt links")
	interval := flag.Duration("interval", 5*time.Second, "how often a batch is cut and checked")
	maxBatch := flag.Int("max-batch", 4096, "most hashes in one batch")
	maxPending := flag.Int("max-pending", 50_000, "most hashes held before they're in a batch; past it, requests get 503")
	wait := flag.Duration("wait", 30*time.Second, "how long a notarize request waits for its receipt before answering 202 with a link")
	feeSetting := wallet.FeeFlags(flag.CommandLine)
	flag.Parse()
	if *keyringDir == "" || *dir == "" {
		log.Fatal("--keyring-dir and --dir are required")
	}
	if err := feeSetting.Validate(); err != nil {
		log.Fatal(err)
	}
	w := openWallet(*keyringBackend, *keyringDir)
	acc, err := w.GetAccount(*key)
	if err != nil {
		log.Fatalf("--key %q: %v (make it with: notary init-key)", *key, err)
	}
	client, err := wallet.NewClient(*grpcEndpoint)
	if err != nil {
		log.Fatalf("connecting to %s: %v", *grpcEndpoint, err)
	}
	defer client.Close()
	c := &walletChain{w: w, c: client, key: *key, addr: acc.Address, chainID: *chainID, fee: *feeSetting}
	svc, err := newService(c, store{dir: *dir}, *maxBatch, *maxPending)
	if err != nil {
		log.Fatalf("loading %s: %v", *dir, err)
	}
	if _, _, err := client.GetAccountInfo(acc.Address); err != nil {
		log.Printf("warning: %s isn't on chain yet (%v): fund it before anything can be anchored", acc.Address, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go svc.run(ctx, *interval)

	h := &handler{svc: svc, wait: *wait, publicURL: strings.TrimRight(*publicURL, "/"), verifySlots: make(chan struct{}, 4)}
	srv := &http.Server{Addr: *listen, Handler: h.routes(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Printf("notary %s on %s, anchoring every %s through %s", acc.Address, *listen, *interval, *grpcEndpoint)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// useCredential points the keyring at systemd's credential "keyring"
// (LoadCredentialEncrypted=keyring:...) when no passphrase file is named,
// so a unit or a systemd-run needs no Environment= line.
func useCredential() {
	if os.Getenv(wallet.KeyringPassphraseFileEnv) != "" {
		return
	}
	if d := os.Getenv("CREDENTIALS_DIRECTORY"); d != "" {
		if p := filepath.Join(d, "keyring"); fileExists(p) {
			_ = os.Setenv(wallet.KeyringPassphraseFileEnv, p)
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

// initKey makes the notary's key and prints only its address.
func initKey(args []string) {
	fs := flag.NewFlagSet("init-key", flag.ExitOnError)
	keyringDir := fs.String("keyring-dir", "", "keyring directory to make it in")
	keyringBackend := fs.String("keyring-backend", "file", "keyring backend (file: encrypted, with the passphrase in $"+wallet.KeyringPassphraseFileEnv+")")
	key := fs.String("key", "notary", "name of the key")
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
			fmt.Printf("Notary key %q: %s (already there)\n", acc.Name, acc.Address)
			return
		}
		log.Fatalf("%q already exists: %s", *key, acc.Address)
	}
	acc, _, err := w.CreateAccount(*key)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Notary key %q: %s\n", acc.Name, acc.Address)
	fmt.Println("Its words aren't shown: it only ever holds fee money. If it's lost, make a new one;")
	fmt.Println("receipts it signed still check against this address. Open and fund it before starting the notary.")
}

// walletChain is chain over a node's gRPC with the notary's key.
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

func (c *walletChain) Sign(ctx context.Context, memo string, timeout uint64) (signedTx, error) {
	number, sequence, err := c.c.GetAccountInfo(c.addr)
	if err != nil {
		return signedTx{}, fmt.Errorf("reading %s: %w", c.addr, err)
	}
	fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	fees, err := c.c.Fee(fctx, c.fee, sendGas, wallet.BaseDenom)
	cancel()
	if err != nil {
		return signedTx{}, err
	}
	signed, err := c.w.BuildAndSignSendTx(c.key, c.addr, c.addr,
		sdk.NewCoins(sdk.NewCoin(wallet.BaseDenom, math.NewInt(1))),
		wallet.TxParams{ChainID: c.chainID, AccountNumber: number, Sequence: sequence, GasLimit: sendGas, Fees: fees, Memo: memo, TimeoutHeight: timeout})
	if err != nil {
		return signedTx{}, err
	}
	return signedTx{Hash: wallet.TxHash(signed), raw: signed}, nil
}

func (c *walletChain) Broadcast(_ context.Context, tx signedTx) (uint32, string, error) {
	res, err := c.c.BroadcastTx(tx.raw.(wallet.SignedTx))
	if err != nil {
		return 0, "", err
	}
	return res.Code, res.RawLog, nil
}

func (c *walletChain) Tx(_ context.Context, hash string) (*wallet.TransactionDetail, error) {
	return c.c.GetTransactionByHash(hash)
}

// --- HTTP ---

type handler struct {
	svc         *service
	wait        time.Duration
	publicURL   string
	verifySlots chan struct{}
}

func (h *handler) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", h.notarize)
	mux.HandleFunc("GET /receipt", h.receipt)
	mux.HandleFunc("POST /verify", h.verify)
	mux.HandleFunc("GET /help", h.help)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// request is a notarize request: the JSON body of a POST, or the query
// of a GET.
type request struct {
	Hash  string `json:"hash"`
	Agent string `json:"agent,omitempty"`
}

type notarizeResponse struct {
	Status     string          `json:"status"`
	Hash       string          `json:"hash"`
	Agent      string          `json:"agent,omitempty"`
	Leaf       string          `json:"leaf"`
	Receipt    *notary.Receipt `json:"receipt,omitempty"`
	ReceiptURL string          `json:"receiptUrl,omitempty"`
	Next       string          `json:"next,omitempty"`
}

func (h *handler) parse(r *http.Request) (notary.Hash, string, error) {
	var req request
	switch r.Method {
	case http.MethodPost:
		body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil {
			return notary.Hash{}, "", err
		}
		if err := json.Unmarshal(body, &req); err != nil {
			return notary.Hash{}, "", errors.New(`the body is JSON: {"hash": "<64 hex digits of SHA-256>", "agent": "<optional, e.g. 8453:1237117>"}`)
		}
	case http.MethodGet:
		req.Hash, req.Agent = r.URL.Query().Get("hash"), r.URL.Query().Get("agent")
	default:
		return notary.Hash{}, "", errors.New("POST a JSON body or GET with ?hash=")
	}
	hash, err := notary.ParseHash(strings.TrimSpace(req.Hash))
	if err != nil {
		return notary.Hash{}, "", err
	}
	if err := notary.CheckAgent(req.Agent); err != nil {
		return notary.Hash{}, "", err
	}
	return hash, req.Agent, nil
}

func (h *handler) receiptURL(hash notary.Hash, agent string) string {
	q := url.Values{"hash": {fmt.Sprintf("%x", hash)}}
	if agent != "" {
		q.Set("agent", agent)
	}
	return h.publicURL + "/receipt?" + q.Encode()
}

// notarize is the paid request.
func (h *handler) notarize(w http.ResponseWriter, r *http.Request) {
	hash, agent, err := h.parse(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	l, err := h.svc.add(hash, agent)
	switch {
	case errors.Is(err, errFull):
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		log.Printf("storing a hash: %v", err)
		writeError(w, http.StatusInternalServerError, "couldn't store the hash; nothing was taken")
		return
	}
	out := notarizeResponse{Hash: fmt.Sprintf("%x", hash), Agent: agent, Leaf: fmt.Sprintf("%x", l), ReceiptURL: h.receiptURL(hash, agent)}
	st, rc := h.svc.wait(r.Context(), l, h.wait)
	out.Status, out.Receipt = st, rc
	if st == "anchored" {
		out.Next = "keep the receipt: anyone can check it against aether-1 (POST it to /verify, or follow docs/NOTARY.md)"
		writeJSON(w, http.StatusOK, out)
		return
	}
	out.Next = "taken and stored; it's anchored with the next batch. Fetch receiptUrl (free) in a few seconds"
	writeJSON(w, http.StatusAccepted, out)
}

// maxReceiptsPerLookup is the most receipts one GET /receipt answers with.
// A hash can be notarized under any number of agent labels, and each
// receipt walks its whole batch, so a free lookup is bounded: past it the
// answer says how many were left out, and ?agent= names the one wanted.
const maxReceiptsPerLookup = 16

// receipt is free: the receipts for a hash, at most maxReceiptsPerLookup
// (with ?agent=, only that leaf's).
func (h *handler) receipt(w http.ResponseWriter, r *http.Request) {
	hash, err := notary.ParseHash(strings.TrimSpace(r.URL.Query().Get("hash")))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	leaves := h.svc.leavesOf(hash)
	if _, ok := r.URL.Query()["agent"]; ok {
		agent := r.URL.Query().Get("agent")
		if err := notary.CheckAgent(agent); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		leaves = []notary.Hash{notary.Leaf(hash, agent)}
	}
	type item struct {
		Status  string          `json:"status"`
		Leaf    string          `json:"leaf"`
		Receipt *notary.Receipt `json:"receipt,omitempty"`
	}
	out := struct {
		Hash     string `json:"hash"`
		Receipts []item `json:"receipts"`
		// More is how many of the hash's receipts were left out, and Next
		// how to get one of them.
		More int    `json:"more,omitempty"`
		Next string `json:"next,omitempty"`
	}{Hash: fmt.Sprintf("%x", hash), Receipts: []item{}}
	if len(leaves) > maxReceiptsPerLookup {
		out.More = len(leaves) - maxReceiptsPerLookup
		out.Next = "this hash was notarized under more agent labels than one answer lists; add &agent=<label> for that label's receipt"
		leaves = leaves[:maxReceiptsPerLookup]
	}
	for _, l := range leaves {
		st, rc, _ := h.svc.status(l)
		if st == "unknown" {
			continue
		}
		out.Receipts = append(out.Receipts, item{Status: st, Leaf: fmt.Sprintf("%x", l), Receipt: rc})
	}
	if len(out.Receipts) == 0 {
		writeJSON(w, http.StatusNotFound, out)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// verify is free: a receipt, as notarize or /receipt gave it, checked
// against the chain.
func (h *handler) verify(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var rc notary.Receipt
	var wrapped struct {
		Receipt *notary.Receipt `json:"receipt"`
	}
	if json.Unmarshal(body, &wrapped) == nil && wrapped.Receipt != nil {
		rc = *wrapped.Receipt
	} else if err := json.Unmarshal(body, &rc); err != nil {
		writeError(w, http.StatusBadRequest, "POST a receipt as JSON")
		return
	}
	select {
	case h.verifySlots <- struct{}{}:
		defer func() { <-h.verifySlots }()
	default:
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "busy checking other receipts; try again shortly")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, h.svc.verify(ctx, rc))
}

func (h *handler) help(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"service": "Aether notary",
		"what":    "Proves a SHA-256 hash existed by a block of aether-1: it's put in a Merkle tree whose root is written on chain in the memo of a send from the notary's account to itself. The notary sees only the hash, never the content. It proves when the hash existed, not that the content is true.",
		"notary":  h.svc.chain.Address(),
		"chainId": h.svc.chain.ChainID(),
		"notarize": map[string]string{
			"request":  `POST / {"hash": "<64 hex digits: SHA-256 of your content>", "agent": "<optional, e.g. 8453:1237117 or aether1...>"} (paid), or GET /?hash=...&agent=...`,
			"response": "200 with the receipt once the batch is in a block (usually under 15 s), or 202 with receiptUrl to fetch it from",
		},
		"receipt": "GET /receipt?hash=<hex>[&agent=...] (free)",
		"verify":  "POST /verify with a receipt (free): checks its Merkle path, and that the root is in the memo of a successful send from the notary to itself at its height",
		"leaf":    "SHA-256(0x00 || hash || agent); interior nodes SHA-256(0x01 || left || right) (RFC 6962); memo notary:v1:<root>:<leaves>",
		"docs":    "https://github.com/whoyoujoshin/aether/blob/main/docs/NOTARY.md",
	})
}
