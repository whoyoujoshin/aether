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

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/internal/x402gateway"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

func main() {
	app.SetAddressPrefixes()

	listen := flag.String("listen", "127.0.0.1:8408", "address to serve on")
	metricsListen := flag.String("metrics-listen", "127.0.0.1:9108", "loopback address for /metrics; empty disables the metrics listener")
	metricsAddr := flag.String("metrics-addr", "", "alias of --metrics-listen; when set, it is the metrics listen address (loopback). Empty leaves --metrics-listen unchanged")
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

	metricsBind := *metricsListen
	if *metricsAddr != "" {
		metricsBind = *metricsAddr
	}
	if metricsBind != "" {
		if !listenLoopback(metricsBind) {
			log.Fatal("--metrics-listen/--metrics-addr must be a loopback address")
		}
		go func() {
			srv := newHTTPServer(metricsBind, gw.MetricsHandler())
			log.Printf("x402gateway metrics on %s", metricsBind)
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
