// cmd/x402gateway is the Aether x402 Gateway: a multi-tenant reverse
// proxy that puts any HTTP or MCP upstream behind Aether's x402
// payment challenge (AETH and/or USDC on Base), with a management API,
// SQLite analytics, and a public catalog.
//
//	go run ./cmd/x402gateway --dry-run --allow-private --seed-demo \
//	    --listen 127.0.0.1:8408 --data ./x402gateway-data
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/internal/x402gateway"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

func main() {
	app.SetAddressPrefixes()

	listen := flag.String("listen", "127.0.0.1:8408", "address to serve on")
	metricsListen := flag.String("metrics-listen", "127.0.0.1:9108", "loopback address for /metrics; empty disables the metrics listener")
	dataDir := flag.String("data", "./x402gateway-data", "directory for the SQLite ledger and encryption key")
	publicURL := flag.String("public-url", "", "URL clients reach paid /g/ endpoints at, e.g. https://pay.example")
	webDir := flag.String("web-dir", "", "optional path to x402gateway-web's built assets (same role as explorer --static)")
	staticDir := flag.String("static", "", "alias of --web-dir")
	grpcEndpoint := flag.String("grpc", "localhost:9090", "node gRPC endpoint used to verify AETH payments")
	chainID := flag.String("chain-id", "aether-1", "chain ID AETH payments must be on")
	dryRun := flag.Bool("dry-run", false, "sandbox payment verifier: accept dry-run PAYMENT-SIGNATURE payloads, no chain")
	allowPrivate := flag.Bool("allow-private", false, "allow upstreams on loopback/private addresses (local dev and tests)")
	adminKeyFile := flag.String("admin-key-file", "", "file holding the operator bearer token; CREDENTIALS_DIRECTORY/admin-key is used when this is empty")
	gatewayHost := flag.String("gateway-host", "", "Host header for /g/; pair with --console-host so seller responses cannot reach the console origin")
	consoleHost := flag.String("console-host", "", "Host header for the developer console and management API")
	maxBody := flag.Int64("max-body", 1<<20, "maximum request body in bytes")
	maxConcurrent := flag.Int("max-concurrent", 64, "most /g/ requests handled at once; more get 503")
	baseNetwork := flag.String("base-network", "base", `"base" or "base-sepolia"`)
	baseFacilitator := flag.String("base-facilitator", "", "facilitator for Base USDC (default: Coinbase's on base, x402.org on base-sepolia)")
	cdpKeyFile := flag.String("cdp-key-file", "", "Coinbase Developer Platform API key file for this gateway only; do not reuse another service's CDP key")
	seedDemo := flag.Bool("seed-demo", false, "register a demo echo endpoint (needs --dry-run and --allow-private)")
	uptoKey := flag.String("upto-key", "", "optional: offer x402 v2 upto (batched pull vouchers). Keyring account grants are made to")
	uptoLedger := flag.String("upto-ledger", "", "upto voucher ledger file (required with --upto-key)")
	uptoPayTo := flag.String("upto-pay-to", "", "address upto settlements pay (required with --upto-key)")
	uptoMax := flag.String("upto-max-amount", "1000000", "upto session cap in uaeth")
	keyringDir := flag.String("keyring-dir", "", "keyring directory holding --upto-key")
	flag.Parse()

	if *webDir == "" {
		*webDir = *staticDir
	}
	if *dryRun && !*allowPrivate && !listenLoopback(*listen) {
		log.Fatal("--dry-run requires a loopback --listen or --allow-private")
	}
	if err := checkPublicFlags(*dryRun, *allowPrivate, *publicURL, *gatewayHost, *consoleHost); err != nil {
		log.Fatal(err)
	}
	adminKey, err := loadAdminKey(*adminKeyFile)
	if err != nil {
		log.Fatal(err)
	}
	if *cdpKeyFile == "" {
		*cdpKeyFile = credentialFile("cdp-key")
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		log.Fatal(err)
	}
	secret, err := x402gateway.LoadOrCreateSecret(filepath.Join(*dataDir, "secret.key"))
	if err != nil {
		log.Fatal(err)
	}
	store, err := x402gateway.OpenStore(filepath.Join(*dataDir, "gateway.db"), secret)
	if err != nil {
		log.Fatal(err)
	}
	defer store.Close()

	pay := x402gateway.PayConfig{ChainID: *chainID, DryRun: *dryRun}
	evmNet, ok := x402.EVMNetworkByName(*baseNetwork)
	if !ok {
		log.Fatalf("--base-network must be base or base-sepolia")
	}
	pay.BaseNetwork = evmNet

	var accountKeys wallet.AccountKeys
	var nodePing func() error
	claimsDir := ""
	if !*dryRun {
		client, err := wallet.NewClient(*grpcEndpoint)
		if err != nil {
			log.Fatalf("gRPC %s: %v", *grpcEndpoint, err)
		}
		defer client.Close()
		accountKeys = wallet.NewCachedAccountKeys(client, wallet.DefaultAccountKeyTTL)
		pay.Lookup = client.GetTransactionByHash
		nodePing = func() error {
			_, err := client.GetLatestHeight()
			return err
		}
		facAETH := x402.NewFacilitator(*chainID, x402.NodeChain{Client: client})
		claimsDir = filepath.Join(*dataDir, "settlement-claims")
		claims, err := x402.OpenFileClaims(claimsDir)
		if err != nil {
			log.Fatal(err)
		}
		if err := x402gateway.ProbeDir(claimsDir); err != nil {
			log.Fatalf("settlement-claims directory is not writable: %v", err)
		}
		facAETH.Claims = claims
		pay.AETH = facAETH
		facURL := *baseFacilitator
		if facURL == "" {
			facURL = x402.CDPFacilitatorURL
			if evmNet == x402.NetworkBaseSepolia {
				facURL = x402.PublicTestFacilitatorURL
			}
		}
		fac := &x402.RemoteFacilitator{URL: facURL, HTTP: &http.Client{Timeout: 90 * time.Second}}
		if *cdpKeyFile != "" {
			key, err := x402.LoadCDPKey(*cdpKeyFile)
			if err != nil {
				log.Fatalf("--cdp-key-file: %v", err)
			}
			fac.Authorize = key.Authorize
		} else if facURL == x402.CDPFacilitatorURL {
			log.Printf("x402gateway: Base USDC needs --cdp-key-file for Coinbase's facilitator; Base payments will fail until it is set")
		}
		pay.EVM = fac
	}
	if *uptoKey != "" {
		if *dryRun {
			log.Fatal("--upto-key cannot be used with --dry-run")
		}
		if *uptoLedger == "" || *uptoPayTo == "" || *keyringDir == "" {
			log.Fatal("--upto-key needs --upto-ledger, --upto-pay-to and --keyring-dir")
		}
		uptoStore, err := x402.OpenFileUptoStore(*uptoLedger)
		if err != nil {
			log.Fatal(err)
		}
		registry := codectypes.NewInterfaceRegistry()
		mldsa.RegisterInterfaces(registry)
		w, err := wallet.NewWallet("aetherd", "test", *keyringDir, codec.NewProtoCodec(registry))
		if err != nil {
			log.Fatalf("opening upto keyring: %v", err)
		}
		acc, err := w.GetAccount(*uptoKey)
		if err != nil {
			log.Fatalf("--upto-key %q: %v", *uptoKey, err)
		}
		maxAmt, ok := math.NewIntFromString(*uptoMax)
		if !ok || !maxAmt.IsPositive() {
			log.Fatalf("invalid --upto-max-amount %q", *uptoMax)
		}
		client, err := wallet.NewClient(*grpcEndpoint)
		if err != nil {
			log.Fatalf("gRPC %s: %v", *grpcEndpoint, err)
		}
		collector := paywall.UptoCollector{Inner: &paywall.ChainCollector{ChainPayout: paywall.ChainPayout{Wallet: w, KeyName: *uptoKey, Address: acc.Address, Chain: client, ChainID: *chainID, Denom: "uaeth"}, PayTo: *uptoPayTo}}
		eng := paywall.NewUptoEngine(*chainID, *uptoPayTo, "uaeth", acc.Address, math.NewInt(1), maxAmt, uptoStore, client.GetSendGrant, accountKeys, collector, time.Now, time.Minute)
		pay.Upto = &paywall.UptoConfig{Engine: eng}
		go eng.RunUptoSettler(context.Background())
		log.Printf("x402gateway: upto offered, grants to %s, cap %s uaeth", acc.Address, maxAmt)
	}

	gw := x402gateway.NewServer(x402gateway.Config{
		Listen:        *listen,
		DataDir:       *dataDir,
		PublicURL:     *publicURL,
		WebDir:        *webDir,
		AllowPrivate:  *allowPrivate,
		MaxBody:       *maxBody,
		AdminKey:      adminKey,
		GatewayHost:   *gatewayHost,
		ConsoleHost:   *consoleHost,
		AccountKeys:   accountKeys,
		Pay:           pay,
		ClaimsDir:     claimsDir,
		MaxConcurrent: *maxConcurrent,
		NodePing:      nodePing,
	}, store)
	gw.StartJanitor(context.Background())

	if *seedDemo {
		if !*dryRun || !*allowPrivate {
			log.Fatal("--seed-demo needs --dry-run and --allow-private")
		}
		if _, err := gw.SeedDemo(*listen); err != nil {
			log.Fatal(err)
		}
	}

	if *metricsListen != "" {
		if !listenLoopback(*metricsListen) {
			log.Fatal("--metrics-listen must be a loopback address")
		}
		go func() {
			srv := newHTTPServer(*metricsListen, gw.MetricsHandler())
			log.Printf("x402gateway metrics on %s", *metricsListen)
			log.Fatal(srv.ListenAndServe())
		}()
	}

	log.Printf("x402gateway listening on %s (dry-run=%v chain=%s)", *listen, *dryRun, *chainID)
	log.Fatal(newHTTPServer(*listen, gw.Handler()).ListenAndServe())
}

func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      240 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

func listenLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if host == "" || host == "localhost" {
		return host == "localhost"
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func checkPublicFlags(dryRun, allowPrivate bool, publicURL, gatewayHost, consoleHost string) error {
	if dryRun {
		return nil
	}
	if allowPrivate {
		return fmt.Errorf("--allow-private is only for --dry-run")
	}
	if strings.TrimSpace(publicURL) == "" {
		return fmt.Errorf("--public-url is required unless --dry-run")
	}
	if gatewayHost == "" || consoleHost == "" {
		return fmt.Errorf("--gateway-host and --console-host are required unless --dry-run")
	}
	if strings.EqualFold(gatewayHost, consoleHost) {
		return fmt.Errorf("--gateway-host and --console-host must be different hosts")
	}
	return nil
}

func credentialFile(name string) string {
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if dir == "" {
		return ""
	}
	cand := filepath.Join(dir, name)
	if _, err := os.Stat(cand); err == nil {
		return cand
	}
	return ""
}

func loadAdminKey(path string) (string, error) {
	if path == "" {
		path = credentialFile("admin-key")
	}
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}
