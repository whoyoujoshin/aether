// Command payoutd lets mining pool software pay Aether miners the way it
// pays other merge-mined coins: it answers the part of Bitcoin Core's
// wallet JSON-RPC a pool's payout loop calls (sendmany, sendtoaddress,
// getbalance, gettransaction, validateaddress, ...) for one Aether
// account, and turns each sendmany into one MsgMultiSend signed with that
// account's ML-DSA-44 key. docs/PAYOUTD.md.
//
// Make the payout key (its words are never shown), fund it, then run:
//
//	payoutd init-key --keyring-dir DIR
//	payoutd --keyring-dir DIR --ledger FILE --rpc-auth-file FILE \
//	        --max-per-send "500 AETH" --max-per-day "5000 AETH"
//
// The keyring is an encrypted file keyring opened from
// $AETHER_KEYRING_PASSPHRASE_FILE (or systemd's credential "keyring").
// The RPC listens on loopback only unless --allow-remote is given.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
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
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
)

const (
	// probeGas is the gas limit of the unsent copy simulated to measure
	// a send's gas.
	probeGas = 20_000_000
	// defaultMaxGas bounds one send's gas limit.
	defaultMaxGas = 10_000_000
)

func main() {
	app.SetAddressPrefixes()
	useCredential()
	if len(os.Args) > 1 && os.Args[1] == "init-key" {
		initKey(os.Args[2:])
		return
	}
	listen := flag.String("listen", "127.0.0.1:8337", "address the JSON-RPC listens on")
	allowRemote := flag.Bool("allow-remote", false, "allow --listen on an address other than loopback (put TLS or a private network in front: Basic auth travels in the clear)")
	grpcEndpoint := flag.String("grpc", "localhost:9090", "node gRPC endpoint")
	chainID := flag.String("chain-id", "aether-1", "chain ID")
	keyringDir := flag.String("keyring-dir", "", "keyring directory holding --key")
	keyringBackend := flag.String("keyring-backend", "file", "keyring backend (file: encrypted, opened with $"+wallet.KeyringPassphraseFileEnv+")")
	key := flag.String("key", "payout", "keyring account payouts are sent from")
	ledgerPath := flag.String("ledger", "", "file recording every send (required; keep it: it is what stops a retried sendmany paying twice)")
	authFile := flag.String("rpc-auth-file", "", "file holding user:password for the JSON-RPC's Basic auth (required, 0600)")
	maxPerSend := flag.String("max-per-send", "", `most one send may pay in all, e.g. "500 AETH" (required)`)
	maxPerDay := flag.String("max-per-day", "", `most all sends may pay in a UTC day, e.g. "5000 AETH" (required)`)
	maxRecipients := flag.Int("max-recipients", 200, "most recipients in one send (each adds gas)")
	maxGas := flag.Uint64("max-gas", defaultMaxGas, "highest gas limit one send may take")
	dedupe := flag.Duration("dedupe-window", 30*time.Minute, "a sendmany repeating one made within this long returns that one's txid instead of paying again (one still waiting for a block always does)")
	timeoutBlocks := flag.Uint64("timeout-blocks", 100, "blocks a send may wait to be included; after that it can't land and a retry pays again")
	allowTestKeyring := flag.Bool("allow-test-keyring", false, "allow --keyring-backend test (devnets only: its keys sit unencrypted on disk)")
	feeSetting := wallet.FeeFlags(flag.CommandLine)
	flag.Parse()

	if *keyringDir == "" || *ledgerPath == "" || *authFile == "" || *maxPerSend == "" || *maxPerDay == "" {
		log.Fatal("--keyring-dir, --ledger, --rpc-auth-file, --max-per-send and --max-per-day are required")
	}
	if *keyringBackend != "file" && !*allowTestKeyring {
		log.Fatalf("--keyring-backend %s keeps the payout key unencrypted; use file (or --allow-test-keyring on a devnet)", *keyringBackend)
	}
	if err := feeSetting.Validate(); err != nil {
		log.Fatal(err)
	}
	if err := checkListen(*listen, *allowRemote); err != nil {
		log.Fatal(err)
	}
	user, pass, err := readAuth(*authFile)
	if err != nil {
		log.Fatal(err)
	}
	perSend, err := wallet.ParseAmount(*maxPerSend)
	if err != nil {
		log.Fatalf("--max-per-send: %v", err)
	}
	perDay, err := wallet.ParseAmount(*maxPerDay)
	if err != nil {
		log.Fatalf("--max-per-day: %v", err)
	}
	if *maxRecipients < 1 {
		log.Fatal("--max-recipients must be at least 1")
	}

	w := openWallet(*keyringBackend, *keyringDir)
	acc, err := w.GetAccount(*key)
	if err != nil {
		log.Fatalf("--key %q: %v (make it with: payoutd init-key)", *key, err)
	}
	client, err := wallet.NewClient(*grpcEndpoint)
	if err != nil {
		log.Fatalf("connecting to %s: %v", *grpcEndpoint, err)
	}
	defer client.Close()
	led, err := openLedger(*ledgerPath)
	if err != nil {
		log.Fatalf("--ledger: %v", err)
	}
	c := &walletChain{w: w, c: client, key: *key, addr: acc.Address, chainID: *chainID, fee: *feeSetting, maxGas: *maxGas}
	p := &payer{chain: c, ledger: led, now: time.Now, limits: limits{
		MaxPerSend: perSend, MaxPerDay: perDay, MaxRecipients: *maxRecipients, DedupeWindow: *dedupe, TimeoutBlocks: *timeoutBlocks,
	}}
	if _, _, err := client.GetAccountInfo(acc.Address); err != nil {
		log.Printf("warning: %s isn't on chain yet (%v): fund it before sending", acc.Address, err)
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           &rpcServer{payer: p, chainID: *chainID, user: user, pass: pass, timeout: 2 * time.Minute},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      3 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Printf("payoutd: paying from %s on %s through %s; JSON-RPC on %s; caps %s AETH a send, %s AETH a day, %d recipients",
		acc.Address, *chainID, *grpcEndpoint, *listen, formatCoins(perSend), formatCoins(perDay), *maxRecipients)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// checkListen refuses a non-loopback address unless allowed.
func checkListen(addr string, allowRemote bool) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("--listen %q: %v", addr, err)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	if !allowRemote {
		return fmt.Errorf("--listen %s isn't loopback: the JSON-RPC moves money with Basic auth, so keep it on 127.0.0.1 (or pass --allow-remote behind TLS or a private network)", addr)
	}
	return nil
}

// readAuth reads user:password from a file only its owner can read.
func readAuth(path string) (string, string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", "", fmt.Errorf("--rpc-auth-file: %v", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", "", fmt.Errorf("--rpc-auth-file %s is readable by others (%v); chmod 600 it", path, info.Mode().Perm())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("--rpc-auth-file: %v", err)
	}
	line := strings.TrimRight(string(b), "\r\n")
	user, pass, ok := strings.Cut(line, ":")
	if !ok || user == "" || len(pass) < 16 || strings.ContainsAny(line, "\r\n") {
		return "", "", fmt.Errorf("--rpc-auth-file %s: want one line user:password, with a password of at least 16 characters", path)
	}
	return user, pass, nil
}

