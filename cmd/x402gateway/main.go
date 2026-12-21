// cmd/x402gateway is the Aether x402 Gateway: a multi-tenant reverse
// proxy that puts any HTTP or MCP upstream behind Aether's x402
// payment challenge (AETH and/or USDC on Base), with a management API,
// SQLite analytics, and a public catalog.
//
//	go run ./cmd/x402gateway --dry-run --allow-private --seed-demo \
//	    --listen 127.0.0.1:8408 --data ./x402gateway-data
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/internal/x402gateway"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

func main() {
	app.SetAddressPrefixes()

	listen := flag.String("listen", "127.0.0.1:8408", "address to serve on")
	dataDir := flag.String("data", "./x402gateway-data", "directory for the SQLite ledger and encryption key")
	publicURL := flag.String("public-url", "", "URL clients reach this gateway at, e.g. https://gateway.example")
	webDir := flag.String("web-dir", "", "optional path to x402gateway-web's built assets (same role as explorer --static)")
	staticDir := flag.String("static", "", "alias of --web-dir")
	grpcEndpoint := flag.String("grpc", "localhost:9090", "node gRPC endpoint used to verify AETH payments")
	chainID := flag.String("chain-id", "aether-1", "chain ID AETH payments must be on")
	dryRun := flag.Bool("dry-run", false, "sandbox payment verifier: accept dry-run PAYMENT-SIGNATURE payloads, no chain")
	allowPrivate := flag.Bool("allow-private", false, "allow upstreams on loopback/private addresses (local dev and tests)")
	adminKey := flag.String("admin-key", "", "operator bearer token; empty disables admin mode")
	gatewayHost := flag.String("gateway-host", "", "Host header for /g/ and public catalogs; pair with --console-host so seller responses cannot reach the console origin")
	consoleHost := flag.String("console-host", "", "Host header for the developer console and management API")
	maxBody := flag.Int64("max-body", 1<<20, "maximum request body in bytes")
	baseNetwork := flag.String("base-network", "base", `"base" or "base-sepolia"`)
	baseFacilitator := flag.String("base-facilitator", "", "facilitator for Base USDC (default: Coinbase's on base, x402.org on base-sepolia)")
	cdpKeyFile := flag.String("cdp-key-file", "", "Coinbase Developer Platform API key file for Coinbase's facilitator")
	seedDemo := flag.Bool("seed-demo", false, "register a demo echo endpoint (needs --dry-run and --allow-private)")
	flag.Parse()

	if *webDir == "" {
		*webDir = *staticDir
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
	if !*dryRun {
		client, err := wallet.NewClient(*grpcEndpoint)
		if err != nil {
			log.Fatalf("gRPC %s: %v", *grpcEndpoint, err)
		}
		defer client.Close()
		accountKeys = wallet.NewCachedAccountKeys(client, wallet.DefaultAccountKeyTTL)
		pay.Lookup = client.GetTransactionByHash
		facAETH := x402.NewFacilitator(*chainID, x402.NodeChain{Client: client})
		claims, err := x402.OpenFileClaims(filepath.Join(*dataDir, "settlement-claims"))
		if err != nil {
			log.Fatal(err)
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
		Listen:       *listen,
		DataDir:      *dataDir,
		PublicURL:    *publicURL,
		WebDir:       *webDir,
		AllowPrivate: *allowPrivate,
		MaxBody:      *maxBody,
		AdminKey:     *adminKey,
		GatewayHost:  *gatewayHost,
		ConsoleHost:  *consoleHost,
		AccountKeys:  accountKeys,
		Pay:          pay,
	}, store)

	if *seedDemo {
		if !*dryRun || !*allowPrivate {
			log.Fatal("--seed-demo needs --dry-run and --allow-private")
		}
		if _, err := gw.SeedDemo(*listen); err != nil {
			log.Fatal(err)
		}
	}

	log.Printf("x402gateway listening on %s (dry-run=%v chain=%s)", *listen, *dryRun, *chainID)
	httpSrv := &http.Server{Addr: *listen, Handler: gw.Handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(httpSrv.ListenAndServe())
}
