// cmd/paywall puts any HTTP API behind per-request AETH payments: a
// reverse proxy that answers unpaid requests with HTTP 402 (x402 wire
// format, "aether-memo" scheme -- see package paywall) and forwards
// paid ones to --upstream.
//
//	go run ./cmd/paywall --upstream http://localhost:8000 --pay-to aether1... \
//	    --price "0.01 AETH" --grpc localhost:9090 --chain-id aether-1 \
//	    --settlement-claims /var/lib/paywall/claims
//
// --settlement-claims is the folder of settlement claims and of the
// record of which payments were served. Every paywall paid to the same
// address must be given the same folder: that is the only thing separate
// paywall processes share, and without it one payment can buy a response
// from each of them. A paywall offering the exact scheme or USDC on Base
// won't start without it; --allow-unshared-served says this is the only
// paywall paid to its address.
//
// With --prepaid-ledger it also offers the aether-prepaid scheme: an
// agent deposits once and pays per request by signature, with no block
// wait. That file holds customers' balances: back it up. Add
// --payout-key to let agents withdraw what they haven't spent: that
// keyring account pays withdrawals, so keep only a float in it.
//
// With --pull-key it also offers the aether-pull scheme: an agent grants
// that keyring account a capped, expiring allowance on chain (payable
// only to --pay-to) and pays per request by signature; what it owes is
// collected in batches under the allowance, so nothing sits with the
// seller. --pull-key needs no funds: the first allowance granted to it
// creates its account on chain. What buyers owe is kept in
// --pull-ledger (default: the --prepaid-ledger file).
//
// With --offer-receipt-key every 402 carries signed x402 offers and
// every successful paid response a signed x402 receipt (JWS, ML-DSA-65).
// Make the key with `paywall offer-receipt-keygen`. Off by default.
// Existing --receipt-key ML-DSA-44 receipts are unchanged.
//
// With --refunds the paywall also serves POST /x402/refund. Off by
// default. It needs --receipt-key, a durable --refund-ledger, and the
// caps --refund-max and --refund-budget. --refund-mode is dry-run
// (default), manual, or auto. See docs/REFUNDS.md.
//
// With --receipt-key every paid response carries a signed receipt. The
// key must be --pay-to's, or one --pay-to delegated receipts to:
//
//	paywall delegate-receipts --payee-key <name> --signer <address> --keyring-dir <dir>
//
// run where the payee key is, then pass the file as --receipt-delegation.
//
// Once it answers at its public URL, check the whole setup (it reads
// only: nothing is signed, sent or paid), then list it in the on-chain
// service directory (or withdraw it with --delist) from the payee's key:
//
//	paywall preflight --url <public URL> [--key <payee key> --keyring-dir <dir>] [--cdp-key-file <file>]
//	paywall list --url <public URL> --key <payee key> --keyring-dir <dir>
//
// With --promise-nonempty, --promise-fields and --promise-fresh the signed
// offers state what a paid answer will be, and an upstream answer that
// breaks the promise is not served (docs/ANSWER-PROMISES.md). With
// --paid-responses and --paid-responses-key each paid response is kept
// encrypted for 24 hours and given again only to its buyer, on a request
// the buyer signs (docs/PAID-RETRIEVAL.md).
//
// With --escrow-arbiters and --escrow-calls it also offers escrowed calls
// (aether-escrow, docs/ESCROWED-CALLS.md): a buyer locks the price in an
// escrow one of those arbiters can refund, for --escrow-window after the
// call. It needs --receipt-key. An escrow that pays this service but was
// locked wrongly is the seller's to refund, by hand:
//
//	paywall refund-call --escrow <id> --key <payee key> --keyring-dir <dir>
//
// The upstream must not be reachable except through this proxy, or
// clients can skip paying. Paid requests reach it with X-PAYMENT
// removed and X-Aether-Payer / X-Aether-Payment-Tx added.
//
// It also accepts the standard x402 v2 exact scheme (network
// cosmos:<chain-id>; turn it off with --exact=false): any x402 v2 client,
// such as Coinbase's @x402/fetch with aether-chain-client's
// ExactAetherScheme, pays a request with a signed send of the price,
// which this proxy checks and broadcasts through --grpc before serving.
//
// With --base-usdc-price and --base-pay-to it also takes USDC on Base by
// the same exact scheme (network eip155:8453, or eip155:84532 with
// --base-network base-sepolia): the buyer signs an EIP-3009 authorization,
// and a facilitator (Coinbase's, with --cdp-key-file) settles it once the
// upstream has answered successfully. A buyer then needs no AETH.
//
// The wallet client follows AETHER_HISTORY_GRPC the same way the
// explorer, hosted MCP and job board do (docs/HISTORY-INDEXER.md).
// Payment checks look a transaction up by hash (GetTx) and stay on
// --grpc; unset, nothing changes.
package main