// useCredential points the keyring at systemd's credential "keyring"
// (LoadCredentialEncrypted=keyring:...) when no passphrase file is named.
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

// initKey makes the payout key and prints only its address.
func initKey(args []string) {
	fs := flag.NewFlagSet("init-key", flag.ExitOnError)
	keyringDir := fs.String("keyring-dir", "", "keyring directory to make it in")
	keyringBackend := fs.String("keyring-backend", "file", "keyring backend (file: encrypted, with the passphrase in $"+wallet.KeyringPassphraseFileEnv+")")
	key := fs.String("key", "payout", "name of the key")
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
			fmt.Printf("Payout key %q: %s (already there)\n", acc.Name, acc.Address)
			return
		}
		log.Fatalf("%q already exists: %s", *key, acc.Address)
	}
	acc, _, err := w.CreateAccount(*key)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Payout key %q: %s\n", acc.Name, acc.Address)
	fmt.Println("Its words aren't shown. Keep it a hot wallet: fund it with about a day of payouts at a time,")
	fmt.Println("and back up the keyring directory with its passphrase. Open the account by sending it AETH before starting payoutd.")
}

// walletChain is chain over a node's gRPC with the payout key.
type walletChain struct {
	w       *wallet.Wallet
	c       *wallet.Client
	key     string
	addr    string
	chainID string
	fee     wallet.FeeSetting
	maxGas  uint64
}

func (c *walletChain) Address() string { return c.addr }

func (c *walletChain) Height(context.Context) (int64, error) { return c.c.GetLatestHeight() }

func (c *walletChain) Balance(context.Context) (math.Int, error) {
	coins, err := c.c.GetBalance(c.addr)
	if err != nil {
		return math.Int{}, err
	}
	return coins.AmountOf(wallet.BaseDenom), nil
}

func (c *walletChain) Account(context.Context) (uint64, uint64, error) {
	return c.c.GetAccountInfo(c.addr)
}

// multiSend is one MsgMultiSend from the payout account to outs.
func multiSend(from string, outs []payout) *banktypes.MsgMultiSend {
	total := math.ZeroInt()
	outputs := make([]banktypes.Output, len(outs))
	for i, o := range outs {
		total = total.Add(o.Amount)
		outputs[i] = banktypes.NewOutput(sdk.MustAccAddressFromBech32(o.Address), sdk.NewCoins(sdk.NewCoin(wallet.BaseDenom, o.Amount)))
	}
	return &banktypes.MsgMultiSend{
		Inputs:  []banktypes.Input{banktypes.NewInput(sdk.MustAccAddressFromBech32(from), sdk.NewCoins(sdk.NewCoin(wallet.BaseDenom, total)))},
		Outputs: outputs,
	}
}

func (c *walletChain) Sign(ctx context.Context, outs []payout, number, sequence, timeout uint64, memo string) (signedTx, error) {
	msg := multiSend(c.addr, outs)
	params := wallet.TxParams{ChainID: c.chainID, AccountNumber: number, Sequence: sequence, GasLimit: probeGas, Memo: memo, TimeoutHeight: timeout}
	probe, err := c.w.BuildAndSignMsgTx(c.key, msg, params)
	if err != nil {
		return signedTx{}, err
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	used, err := c.c.Simulate(sctx, probe.Bytes)
	cancel()
	if err != nil {
		return signedTx{}, fmt.Errorf("simulating the send: %w", err)
	}
	gas := used*13/10 + 20_000
	if gas > c.maxGas {
		return signedTx{}, fmt.Errorf("the send needs about %d gas, over --max-gas %d: send to fewer recipients at once", gas, c.maxGas)
	}
	fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	fees, err := c.c.Fee(fctx, c.fee, gas, wallet.BaseDenom)
	cancel()
	if err != nil {
		return signedTx{}, err
	}
	params.GasLimit, params.Fees = gas, fees
	signed, err := c.w.BuildAndSignMsgTx(c.key, msg, params)
	if err != nil {
		return signedTx{}, err
	}
	return signedTx{Hash: wallet.TxHash(signed), Fee: fees.AmountOf(wallet.BaseDenom), raw: signed}, nil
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
