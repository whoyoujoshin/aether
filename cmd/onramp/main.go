// Command onramp is the Aether Instant Agent Funding portal: it quotes
// USDC→AETH, takes card (Coinbase / Stripe) or Base USDC, opens the
// destination aether1 account if needed, and delivers AETH from a
// dedicated hot-treasury key.
//
//	onramp --sandbox --listen 127.0.0.1:8418 --db /tmp/onramp.db --static onramp-web/dist
//
// Live mode needs --grpc, --keyring-dir, --from and --base-pay-to.
// Merchant keys come from the environment (see README.md). Consensus
// and existing mainnet services are untouched.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/internal/onramp"
	"github.com/whoyoujoshin/aether/wallet"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8418", "address to serve on")
	dbPath := flag.String("db", "onramp.db", "SQLite path for quotes, orders and replay protection")
	staticDir := flag.String("static", "", "optional path to onramp-web's built assets")
	publicURL := flag.String("public-url", "", "public origin used in Fund My Agent links")
	sandbox := flag.Bool("sandbox", false, "run the full flow with a fake chain, fake Base payments and simulated card rails")
	grpcEndpoint := flag.String("grpc", "grpc.aethchain.org:443", "aether-1 gRPC")
	chainID := flag.String("chain-id", "aether-1", "chain ID")
	keyringDir := flag.String("keyring-dir", "", "treasury keyring directory")
	keyringBackend := flag.String("keyring-backend", "file", "keyring backend")
	fromKey := flag.String("from", "onramp-treasury", "treasury key name")
	openerURL := flag.String("opener", "https://open.aethchain.org/request", "account opener /request URL (empty: the delivery send opens the account)")
	basePayTo := flag.String("base-pay-to", "", "0x address that receives USDC on Base")
	baseNetwork := flag.String("base-network", "base", `"base" or "base-sepolia"`)
	baseRPC := flag.String("base-rpc", "", "Base JSON-RPC URL (default: the network's public endpoint)")
	staticPrice := flag.String("static-price", "0.50", "fallback USDC per AETH when Osmosis is unreachable")
	priceMaxAge := flag.Duration("price-max-age", 10*time.Minute, "reject Osmosis prices older than this")
	feeBps := flag.Int("fee-bps", 150, "spread taken from the USD amount, in basis points")
	minUSD := flag.Float64("min-usd", 5, "smallest order in USD")
	maxUSD := flag.Float64("max-usd", 500, "largest order in USD")
	quoteTTL := flag.Duration("quote-ttl", 5*time.Minute, "how long a quote stays locked")
	perOrder := flag.Int64("per-order-aeth", 150_000, "per-order AETH cap")
	hourCap := flag.Int64("address-hour-aeth", 200_000, "per-address hourly AETH cap")
	dayCap := flag.Int64("address-day-aeth", 500_000, "per-address daily AETH cap")
	globalDay := flag.Int64("global-day-aeth", 2_000_000, "global daily AETH outflow cap")
	reserve := flag.Int64("reserve-aeth", 10_000, "pause new quotes when treasury AETH drops below this")
	feeSetting := wallet.FeeFlags(flag.CommandLine)
	flag.Parse()

	if err := feeSetting.Validate(); err != nil {
		log.Fatal(err)
	}

	store, err := onramp.OpenStore(*dbPath)
	if err != nil {
		log.Fatalf("sqlite %s: %v", *dbPath, err)
	}
	defer store.Close()

	payTo := *basePayTo
	if *sandbox && payTo == "" {
		payTo = "0x0000000000000000000000000000000000000a37"
	}

	var chain onramp.Chain
	if *sandbox {
		chain = onramp.NewSandboxChain(0)
		log.Printf("sandbox mode: fake chain, fake Base payments, simulated card rails")
	} else {
		if *keyringDir == "" || payTo == "" {
			log.Fatal("live mode needs --keyring-dir and --base-pay-to (or pass --sandbox)")
		}
		registry := codectypes.NewInterfaceRegistry()
		mldsa.RegisterInterfaces(registry)
		wal, err := wallet.NewWallet("aetherd", *keyringBackend, *keyringDir, codec.NewProtoCodec(registry))
		if err != nil {
			log.Fatalf("keyring: %v", err)
		}
		client, err := wallet.NewClient(*grpcEndpoint)
		if err != nil {
			log.Fatalf("grpc: %v", err)
		}
		defer client.Close()
		live, err := onramp.NewLiveChain(client, wal, *fromKey, *chainID, *openerURL, *feeSetting)
		if err != nil {
			log.Fatalf("treasury key: %v", err)
		}
		chain = live
		log.Printf("treasury %s on %s", live.TreasuryAddress(), *chainID)
	}

	var verifier onramp.BaseVerifier
	if *sandbox {
		verifier = onramp.NewSandboxVerifier()
	} else {
		v, err := onramp.NewRPCVerifier(*baseRPC, *baseNetwork)
		if err != nil {
			log.Fatal(err)
		}
		verifier = v
	}

	rails := onramp.NewRails(onramp.RailConfig{
		Sandbox:            *sandbox,
		BasePayTo:          payTo,
		BaseNetwork:        *baseNetwork,
		BaseRPC:            *baseRPC,
		CoinbaseBearer:     os.Getenv("COINBASE_ONRAMP_BEARER"),
		CoinbaseKeyName:    os.Getenv("COINBASE_API_KEY_NAME"),
		CoinbaseKeySecret:  os.Getenv("COINBASE_API_KEY_SECRET"),
		CoinbaseWebhookSec: os.Getenv("COINBASE_WEBHOOK_SECRET"),
		StripeSecret:       os.Getenv("STRIPE_SECRET_KEY"),
		StripePublishable:  os.Getenv("STRIPE_PUBLISHABLE_KEY"),
		StripeWebhookSec:   os.Getenv("STRIPE_WEBHOOK_SECRET"),
	})

	prices := onramp.NewPriceFeed(*staticPrice, *priceMaxAge)
	svc := onramp.NewService(store, chain, prices, verifier, rails,
		onramp.QuoteConfig{FeeBps: *feeBps, MinUSD: *minUSD, MaxUSD: *maxUSD, TTL: *quoteTTL, PerOrderUAETH: *perOrder * 1_000_000},
		onramp.Caps{
			PerOrderUAETH: *perOrder * 1_000_000, PerAddressHourUAETH: *hourCap * 1_000_000,
			PerAddressDayUAETH: *dayCap * 1_000_000, GlobalDayUAETH: *globalDay * 1_000_000,
			ReserveUAETH: *reserve * 1_000_000,
		},
		payTo, *sandbox)

	if *staticDir != "" {
		if abs, err := filepath.Abs(*staticDir); err == nil {
			*staticDir = abs
		}
	}
	srv := &http.Server{
		Addr:              *listen,
		Handler:           onramp.NewServer(svc, *staticDir, *publicURL).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Printf("onramp listening on %s (sandbox=%v db=%s)", *listen, *sandbox, *dbPath)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
	fmt.Println()
}