import (
	"context"
	"cosmossdk.io/math"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/crypto/mldsa65"
	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/internal/metrics"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/paywall/refunds"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// newChainClient is a wallet client on the node. wallet.NewClient reads
// AETHER_HISTORY_GRPC (docs/HISTORY-INDEXER.md). Payment checks look a
// transaction up by hash and stay on this node.
func newChainClient(grpcEndpoint string) (*wallet.Client, error) {
	return wallet.NewClient(grpcEndpoint)
}

func main() {
	app.SetAddressPrefixes()

	listen := flag.String("listen", ":8402", "address to serve on")
	upstream := flag.String("upstream", "", "URL of the API to charge for (required)")
	payTo := flag.String("pay-to", "", "address payments go to (required)")
	price := flag.String("price", "", `price per request with its unit, which also picks the asset everything is charged in: e.g. "0.01 AETH", or "0.05 USDC" (on aether-1 that is Circle's USDC from Injective; on another chain it needs --usdc-channel or --usdc-path) (required)`)
	usdc := wallet.USDCFlags(flag.CommandLine, wallet.USDCSetting{})
	payFees := wallet.FeeFlags(flag.CommandLine) // what prepaid payouts and pull collections pay for gas
	escrowFlags := addEscrowFlags(flag.CommandLine)
	narrowFlags := addNarrowFlags(flag.CommandLine)
	grpcEndpoint := flag.String("grpc", "localhost:9090", "node gRPC endpoint used to verify payments")
	chainID := flag.String("chain-id", "aether-1", "chain ID payments must be on")
	description := flag.String("description", "", "what a payment buys, shown to payers and in the service directory")
	name := flag.String("name", "", "the service's name in its manifest and the service directory")
	publicURL := flag.String("public-url", "", "the URL clients reach this proxy at, e.g. https://example.com/svc/name: the resource URL every 402 names (needed when a proxy in front strips the path), and printed with how to list it in the service directory")
	mimeType := flag.String("mime-type", "", `what a paid response is, named in every 402's resource, e.g. "application/json"`)
	free := flag.String("free", "", "comma-separated path prefixes served without payment, e.g. /health,/docs")
	ttl := flag.Duration("invoice-ttl", 24*time.Hour, "how long a payer has to pay an invoice and present the payment")
	prepaidLedger := flag.String("prepaid-ledger", "", "file holding prepaid balances; setting it also offers the aether-prepaid scheme (deposit once, then pay per request instantly -- for agents)")
	minDeposit := flag.String("min-deposit", "", `smallest prepaid deposit accepted, e.g. "1 AETH" (default: the price)`)
	payoutKey := flag.String("payout-key", "", "keyring account that pays back unspent prepaid balances on request (needs --prepaid-ledger); keep only a small float in it")
	pullKey := flag.String("pull-key", "", "keyring account agents grant allowances to; setting it also offers the aether-pull scheme (pay per request from a capped on-chain allowance, collected in batches -- for agents). It needs no funds")
	pullLedgerPath := flag.String("pull-ledger", "", "file recording what aether-pull buyers owe (default: the --prepaid-ledger file)")
	pullCredit := flag.String("pull-credit", "", `most a buyer may owe before it's collected, e.g. "1 AETH" -- also what you lose if one revokes just before a collection (default: 100 requests)`)
	pullEvery := flag.Duration("pull-collect-every", time.Minute, "how often what aether-pull buyers owe is collected")
	mandates := flag.String("mandates", "", "check owners' spending mandates (X-AETHER-MANDATE, docs/MANDATES.md): \"checked\" when sent, or \"required\"")
	mandateOwners := flag.String("mandate-owners", "", "with --mandates: accept mandates only from these owners (comma-separated addresses)")
	receiptKey := flag.String("receipt-key", "", "keyring account that signs a receipt for every paid response: --pay-to's own key, or one it delegated receipts to (--receipt-delegation)")
	receiptDelegation := flag.String("receipt-delegation", "", "file from `paywall delegate-receipts`, letting --receipt-key sign for --pay-to so its key can stay offline")
	offerReceiptKey := flag.String("offer-receipt-key", "", "ML-DSA-65 key file from `paywall offer-receipt-keygen`; turns on standard x402 offer-receipts (JWS) on 402s and successful paid responses. Off by default. Independent of --receipt-key")
	offerReceiptKid := flag.String("offer-receipt-kid", "", "kid for offer-receipt JWS (default: the key's did:jwk identifier)")
	offerReceiptAuth := flag.String("offer-receipt-authorization", "", "file from `paywall offer-receipt-authorize`: the payee's own signature binding --offer-receipt-key to --pay-to, served as X-AETHER-OFFER-RECEIPT-KEY so the payee's key can stay offline")
	exactRequireTimeout := flag.Bool("exact-require-timeout", false, "refuse an exact payment with no timeout_height, or one further ahead than its window allows (latest + clamp(maxTimeoutSeconds, 60, 600) + 40), so a payment can't be held and broadcast long after the request. Off by default: buyers built before v1.0.24 sign none")
	exact := flag.Bool("exact", true, "also accept the standard x402 v2 exact scheme (network cosmos:<chain-id>), from any x402 v2 client, settled through this node")
	uptoKey := flag.String("upto-key", "", "keyring account agents grant upto allowances to; setting it also offers the standard x402 v2 upto scheme (opt-in batched pull vouchers). Off by default. Needs --keyring-dir and --upto-ledger")
	uptoLedger := flag.String("upto-ledger", "", "file recording accepted upto vouchers (required with --upto-key)")
	uptoMax := flag.String("upto-max-amount", "", `session cap advertised as extra.maxAmount, e.g. "1 AETH" (default: 100 requests)`)
	uptoEvery := flag.Duration("upto-settle-every", time.Minute, "how often accrued upto vouchers are collected on chain")
	feeGranter := flag.String("fee-granter", "", "sponsor exact-scheme fees from this account's x/feegrant allowances (empty: the payer pays). The offer then names extra.feeGranter; grant each payer an allowance separately")
	feeSponsorMaxFee := flag.Int64("fee-sponsor-max-fee", 0, "largest sponsored fee in uaeth (default 1000 when --fee-granter is set)")
	feeSponsorMaxGas := flag.Uint64("fee-sponsor-max-gas", 0, "largest sponsored gas limit (default 400000 when --fee-granter is set)")
	feeSponsorPerPayer := flag.Int("fee-sponsor-per-payer", 0, "sponsored payments one payer may make a minute (default 10; -1 turns the per-payer limit off)")
	feeSponsorBurst := flag.Int("fee-sponsor-burst", 0, "sponsored payments a payer may make at once before --fee-sponsor-per-payer applies (default 5)")
	settlementClaims := flag.String("settlement-claims", "", "directory of exact settlement claims (docs/x402/scheme_exact_cosmos.md, Settlement) and of the record of which payments were served, shared by every paywall paid to the same address (--pay-to or --base-pay-to): a payment settles for one of them only and buys one response among them, and a retry after a restart reconciles instead of re-broadcasting. Required while the exact scheme or USDC on Base is offered, unless --allow-unshared-served")
	allowUnshared := flag.Bool("allow-unshared-served", false, "start without --settlement-claims, keeping settlement claims and the record of served payments in this process only. Safe only when no other paywall, on this host or another, is paid to the same --pay-to or --base-pay-to: with one, a single payment can buy a response from each")
	baseUSDCPrice := flag.String("base-usdc-price", "", `also accept USDC on Base at this price per request, e.g. "0.001" (x402 v2 exact scheme, EIP-3009, settled by --base-facilitator; buyers need no AETH). Needs --base-pay-to`)
	basePayTo := flag.String("base-pay-to", "", "0x address that receives the USDC on Base (with --base-usdc-price)")
	baseAgent := flag.String("base-erc8004-agent", "", `the seller's ERC-8004 agent as chainId:agentId (e.g. "8453:1237117"), named in the Base offer's extra.erc8004 so payee checks (ERC-8478) can confirm --base-pay-to is that agent's wallet (with --base-usdc-price)`)
	baseNetwork := flag.String("base-network", "base", `"base" (mainnet, eip155:8453) or "base-sepolia" (testnet, eip155:84532)`)
	baseSettleFirst := flag.Bool("base-settle-first", false, "settle a Base payment before the upstream is called, instead of after it answered: for an upstream whose work is the product whether or not the buyer reads the response (a notarization, a ruling, a model call). Without it a buyer whose payment verifies can make settlement fail while the upstream works (moving its USDC away, cancelling the authorization) and has the work for nothing. With it a request the upstream then refuses has been paid for, so say so in the service's help and offer a free check")
	baseMaxTimeout := flag.Int("base-max-timeout", 0, "seconds a buyer's Base authorization must stay valid (the offer's maxTimeoutSeconds; default 120). A Base payment is settled after the request is served, so an upstream that can take long (the arbiter: a model's ruling and its block) needs more")
	baseFacilitator := flag.String("base-facilitator", "", "facilitator that verifies and settles Base payments (default: Coinbase's for base, which needs --cdp-key-file; x402.org's free one for base-sepolia)")
	bazaarFile := flag.String("bazaar-file", "", "JSON file describing the endpoint for discovery catalogs (x402's bazaar extension): method, example query or body, required fields, example output, serviceName, tags, iconUrl. Sent in every PAYMENT-REQUIRED, so the facilitator that settles a payment (Coinbase's, for Base) can list the service")
	cdpKeyFile := flag.String("cdp-key-file", "", "Coinbase Developer Platform API key file for Coinbase's facilitator: the JSON the portal downloads, or two lines (key id, secret); mode 600, e.g. a systemd credential")
	keyringDir := flag.String("keyring-dir", "", "keyring directory holding --payout-key and --receipt-key")
	keyringBackend := flag.String("keyring-backend", "test", "keyring backend holding --payout-key and --receipt-key")
	refundsOn := flag.Bool("refunds", false, "offer POST /x402/refund: a buyer presents a signed 5xx receipt and this seller refunds under the caps below (off by default)")
	refundLedger := flag.String("refund-ledger", "", "file holding the refund ledger (required with --refunds)")
	refundMax := flag.String("refund-max", "", `most one refund may pay, e.g. "0.05 AETH" (required with --refunds)`)
	refundBudget := flag.String("refund-budget", "", `most refunds may pay in --refund-budget-window, e.g. "1 AETH" (required with --refunds)`)
	refundBudgetWindow := flag.Duration("refund-budget-window", 24*time.Hour, "rolling window for --refund-budget")
	refundWindow := flag.Duration("refund-window", 7*24*time.Hour, "how long after a receipt's time a refund may be asked")
	refundRate := flag.Int("refund-rate", 10, "most refund requests one payer may make in --refund-rate-window")
	refundRateWindow := flag.Duration("refund-rate-window", time.Hour, "window for --refund-rate")
	refundMode := flag.String("refund-mode", "dry-run", `"dry-run" (record only), "manual" (queue for --refund-admin-token), or "auto" (pay from --refund-payout-key)`)
	refundPayoutKey := flag.String("refund-payout-key", "", "keyring account that pays automatic or approved refunds (needs --refunds and --keyring-dir)")
	refundAdminToken := flag.String("refund-admin-token", "", "bearer token for POST /x402/refund/approve (manual mode)")
	bondInfo := flag.Bool("bond-info", false, "state --pay-to's bonds (post_bond, docs/JOBS.md \"Bonds\") in every 402's Aether offers as extra.aether.bond and in the manifest: what its open bonds hold, the arbiters they name and how often arbiters took from them, read from the node every 5 minutes; \"no bond\" is stated too. Off by default: it adds node reads, and it is a statement about the seller the seller opts into")
	maxRequestBody := flag.Int64("max-request-body", paywall.DefaultMaxRequestBody, "largest request body, in bytes, a memo, exact or Base payment may come with: the body is read whole before the payment is taken, so a buyer can't have the upstream start work and then cut the request short")
	metricsAddr := flag.String("metrics-addr", "", "loopback address for Prometheus /metrics (empty: off). A bare port binds 127.0.0.1")
	if len(os.Args) > 1 && os.Args[1] == "list" {
		listService(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "refund-call" {
		refundCall(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "preflight" {
		os.Exit(preflightCommand(os.Args[2:], os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == "check-cdp-key" {
		checkCDPKey(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "delegate-receipts" {
		delegateReceipts(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "offer-receipt-keygen" {
		offerReceiptKeygen(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "offer-receipt-authorize" {
		offerReceiptAuthorize(os.Args[2:])
		return
	}
	flag.Parse()
	if err := payFees.Validate(); err != nil {
		log.Fatal(err)
	}

	if *upstream == "" || *payTo == "" || *price == "" {
		log.Fatal("--upstream, --pay-to and --price are required")
	}
	target, err := url.Parse(*upstream)
	if err != nil || target.Scheme == "" || target.Host == "" {
		log.Fatalf("invalid --upstream %q", *upstream)
	}
	if warning, err := checkServedSharing(*settlementClaims, *allowUnshared, *exact, *baseUSDCPrice != "", *payTo, *basePayTo); err != nil {
		log.Fatal(err)
	} else if warning != "" {
		log.Print(warning)
	}
	assets, err := wallet.NewAssetsFor(wallet.USDCForChain(*chainID, *usdc))
	if err != nil {
		log.Fatalf("invalid USDC setting: %v", err)
	}
	// The URL clients reach the paywall at, normalized once: every 402
	// names it, and the listing hint below prints it.
	listedURL := ""
	if *publicURL != "" {
		if listedURL, err = directory.NormalizeURL(*publicURL); err != nil {
			log.Fatalf("invalid --public-url: %v", err)
		}
	}
	asset, amount, err := assets.Parse(*price)
	if err != nil {
		log.Fatalf("invalid --price: %v", err)
	}
	// Every other amount must be in the price's asset.
	parseSame := func(flagName, s string) math.Int {
		a, v, err := assets.Parse(s)
		if err != nil {
			log.Fatalf("invalid %s: %v", flagName, err)
		}
		if a.Denom != asset.Denom {
			log.Fatalf("%s is in %s but --price is in %s: one paywall charges one asset", flagName, a.Symbol, asset.Symbol)
		}
		return v
	}
	client, err := newChainClient(*grpcEndpoint)
	if err != nil {
		log.Fatalf("failed to connect to %s: %v", *grpcEndpoint, err)
	}
	defer client.Close()

	cfg := paywall.Config{
		PayTo: *payTo, Price: amount, Asset: asset, Network: *chainID, Description: *description,
		MimeType: *mimeType, PublicURL: listedURL, InvoiceTTL: *ttl, Lookup: client.GetTransactionByHash,
		// The chain's rule on which key signs for an account, so a
		// rotated account's new key is accepted and its retired key isn't.
		AccountKeys:    wallet.NewCachedAccountKeys(client, wallet.DefaultAccountKeyTTL),
		MaxRequestBody: *maxRequestBody,
	}
	if *bondInfo {
		bonds := &bondInfoCache{read: payeeBonds(client, *payTo), now: time.Now}
		cfg.BondInfo = bonds.get
		go bonds.run(context.Background())
		log.Printf("paywall: --bond-info: stating %s's bonds in Aether offers and the manifest, read every %s", *payTo, bondInfoEvery)
	}
	// Which payments were served lives beside the claims, shared by every
	// paywall on the host: a retry after a restart finds its payment
	// settled and isn't served a second time, and a Base authorization
	// buys one response among paywalls paid to the same address.
	var redeemed paywall.RedeemedStore
	if *settlementClaims != "" {
		if redeemed, err = openServed(*settlementClaims); err != nil {
			log.Fatal(err)
		}
		// Every scheme's record that a transaction bought something goes
		// there too, whether or not this paywall offers the exact scheme.
		cfg.ServedTx = redeemed
	}
	if *exact {
		sponsor, err := x402.ParseFeeSponsorship(*feeGranter, *feeSponsorMaxFee, *feeSponsorMaxGas, *feeSponsorPerPayer, *feeSponsorBurst)
		if err != nil {
			log.Fatal(err)
		}
		fac := x402.NewFacilitator(*chainID, x402.NodeChain{Client: client})
		fac.Sponsor = sponsor
		fac.RequireTimeout = *exactRequireTimeout
		if *settlementClaims != "" {
			claims, err := x402.OpenFileClaims(*settlementClaims)
			if err != nil {
				log.Fatal(err)
			}
			fac.Claims = claims
		}
		// The service names this paywall's settlements, so a retry here
		// reconciles and another paywall's settlement of the same payment
		// is refused. Without --name, the upstream stands in.
		service := paywall.ServiceSlug(*name)
		if service == "" {
			service = *upstream
		}
		cfg.Exact = &paywall.ExactConfig{Settler: fac, Service: service, Redeemed: redeemed, Sponsor: sponsor}
	}
	if *bazaarFile != "" {
		if cfg.Bazaar, err = x402.LoadBazaarSpec(*bazaarFile); err != nil {
			log.Fatalf("--bazaar-file: %v", err)
		}
	}
	if *baseUSDCPrice != "" {
		cfg.EVM = baseConfig(*baseUSDCPrice, *basePayTo, *baseNetwork, *baseFacilitator, *cdpKeyFile)
		cfg.EVM.Redeemed = redeemed
		if *baseMaxTimeout < 0 || *baseMaxTimeout > 3600 {
			log.Fatalf("--base-max-timeout %d: 0 (the default, 120) to 3600 seconds", *baseMaxTimeout)
		}
		cfg.EVM.MaxTimeoutSeconds = *baseMaxTimeout
		cfg.EVM.SettleFirst = *baseSettleFirst
		if *baseAgent != "" {
			if cfg.EVM.ERC8004, err = parseERC8004Agent(*baseAgent); err != nil {
				log.Fatalf("--base-erc8004-agent: %v", err)
			}
		}
		log.Printf("paywall: also %s USDC per request on %s to %s, settled by %s", paywall.FormatUSDC(cfg.EVM.Price), cfg.EVM.Network, cfg.EVM.PayTo, cfg.EVM.Facilitator.(*x402.RemoteFacilitator).URL)
	} else if *basePayTo != "" || *cdpKeyFile != "" || *baseFacilitator != "" || *baseAgent != "" || *baseMaxTimeout != 0 || *baseSettleFirst {
		log.Fatal("--base-pay-to, --base-facilitator, --base-erc8004-agent, --base-max-timeout and --cdp-key-file need --base-usdc-price")
	}
	var prepaidFile *paywall.FileLedger
	if *prepaidLedger != "" {
		ledger, err := paywall.NewFileLedger(*prepaidLedger)
		if err != nil {
			log.Fatal(err)
		}
		prepaidFile = ledger
		service := paywall.ServiceSlug(*name)
		if service == "" {
			log.Fatal("--prepaid-ledger needs --name: deposits name the service they're for, so one deposit can't be credited at another paywall paying the same address")
		}
		cfg.Prepaid = &paywall.PrepaidConfig{Ledger: ledger, Service: service}
		if *minDeposit != "" {
			cfg.Prepaid.MinDeposit = parseSame("--min-deposit", *minDeposit)
		}
	}
	if *payoutKey != "" {
		if cfg.Prepaid == nil {
			log.Fatal("--payout-key pays back prepaid balances: it needs --prepaid-ledger")
		}
		w := openKeyring(*keyringDir, *keyringBackend, "--payout-key")
		acc, err := w.GetAccount(*payoutKey)
		if err != nil {
			log.Fatalf("--payout-key %q: %v", *payoutKey, err)
		}
		cfg.Prepaid.Payout = &paywall.ChainPayout{Wallet: w, KeyName: *payoutKey, Address: acc.Address, Chain: client, ChainID: *chainID, Denom: asset.Denom, Fees: *payFees}
		log.Printf("paywall: withdrawals of unspent prepaid balances are paid from %s (%s)", *payoutKey, acc.Address)
	}
	if *pullKey != "" {
		ledger := prepaidFile
		if *pullLedgerPath != "" && *pullLedgerPath != *prepaidLedger {
			if ledger, err = paywall.NewFileLedger(*pullLedgerPath); err != nil {
				log.Fatal(err)
			}
		}
		if ledger == nil {
			log.Fatal("--pull-key needs --pull-ledger (or --prepaid-ledger) to record what buyers owe")
		}
		w := openKeyring(*keyringDir, *keyringBackend, "--pull-key")
		acc, err := w.GetAccount(*pullKey)
		if err != nil {
			log.Fatalf("--pull-key %q: %v", *pullKey, err)
		}
		collector := &paywall.ChainCollector{ChainPayout: paywall.ChainPayout{Wallet: w, KeyName: *pullKey, Address: acc.Address, Chain: client, ChainID: *chainID, Denom: asset.Denom, Fees: *payFees}, PayTo: *payTo}
		cfg.Pull = &paywall.PullConfig{Ledger: ledger, Collector: collector, Grantee: acc.Address, CollectEvery: *pullEvery, Grants: client.GetSendGrant}
		if *pullCredit != "" {
			cfg.Pull.Credit = parseSame("--pull-credit", *pullCredit)
		}
		log.Printf("paywall: aether-pull allowances are granted to %s (%s) and collected every %s", *pullKey, acc.Address, *pullEvery)
	}
	if *uptoKey != "" {
		if *uptoLedger == "" {
			log.Fatal("--upto-key needs --upto-ledger to record accepted vouchers")
		}
		store, err := x402.OpenFileUptoStore(*uptoLedger)
		if err != nil {
			log.Fatal(err)
		}
		w := openKeyring(*keyringDir, *keyringBackend, "--upto-key")
		acc, err := w.GetAccount(*uptoKey)
		if err != nil {
			log.Fatalf("--upto-key %q: %v", *uptoKey, err)
		}
		maxAmt := amount.MulRaw(100)
		if *uptoMax != "" {
			maxAmt = parseSame("--upto-max-amount", *uptoMax)
		}
		collector := paywall.UptoCollector{Inner: &paywall.ChainCollector{ChainPayout: paywall.ChainPayout{Wallet: w, KeyName: *uptoKey, Address: acc.Address, Chain: client, ChainID: *chainID, Denom: asset.Denom, Fees: *payFees}, PayTo: *payTo}}
		eng := paywall.NewUptoEngine(*chainID, *payTo, asset.Denom, acc.Address, amount, maxAmt, store, client.GetSendGrant, cfg.AccountKeys, collector, time.Now, *uptoEvery)
		cfg.Upto = &paywall.UptoConfig{Engine: eng}
		log.Printf("paywall: x402 upto allowances are granted to %s (%s), cap %s, collected every %s", *uptoKey, acc.Address, maxAmt, *uptoEvery)
	} else if *uptoLedger != "" || *uptoMax != "" {
		log.Fatal("--upto-ledger and --upto-max-amount need --upto-key")
	}
	if *receiptKey != "" {
		w := openKeyring(*keyringDir, *keyringBackend, "--receipt-key")
		acc, err := w.GetAccount(*receiptKey)
		if err != nil {
			log.Fatalf("--receipt-key %q: %v", *receiptKey, err)
		}
		cfg.Receipts = &paywall.ReceiptConfig{Sign: func(msg []byte) ([]byte, []byte, error) { return w.SignBytes(*receiptKey, msg) }}
		if *receiptDelegation != "" {
			bz, err := os.ReadFile(*receiptDelegation)
			if err != nil {
				log.Fatal(err)
			}
			cfg.Receipts.Delegation = &paywall.ReceiptDelegation{}
			if err := json.Unmarshal(bz, cfg.Receipts.Delegation); err != nil {
				log.Fatalf("--receipt-delegation: %v", err)
			}
		} else if acc.Address != *payTo {
			log.Fatalf("--receipt-key %s isn't --pay-to: create a delegation with `paywall delegate-receipts` and pass --receipt-delegation", acc.Address)
		}
		log.Printf("paywall: paid responses carry receipts signed by %s (%s)", *receiptKey, acc.Address)
	}
	if *offerReceiptKey != "" {
		k, kid, err := mldsa65.LoadKeyFile(*offerReceiptKey, os.ReadFile)
		if err != nil {
			log.Fatalf("--offer-receipt-key: %v", err)
		}
		if *offerReceiptKid != "" {
			kid = *offerReceiptKid
		}
		cfg.OfferReceipts = &paywall.OfferReceiptConfig{Key: k, Kid: kid}
		switch {
		case *offerReceiptAuth != "":
			a, err := loadOfferReceiptAuthorization(*offerReceiptAuth)
			if err != nil {
				log.Fatalf("--offer-receipt-authorization: %v", err)
			}
			cfg.OfferReceipts.Authorization = a
			log.Printf("paywall: offer-receipt key bound to %s by the payee's signature, until %s", a.PayTo, time.Unix(a.Expires, 0).UTC().Format(time.RFC3339))
			if time.Until(time.Unix(a.Expires, 0)) < 30*24*time.Hour {
				log.Printf("paywall: WARNING: the offer-receipt authorization expires within 30 days: sign a new one with `paywall offer-receipt-authorize`")
			}
		case cfg.Receipts != nil && cfg.Receipts.Delegation == nil:
			cfg.OfferReceipts.Authorize = cfg.Receipts.Sign
		case cfg.Receipts != nil:
			// A delegate's signature on the binding isn't one verifiers
			// accept: they want the payee's own key.
			log.Printf("paywall: offer-receipts aren't bound to %s: --receipt-key is a delegate; bind them with --offer-receipt-authorization", *payTo)
		}
		log.Printf("paywall: 402s and successful paid responses carry ML-DSA-65 offer-receipts (kid %s)", kid)
	} else if *offerReceiptAuth != "" {
		log.Fatal("--offer-receipt-authorization needs --offer-receipt-key")
	}
	switch *mandates {
	case "":
		if *mandateOwners != "" {
			log.Fatal("--mandate-owners needs --mandates")
		}
	case "checked", "required":
		cfg.Mandates = &paywall.MandateConfig{Required: *mandates == "required"}
		for _, o := range strings.Split(*mandateOwners, ",") {
			if o = strings.TrimSpace(o); o == "" {
				continue
			}
			if _, err := sdk.AccAddressFromBech32(o); err != nil {
				log.Fatalf("--mandate-owners: %q: %v", o, err)
			}
			cfg.Mandates.Owners = append(cfg.Mandates.Owners, o)
		}
		log.Printf("paywall: owners' spending mandates %s", *mandates)
	default:
		log.Fatalf("--mandates must be checked or required, not %q", *mandates)
	}
	var refundEngine *refunds.Engine
	if *refundsOn {
		if *refundLedger == "" || *refundMax == "" || *refundBudget == "" {
			log.Fatal("--refunds needs --refund-ledger, --refund-max and --refund-budget")
		}
		if cfg.Receipts == nil {
			log.Fatal("--refunds needs --receipt-key: refunds are of signed receipts")
		}
		maxAmt := parseSame("--refund-max", *refundMax)
		budgetAmt := parseSame("--refund-budget", *refundBudget)
		led, err := refunds.OpenLedger(*refundLedger)
		if err != nil {
			log.Fatal(err)
		}
		rcfg := refunds.Config{
			Enabled: true, PayTo: *payTo, Network: *chainID, Window: *refundWindow,
			MaxAmount: maxAmt, Budget: budgetAmt, BudgetWindow: *refundBudgetWindow,
			RateLimit: *refundRate, RateWindow: *refundRateWindow, Mode: *refundMode,
			Ledger: led, Lookup: client.GetTransactionByHash, Keys: cfg.AccountKeys,
		}
		if *refundMode == refunds.ModeAuto || *refundPayoutKey != "" {
			if *refundPayoutKey == "" {
				log.Fatal("--refund-mode auto needs --refund-payout-key")
			}
			w := openKeyring(*keyringDir, *keyringBackend, "--refund-payout-key")
			acc, err := w.GetAccount(*refundPayoutKey)
			if err != nil {
				log.Fatalf("--refund-payout-key %q: %v", *refundPayoutKey, err)
			}
			if acc.Address != *payTo {
				log.Fatalf("--refund-payout-key %s is not --pay-to %s", acc.Address, *payTo)
			}
			rcfg.Sender = &refunds.ChainSender{Payout: &paywall.ChainPayout{Wallet: w, KeyName: *refundPayoutKey, Address: acc.Address, Chain: client, ChainID: *chainID, Denom: asset.Denom, Fees: *payFees}}
		}
		if *refundMode == refunds.ModeManual && *refundAdminToken == "" {
			log.Fatal("--refund-mode manual needs --refund-admin-token for POST /x402/refund/approve")
		}
		refundEngine, err = refunds.New(rcfg)
		if err != nil {
			log.Fatal(err)
		}
		cfg.Refunded = refundEngine.PaymentRefunded
		log.Printf("paywall: receipt refunds on (%s), max %s, budget %s per %s, ledger %s", *refundMode, *refundMax, *refundBudget, *refundBudgetWindow, *refundLedger)
	}

	if cfg.Escrow, err = escrowFlags.config(client, parseSame); err != nil {
		log.Fatal(err)
	}

	if cfg.Promise, err = narrowFlags.promise(); err != nil {
		log.Fatal(err)
	}
	if cfg.Retrieval, err = narrowFlags.retrieval(); err != nil {
		log.Fatal(err)
	}

	pw, err := paywall.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	if cfg.Promise != nil {
		log.Printf("paywall: signed offers promise the answer (--promise-*): an upstream answer that breaks the promise is answered 502 and its payment stays good")
	}
	if cfg.Retrieval != nil {
		go pw.RunPaid(context.Background(), 10*time.Minute)
		log.Printf("paywall: paid responses are kept encrypted for %s in %s, for their buyers only (%s<purchase id>)", paywall.PaidResponseTTL, *narrowFlags.paidDir, paywall.PaidPathPrefix)
	}
	if cfg.Escrow != nil {
		go pw.RunCalls(context.Background(), 5*time.Second)
		log.Printf("paywall: escrowed calls (aether-escrow) on: arbiters %s, a %s dispute window, records in %s", strings.Join(cfg.Escrow.Arbiters, ", "), cfg.Escrow.Window, *escrowFlags.calls)
	}

	proxy := newProxy(target)
	paid := pw.MandateGate(pw.Middleware(pw.MandatePayerCheck(withPayerHeaders(proxy))))
	var freePrefixes []string
	for _, p := range strings.Split(*free, ",") {
		if p = strings.TrimSpace(p); p != "" {
			freePrefixes = append(freePrefixes, p)
		}
	}

	var refundHTTP, refundApprove http.Handler
	if refundEngine != nil {
		refundHTTP = refunds.Handler(refundEngine)
		refundApprove = refunds.ApproveHandler(refundEngine, *refundAdminToken)
	}
	handler := newHandler(proxy, paid, freePrefixes, pw.ManifestHandler(*name, *description), pw.WithdrawHandler(), refundHTTP, refundApprove, pw.CallHandler(), pw.PaidHandler())
	if *metricsAddr != "" {
		pm := newPaywallMetrics()
		handler = pm.wrap(handler)
		if _, err := metrics.Start(*metricsAddr, pm.reg.Handler()); err != nil {
			log.Fatalf("--metrics-addr: %v", err)
		}
		log.Printf("paywall metrics on %s", *metricsAddr)
	}

	log.Printf("paywall: %s AETH per request to %s, proxying %s on %s", wallet.FormatAeth(amount), *payTo, target, *listen)
	if u := listedURL; u != "" {
		log.Printf("paywall: to list this service in the directory, run where %s's key is:\n  paywall list --url %s --key <its key name> --keyring-dir <dir> --chain-id %s\n(or send %d uaeth to %s with memo %q)",
			*payTo, u, *chainID, directory.AnnounceAmount, directory.Address(), directory.AnnouncePrefix+u)
	}
	if cfg.Pull != nil {
		go pw.RunCollector(context.Background())
	}
	if cfg.Upto != nil {
		go cfg.Upto.Engine.RunUptoSettler(context.Background())
	}
	srv := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

// openServed opens the record of served payments kept beside the
// settlement claims in dir: the same folder for every paywall paid to one
// address.
func openServed(claimsDir string) (*paywall.FileRedeemed, error) {
	return paywall.OpenFileRedeemed(filepath.Join(claimsDir, "served"))
}

// checkServedSharing decides whether a paywall may start with the
// --settlement-claims and --allow-unshared-served it was given.
//
// One payment buys one response only among paywalls that share the record
// of what was served, and separate processes share it through one
// --settlement-claims folder and nothing else. Without it, a signed exact
// payment shown to two paywalls with one payee and price is settled by
// both (each takes the other's broadcast for its own), and a Base
// authorization, which is settled after the response, is served by each
// paywall it is shown to. So a paywall offering either refuses to start
// without the folder, unless its operator says no other paywall is paid
// to the same address. The memo scheme alone needs none: an invoice is
// signed with this process's secret and a transaction carries one memo.
func checkServedSharing(claimsDir string, allowUnshared, exact, base bool, payTo, basePayTo string) (warning string, err error) {
	if claimsDir != "" || (!exact && !base) {
		return "", nil
	}
	payees := payTo
	if base && basePayTo != "" {
		payees += " or " + basePayTo
	}
	if !allowUnshared {
		return "", fmt.Errorf("--settlement-claims is required: without it this paywall alone would know which payments it served, and one payment could buy a response from every paywall paid to %s. "+
			"Give every paywall paid to that address the same folder (a new one of its own if this is the only one), e.g. --settlement-claims /var/lib/paywall/claims; "+
			"or pass --allow-unshared-served if no other paywall, on this host or any other, is paid to it (or --exact=false without --base-usdc-price: the memo scheme needs no folder)", payees)
	}
	return fmt.Sprintf("paywall: WARNING: --allow-unshared-served: settlement claims and the record of served payments are in this process only. "+
		"If any other paywall is paid to %s, one payment can buy a response from each; give them all one --settlement-claims folder instead. A restart forgets the claims", payees), nil
}

func openKeyring(dir, backend, flagName string) *wallet.Wallet {
	if dir == "" {
		log.Fatalf("%s needs --keyring-dir", flagName)
	}
	registry := codectypes.NewInterfaceRegistry()
	mldsa.RegisterInterfaces(registry)
	w, err := wallet.NewWallet("aetherd", backend, dir, codec.NewProtoCodec(registry))
	if err != nil {
		log.Fatalf("opening the keyring: %v", err)
	}
	return w
}

// delegateReceipts signs, with the payee's key, a delegation letting
// another key sign receipts for it -- so the payee's key can stay off the
// server. Run it where the payee's key is; copy the output to the server.
func delegateReceipts(args []string) {
	fs := flag.NewFlagSet("delegate-receipts", flag.ExitOnError)
	payeeKey := fs.String("payee-key", "", "keyring account payments go to (--pay-to's key)")
	signer := fs.String("signer", "", "address of the key that will sign receipts on the server (--receipt-key)")
	valid := fs.Duration("valid-for", 365*24*time.Hour, "how long the delegation lasts")
	keyringDir := fs.String("keyring-dir", "", "keyring directory holding --payee-key")
	keyringBackend := fs.String("keyring-backend", "test", "keyring backend holding --payee-key")
	out := fs.String("out", "receipt-delegation.json", "file to write")
	_ = fs.Parse(args)
	if *payeeKey == "" || *signer == "" {
		log.Fatal("--payee-key and --signer are required")
	}
	w := openKeyring(*keyringDir, *keyringBackend, "--payee-key")
	acc, err := w.GetAccount(*payeeKey)
	if err != nil {
		log.Fatalf("--payee-key %q: %v", *payeeKey, err)
	}
	d, err := paywall.NewReceiptDelegation(acc.Address, *signer, time.Now().Add(*valid).Unix(),
		func(msg []byte) ([]byte, []byte, error) { return w.SignBytes(*payeeKey, msg) })
	if err != nil {
		log.Fatal(err)
	}
	bz, _ := json.MarshalIndent(d, "", "  ")
	if err := os.WriteFile(*out, append(bz, '\n'), 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s may sign receipts for %s until %s. Wrote %s: pass it to the paywall as --receipt-delegation.\n",
		*signer, acc.Address, time.Unix(d.Expires, 0).UTC().Format(time.RFC3339), *out)
}

// offerReceiptAuthorize signs, with the payee's own key, a binding of a
// service's ML-DSA-65 offer-receipt key to the payee, so verifiers know
// the key speaks for it while the payee's key stays off the server. It
// needs only the key's public kid (printed by offer-receipt-keygen), never
// the key itself. Run it where the payee's key is; copy the output to the
// server and pass it as --offer-receipt-authorization.
func offerReceiptAuthorize(args []string) {
	fs := flag.NewFlagSet("offer-receipt-authorize", flag.ExitOnError)
	payeeKey := fs.String("payee-key", "", "keyring account payments go to (--pay-to's key)")
	kid := fs.String("kid", "", "the offer-receipt key's public kid, did:jwk:... as offer-receipt-keygen printed it")
	pubFile := fs.String("pubkey-file", "", "file holding that kid instead: the .pub file offer-receipt-keygen wrote beside the key")
	valid := fs.Duration("valid-for", 365*24*time.Hour, "how long the binding lasts")
	keyringDir := fs.String("keyring-dir", "", "keyring directory holding --payee-key")
	keyringBackend := fs.String("keyring-backend", "test", "keyring backend holding --payee-key")
	out := fs.String("out", "offer-receipt-authorization.json", "file to write")
	_ = fs.Parse(args)
	if *pubFile != "" {
		if *kid != "" {
			log.Fatal("give --kid or --pubkey-file, not both")
		}
		bz, err := os.ReadFile(*pubFile)
		if err != nil {
			log.Fatal(err)
		}
		*kid = strings.TrimSpace(string(bz))
	}
	if *payeeKey == "" || *kid == "" {
		log.Fatal("--payee-key and --kid (or --pubkey-file) are required")
	}
	pub, err := mldsa65.ParseDIDKey(*kid)
	if err != nil {
		log.Fatalf("--kid: %v", err)
	}
	w := openKeyring(*keyringDir, *keyringBackend, "--payee-key")
	acc, err := w.GetAccount(*payeeKey)
	if err != nil {
		log.Fatalf("--payee-key %q: %v", *payeeKey, err)
	}
	a, err := paywall.NewOfferReceiptAuthorization(acc.Address, pub, *kid, time.Now().Add(*valid).Unix(),
		func(msg []byte) ([]byte, []byte, error) { return w.SignBytes(*payeeKey, msg) })
	if err != nil {
		log.Fatal(err)
	}
	if err := paywall.CheckOwnAuthorization(a, pub, *kid, acc.Address, time.Now().Unix()); err != nil {
		log.Fatal(err)
	}
	bz, _ := json.MarshalIndent(a, "", "  ")
	if err := os.WriteFile(*out, append(bz, '\n'), 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("bound offer-receipt key %s to %s until %s. Wrote %s: pass it to the paywall as --offer-receipt-authorization.\n",
		*kid, acc.Address, time.Unix(a.Expires, 0).UTC().Format(time.RFC3339), *out)
}

func loadOfferReceiptAuthorization(path string) (*paywall.OfferReceiptAuthorization, error) {
	bz, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var a paywall.OfferReceiptAuthorization
	if err := json.Unmarshal(bz, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

func offerReceiptKeygen(args []string) {
	fs := flag.NewFlagSet("offer-receipt-keygen", flag.ExitOnError)
	out := fs.String("out", "offer-receipt.key", "file to write (mode 0600)")
	_ = fs.Parse(args)
	k, err := mldsa65.Generate()
	if err != nil {
		log.Fatal(err)
	}
	bz, err := mldsa65.MarshalKeyFile(k)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*out, bz, 0o600); err != nil {
		log.Fatal(err)
	}
	// The public half, to carry to wherever the payee's key is for
	// offer-receipt-authorize. It holds nothing secret.
	pub := *out + ".pub"
	if err := os.WriteFile(pub, []byte(k.Public().DIDKey()+"\n"), 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("wrote %s (ML-DSA-65) and its public kid in %s. Pass the key to the paywall as --offer-receipt-key; bind it with `paywall offer-receipt-authorize --pubkey-file %s` where the payee's key is.\n", *out, pub, pub)
}

const (
	headerPayer     = "X-Aether-Payer"
	headerPaymentTx = "X-Aether-Payment-Tx"
)

// withPayerHeaders tells the upstream who paid, from the settlement
// the paywall recorded.
func withPayerHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if payer, tx := paywall.Settlement(w.Header()); payer != "" || tx != "" {
			r.Header.Set(headerPayer, payer)
			r.Header.Set(headerPaymentTx, tx)
		}
		next.ServeHTTP(w, r)
	})
}

// newProxy forwards to target without the payment proof.
func newProxy(target *url.URL) *httputil.ReverseProxy {
	proxy := httputil.NewSingleHostReverseProxy(target)
	forward := proxy.Director
	proxy.Director = func(r *http.Request) {
		forward(r)
		r.Header.Del(paywall.HeaderPayment)
		r.Header.Del(paywall.HeaderPaymentSignature)
	}
	return proxy
}

// calls, if given and not nil: the first serves escrowed calls' records
// under paywall.CallPathPrefix, the second kept paid responses under
// paywall.PaidPathPrefix.
func newHandler(upstream, paid http.Handler, freePrefixes []string, manifest, withdraw, refund, approve http.Handler, calls ...http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// First, before anything is set on the request: the headers the
		// buyer's Connection header lists go now, with Connection itself,
		// or the proxy would remove them after the paywall has set its own.
		paywall.DropConnectionHeaders(r.Header)
		// Only the paywall may say who paid, and whose mandate it checked.
		r.Header.Del(headerPayer)
		r.Header.Del(headerPaymentTx)
		r.Header.Del(paywall.HeaderMandateOwner)
		// The path is checked once, before anything is decided by it:
		// which requests are free, what an invoice is issued for, and
		// what the upstream is sent. A "." or ".." segment, in any
		// spelling, is refused before a payment is asked for or looked
		// at: under a --free prefix it would reach a paid path for
		// nothing at an upstream that resolves it ("/help/../report"),
		// and under the paid root a path beside --upstream's own
		// ("/../other") at this paywall's price. Empty segments are
		// dropped, and then the upstream is sent the checked path's own
		// encoding, never bytes left over from the buyer's request line.
		clean, ok := paywall.CleanUpstreamPath(r.URL.Path)
		if !ok {
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}
		if clean != r.URL.Path {
			r.URL.Path, r.URL.RawPath = clean, ""
		}
		switch r.URL.Path {
		case paywall.ManifestPath:
			manifest.ServeHTTP(w, r)
			return
		case paywall.WithdrawPath:
			withdraw.ServeHTTP(w, r)
			return
		case refunds.Path:
			if refund != nil {
				refund.ServeHTTP(w, r)
				return
			}
		case refunds.ApprovePath:
			if approve != nil {
				approve.ServeHTTP(w, r)
				return
			}
		}
		if len(calls) > 0 && calls[0] != nil && strings.HasPrefix(r.URL.Path, paywall.CallPathPrefix) {
			calls[0].ServeHTTP(w, r)
			return
		}
		if len(calls) > 1 && calls[1] != nil && strings.HasPrefix(r.URL.Path, paywall.PaidPathPrefix) {
			calls[1].ServeHTTP(w, r)
			return
		}
		for _, p := range freePrefixes {
			if strings.HasPrefix(r.URL.Path, p) {
				upstream.ServeHTTP(w, r)
				return
			}
		}
		paid.ServeHTTP(w, r)
	})
}

// parseERC8004Agent reads "chainId:agentId" into the agent at ERC-8004's
// Identity Registry on that chain.
func parseERC8004Agent(s string) (*x402.ERC8004Agent, error) {
	chain, id, ok := strings.Cut(strings.TrimSpace(s), ":")
	c, err1 := strconv.ParseUint(chain, 10, 64)
	n, err2 := strconv.ParseUint(id, 10, 64)
	if !ok || err1 != nil || err2 != nil || c == 0 {
		return nil, fmt.Errorf("%q isn't chainId:agentId (e.g. 8453:1237117)", s)
	}
	registry, _ := erc8004.Registries(c)
	return &x402.ERC8004Agent{Registry: fmt.Sprintf("eip155:%d:%s", c, registry), AgentID: strconv.FormatUint(n, 10)}, nil
}

// baseConfig is the EVM offer from the --base-* flags.
func baseConfig(price, payTo, network, facilitator, cdpKeyFile string) *paywall.EVMConfig {
	amount, err := paywall.ParseUSDC(price)
	if err != nil {
		log.Fatalf("--base-usdc-price: %v", err)
	}
	net, ok := x402.EVMNetworkByName(network)
	if !ok {
		log.Fatalf("--base-network must be base or base-sepolia, not %q", network)
	}
	if !x402.ValidEVMAddress(payTo) {
		log.Fatalf("--base-pay-to %q: want the 0x address that receives the USDC", payTo)
	}
	if facilitator == "" {
		facilitator = x402.CDPFacilitatorURL
		if net == x402.NetworkBaseSepolia {
			facilitator = x402.PublicTestFacilitatorURL
		}
	}
	u, err := url.Parse(facilitator)
	loopback := u != nil && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")
	if err != nil || u.Host == "" || !(u.Scheme == "https" || u.Scheme == "http" && loopback) {
		log.Fatalf("--base-facilitator %q: want an https URL (http only on this machine)", facilitator)
	}
	fac := &x402.RemoteFacilitator{URL: facilitator, HTTP: &http.Client{Timeout: 90 * time.Second}}
	if cdpKeyFile != "" {
		key, err := x402.LoadCDPKey(cdpKeyFile)
		if err != nil {
			log.Fatalf("--cdp-key-file: %v", err)
		}
		fac.Authorize = key.Authorize
	} else if facilitator == x402.CDPFacilitatorURL {
		log.Fatal("Coinbase's facilitator needs --cdp-key-file (a Coinbase Developer Platform API key)")
	}
	return &paywall.EVMConfig{Network: net, PayTo: payTo, Price: amount, Facilitator: fac}
}

// cdpProbe is what a facilitator answered to GET /supported signed with a
// Coinbase Developer Platform key. Nothing of the key is in it but its id
// and algorithm.
type cdpProbe struct {
	KeyID, Algorithm string
	URL, SignedFor   string
	Status           int
	Body             string // the first 4 KiB: the networks it settles, or Coinbase's own reason for refusing
	ServerDate       string
}

// probeCDPKey asks a facilitator's GET /supported with the key in path.
// That request settles nothing and moves nothing: it only shows whether
// Coinbase accepts the key from this machine. `paywall check-cdp-key`
// and `paywall preflight` both run it, so they can't disagree.
func probeCDPKey(path, facilitator string, client *http.Client) (cdpProbe, error) {
	key, err := x402.LoadCDPKey(path)
	if err != nil {
		return cdpProbe{}, err
	}
	alg, _ := key.Algorithm()
	p := cdpProbe{KeyID: key.ID, Algorithm: alg}
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(facilitator, "/")+"/supported", nil)
	if err != nil {
		return p, err
	}
	if err := key.Authorize(req); err != nil {
		return p, err
	}
	p.URL, p.SignedFor = req.URL.String(), req.Method+" "+req.URL.Host+req.URL.Path
	resp, err := client.Do(req)
	if err != nil {
		return p, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	p.Status, p.Body, p.ServerDate = resp.StatusCode, strings.TrimSpace(string(body)), resp.Header.Get("Date")
	return p, nil
}

// checkCDPKey asks a facilitator's GET /supported with a Coinbase Developer
// Platform key and prints what came back: the status and Coinbase's own
// error text on a refusal (which says why), or the networks it settles.
// It prints nothing of the key but its id and algorithm.
func checkCDPKey(args []string) {
	fs := flag.NewFlagSet("check-cdp-key", flag.ExitOnError)
	facilitator := fs.String("facilitator", x402.CDPFacilitatorURL, "facilitator base URL")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: paywall check-cdp-key [--facilitator URL] <key file>")
	}
	p, err := probeCDPKey(fs.Arg(0), *facilitator, &http.Client{Timeout: 30 * time.Second})
	if p.KeyID != "" {
		fmt.Printf("key id %s, %s\n", p.KeyID, p.Algorithm)
	}
	if p.URL != "" {
		fmt.Printf("GET %s (signed for %q at %s)\n", p.URL, p.SignedFor, time.Now().UTC().Format(time.RFC3339))
	}
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("HTTP %d\n%s\n", p.Status, p.Body)
	if p.Status != http.StatusOK {
		if p.ServerDate != "" {
			fmt.Printf("server Date: %s (a clock off by more than a minute also gets 401)\n", p.ServerDate)
		}
		os.Exit(1)
	}
}
