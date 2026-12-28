// cmd/explorer/main.go
//
// A read-only JSON API for Aether's block explorer frontend
// (explorer-web/). Queries real chain state via gRPC (x/pow,
// x/governance, bank) and CometBFT RPC (latest height) on every
// request -- no caching at this scale.
//
// This used to render server-side HTML directly; that moved to a real
// React frontend (see explorer-web/README.md), so this binary's only
// job now is serving JSON.
//
// Usage:
//
//	go run ./cmd/explorer --grpc localhost:9090 --rpc http://localhost:26657 --port 8081
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/governance"
	"github.com/whoyoujoshin/aether/x/pow"
)

func init() {
	app.SetAddressPrefixes()
}

var (
	grpcEndpoint string
	rpcEndpoint  string
)

// --- shared helpers ---

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func withCORS(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h(w, r)
	}
}

func fetchLatestHeight(rpcAddr string) (int64, error) {
	resp, err := nodeHTTP.Get(rpcAddr + "/status")
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	var status struct {
		Result struct {
			SyncInfo struct {
				LatestBlockHeight string `json:"latest_block_height"`
			} `json:"sync_info"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		return 0, err
	}
	return strconv.ParseInt(status.Result.SyncInfo.LatestBlockHeight, 10, 64)
}

// --- GET /api/stats ---

type statsResponse struct {
	LatestHeight    int64  `json:"latestHeight"`
	Difficulty      string `json:"difficulty"`
	BlockReward     string `json:"blockReward"`
	CurrentEpoch    int64  `json:"currentEpoch"`
	TreasuryBalance string `json:"treasuryBalance"`
	statsExtrasDTO
}

func handleStats(w http.ResponseWriter, r *http.Request) {
	height, err := fetchLatestHeight(rpcEndpoint)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("failed to fetch latest height: %w", err))
		return
	}

	conn, err := newGRPC()
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("failed to connect to gRPC server: %w", err))
		return
	}
	defer conn.Close()

	ctx := context.Background()
	resp := statsResponse{LatestHeight: height}

	powClient := pow.NewQueryClient(conn)
	if diffResp, err := powClient.Difficulty(ctx, &pow.QueryDifficultyRequest{}); err == nil {
		resp.Difficulty = diffResp.Difficulty
	}
	if rewardResp, err := powClient.BlockReward(ctx, &pow.QueryBlockRewardRequest{}); err == nil {
		resp.BlockReward = rewardResp.BlockReward
	}
	if epochResp, err := powClient.CurrentEpoch(ctx, &pow.QueryCurrentEpochRequest{}); err == nil {
		resp.CurrentEpoch = epochResp.Epoch
	}

	resp.statsExtrasDTO = statsExtras(ctx, conn)

	bankClient := banktypes.NewQueryClient(conn)
	treasuryAddr := authtypes.NewModuleAddress("treasury")
	if balResp, err := bankClient.AllBalances(ctx, &banktypes.QueryAllBalancesRequest{Address: treasuryAddr.String()}); err == nil {
		if len(balResp.Balances) > 0 {
			resp.TreasuryBalance = balResp.Balances.String()
		} else {
			resp.TreasuryBalance = "0uaeth"
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

// --- GET /api/blocks ---
//
// Returns the most recent blocks (newest first). CometBFT's own
// BlockchainInfo RPC caps this at 20 regardless of the range requested,
// so there's no separate limit param to plumb through.

func handleBlocks(w http.ResponseWriter, r *http.Request) {
	rpcClient, err := newRPC()
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("failed to create RPC client: %w", err))
		return
	}

	ctx := context.Background()
	status, err := rpcClient.Status(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("failed to fetch chain status: %w", err))
		return
	}
	latest := status.SyncInfo.LatestBlockHeight

	info, err := rpcClient.BlockchainInfo(ctx, 1, latest)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("failed to fetch recent blocks: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, toBlockSummaryDTOs(info.BlockMetas))
}

// --- GET /api/block?height= ---

func handleBlock(w http.ResponseWriter, r *http.Request) {
	heightStr := r.URL.Query().Get("height")
	height, err := strconv.ParseInt(heightStr, 10, 64)
	if err != nil || height < 1 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid height %q", heightStr))
		return
	}

	rpcClient, err := newRPC()
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("failed to create RPC client: %w", err))
		return
	}

	result, err := rpcClient.Block(context.Background(), &height)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("failed to fetch block %d: %w", height, err))
		return
	}
	if result.Block == nil {
		writeError(w, http.StatusNotFound, fmt.Errorf("block %d not found", height))
		return
	}
	writeJSON(w, http.StatusOK, blockExtras(r.Context(), rpcClient, toBlockDetailDTO(result), result.Block))
}

// --- GET /api/validators ---

func handleValidators(w http.ResponseWriter, r *http.Request) {
	conn, err := newGRPC()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	defer conn.Close()

	powClient := pow.NewQueryClient(conn)
	resp, err := powClient.ValidatorInfo(context.Background(), &pow.QueryValidatorInfoRequest{})
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, toValidatorInfoDTOs(resp.Validators))
}

// --- GET /api/leaderboard?epoch= ---

func handleLeaderboard(w http.ResponseWriter, r *http.Request) {
	var epoch int64
	if q := r.URL.Query().Get("epoch"); q != "" {
		parsed, err := strconv.ParseInt(q, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid epoch %q", q))
			return
		}
		epoch = parsed
	}

	conn, err := newGRPC()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	defer conn.Close()

	powClient := pow.NewQueryClient(conn)
	resp, err := powClient.MinerLeaderboard(context.Background(), &pow.QueryMinerLeaderboardRequest{Epoch: epoch})
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, toLeaderboardDTO(resp))
}

// --- GET /api/proposals ---

func handleProposals(w http.ResponseWriter, r *http.Request) {
	conn, err := newGRPC()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	defer conn.Close()

	govClient := governance.NewQueryClient(conn)
	resp, err := govClient.Proposals(context.Background(), &governance.QueryProposalsRequest{})
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, toProposalDTOs(resp.Proposals))
}

// --- GET /api/proposals/tally?id= ---

func handleProposalTally(w http.ResponseWriter, r *http.Request) {
	idStr := r.URL.Query().Get("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid proposal id %q", idStr))
		return
	}

	conn, err := newGRPC()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	defer conn.Close()

	govClient := governance.NewQueryClient(conn)
	ctx := context.Background()

	tally, err := govClient.Tally(ctx, &governance.QueryTallyRequest{ProposalId: id})
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	votes, err := govClient.Votes(ctx, &governance.QueryVotesRequest{ProposalId: id})
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}

	writeJSON(w, http.StatusOK, tallyResponse{Tally: toTallyDTO(tally), Votes: toVoteDTOs(votes.Votes)})
}

// --- GET /api/recent-transactions?limit= ---

func handleRecentTransactions(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if q := r.URL.Query().Get("limit"); q != "" {
		parsed, err := strconv.Atoi(q)
		if err != nil || parsed < 0 {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid limit %q", q))
			return
		}
		limit = parsed
	}
	if limit == 0 || limit > recentMaxLimit {
		limit = recentMaxLimit
	}

	// Read from the newest blocks, never a tx search (recent.go).
	rpc, err := newRPC()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	txs, err := recentTxs.recent(r.Context(), rpcRecentSource{rpc: rpc, endpoint: rpcEndpoint}, limit)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, toRecentTransactionDTOs(txs))
}

// --- GET /api/address?addr= ---

type addressResponse struct {
	Address string `json:"address"`
	Balance string `json:"balance"` // uaeth
	// Balances is every token the address holds, AETH first, each with
	// its asset when the explorer knows it.
	Balances     []coinDTO        `json:"balances"`
	Transactions []transactionDTO `json:"transactions"`
	addressExtrasDTO
}

func handleAddress(w http.ResponseWriter, r *http.Request) {
	addr := r.URL.Query().Get("addr")
	if addr == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("missing 'addr' query parameter"))
		return
	}

	client, err := newWalletClient()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	defer client.Close()

	balance, err := client.GetBalance(addr)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("failed to fetch balance (is this a valid address?): %w", err))
		return
	}

	txs, err := client.GetTransactionHistory(addr, 20)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("failed to fetch transaction history: %w", err))
		return
	}

	writeJSON(w, http.StatusOK, addressResponse{
		Address:          addr,
		Balance:          balance.AmountOf("uaeth").String(),
		Balances:         coinDTOs(balance),
		Transactions:     toTransactionDTOs(txs),
		addressExtrasDTO: addressExtras(r.Context(), addr),
	})
}

// --- GET /api/tx?hash= ---

// handleSearch inspects a single, shared search box's input and
// reports which kind of page it resolves to -- an address (real
// bech32 prefix) or a transaction hash (hex string) -- so the frontend
// can navigate client-side rather than the backend issuing a redirect.
func handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("empty query"))
		return
	}

	if strings.HasPrefix(q, "aether1") {
		writeJSON(w, http.StatusOK, searchResponse{Kind: "address", Value: q})
		return
	}

	if h, err := strconv.ParseInt(q, 10, 64); err == nil && h > 0 && len(q) < 32 {
		writeJSON(w, http.StatusOK, searchResponse{Kind: "block", Value: strconv.FormatInt(h, 10)})
		return
	}

	hexCandidate := strings.TrimPrefix(strings.TrimPrefix(q, "0x"), "0X")
	isHex := len(hexCandidate) >= 32
	for _, c := range hexCandidate {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			isHex = false
			break
		}
	}
	if isHex {
		writeJSON(w, http.StatusOK, searchResponse{Kind: "tx", Value: hexCandidate})
		return
	}

	writeJSON(w, http.StatusOK, searchResponse{Kind: "address", Value: q})
}

func handleTx(w http.ResponseWriter, r *http.Request) {
	hash := r.URL.Query().Get("hash")
	if hash == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("missing 'hash' query parameter"))
		return
	}

	client, err := newWalletClient()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	defer client.Close()

	detail, err := client.GetTransactionByHash(hash)
	if err != nil {
		writeError(w, http.StatusNotFound, fmt.Errorf("transaction not found: %w", err))
		return
	}
	out, err := txExtras(r.Context(), toTransactionDetailDTO(detail))
	if err != nil {
		// The summary above already came from the node; the decoded
		// messages and events are extras, not worth failing the page over.
		log.Printf("tx %s: decoded detail unavailable: %v", hash, err)
	}
	writeJSON(w, http.StatusOK, out)
}

// notFoundInterceptor lets spaFallback ask "would the wrapped handler
// have 404'd?" without ever constructing a filesystem path from the
// request itself -- that's left entirely to http.FileServer/http.Dir,
// which already sanitizes against path traversal. It swallows the
// 404 response body so callers can substitute their own.
type notFoundInterceptor struct {
	http.ResponseWriter
	notFound bool
}

func (w *notFoundInterceptor) WriteHeader(status int) {
	if status == http.StatusNotFound {
		w.notFound = true
		// http.Error set these for its plain-text 404 before calling
		// WriteHeader; left in place they'd label the index.html served
		// instead as text/plain, and browsers would show raw HTML on
		// any direct link or refresh of a client-side route.
		h := w.ResponseWriter.Header()
		h.Del("Content-Type")
		h.Del("X-Content-Type-Options")
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *notFoundInterceptor) Write(b []byte) (int, error) {
	if w.notFound {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// spaFallback serves the file at the requested path when it exists on
// disk (JS/CSS bundles, images, etc.), and falls back to index.html
// otherwise -- react-router's client-side routes (e.g. /validators,
// /tx/:hash) have no matching file, so without this a direct
// navigation or page refresh on one of those paths 404s instead of
// loading the app.
//
// A missing path that names a file (its last segment has an extension,
// e.g. /openapi.json, /x402.json, /favicon.svg) is a real 404 instead:
// no client-side route has a dot in it (heights, hashes and addresses
// don't), and tools that probe for such files read a 200 with HTML as
// a broken file rather than an absent one (x402 Doctor reported
// /openapi.json as "exists but isn't valid JSON").
func spaFallback(staticDir string, fileServer http.Handler) http.Handler {
	indexPath := filepath.Join(staticDir, "index.html")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nfw := &notFoundInterceptor{ResponseWriter: w}
		fileServer.ServeHTTP(nfw, r)
		if !nfw.notFound {
			return
		}
		if path.Ext(r.URL.Path) != "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, indexPath)
	})
}

func main() {
	flag.StringVar(&grpcEndpoint, "grpc", "localhost:9090", "node gRPC endpoint")
	flag.StringVar(&rpcEndpoint, "rpc", "http://localhost:26657", "node CometBFT RPC endpoint")
	port := flag.String("port", "8081", "HTTP port to serve the API on")
	listen := flag.String("listen", "", "address to bind (default: every interface); 127.0.0.1 behind a reverse proxy such as Caddy")
	staticDir := flag.String("static", "", "optional path to explorer-web's built static assets to serve alongside the API")
	flag.StringVar(&chainID, "chain-id", wallet.DefaultNetwork.ChainID, "chain ID listed services must be on")
	flag.BoolVar(&directoryAllowPrivate, "directory-allow-private", false, "fetch service manifests from private/loopback addresses (local devnets only)")
	flag.StringVar(&publicRPC, "public-rpc", "", "RPC endpoint to advertise to agents at /api/agents (default: the network's public one on aether-1)")
	flag.StringVar(&publicGRPC, "public-grpc", "", "gRPC endpoint to advertise to agents (default: the network's public one on aether-1)")
	flag.StringVar(&publicFaucet, "public-faucet", "", "faucet URL to advertise to agents (default: none)")
	flag.StringVar(&publicA2A, "public-a2a", "", "public A2A JSON-RPC endpoint (agentmcp --http's /a2a behind the proxy, e.g. https://explorer.example/a2a) to describe in /.well-known/agent-card.json; empty: no card")
	flag.StringVar(&publicMCP, "public-mcp", "", "public read-only MCP endpoint (agentmcp --http behind the proxy, e.g. https://explorer.example/mcp) to advertise in /.well-known/mcp/server-card.json and /api/agents; empty: none")
	erc8004IDs := flag.String("erc8004-registrations", "", `Aether's ERC-8004 agent ids, as chainId:agentId (e.g. "8453:1234,1:567"), listed in /.well-known/agent-registration.json once registered (docs/ERC-8004.md); the file is served whenever --public-mcp is set`)
	flag.StringVar(&publicSeed, "public-seed", "", "seed node (id@host:port) to advertise (default: none)")
	flag.StringVar(&ibcRPCEndpoint, "ibc-rpc", "", "CometBFT RPC of an IBC chain drawn as the helix's second strand. Comma-separated for several chains; the first is drawn by default and the rest are picked with ?peer=. A chain may list fallback RPCs after pipes (primary|fallback), tried in order when the previous refuses or times out; the last good read is kept for six hours if every one fails (empty: Aether only)")
	flag.StringVar(&ibcName, "ibc-name", "", "display name for each --ibc-rpc chain, comma-separated in the same order (default: its chain ID)")
	flag.StringVar(&faucetAPI, "faucet-api", "", "faucet the Faucet page uses through /api/faucet/, e.g. http://127.0.0.1:8080 (it must trust this explorer in its --trusted-proxies); empty: shown as unavailable")
	flag.StringVar(&nodeLocationsPath, "node-locations", "", "JSON file placing validators and miners on the Validators globe (see docs/EXPLORER-LOCATIONS.md); empty: no operator pins. Not written by the explorer")
	flag.StringVar(&optInLocationsPath, "opt-in-locations", "", "JSON file of locations accounts opt into from Aether Pay or the web miner; merged with --node-locations. The explorer writes this file; a cron job must not")
	flag.StringVar(&locationDenylistPath, "location-denylist", "", "addresses, one per line, that cannot opt a location in or out (# starts a comment). Ops puts the founder address here")
	flag.StringVar(&geoDBPath, "geoip-db", "", "MaxMind GeoLite2-City or GeoLite2-Country .mmdb used to place an opted-in account; empty: opt-in is refused. The address is not stored")
	flag.StringVar(&publicTestWallet, "public-test-wallet", "", "hosted test wallet MCP endpoint (agentmcp --sandbox-http behind the proxy, e.g. https://explorer.example/sandbox/mcp) to advertise in /api/agents; empty: none")
	flag.Int64Var(&questStart, "quest-start", 0, "height the agent quest counts from (joins and steps before it don't count)")
	usdc := wallet.USDCFlags(flag.CommandLine, wallet.USDCSetting{}) // labels that USDC; other tokens show by denom
	registerPriceFlags(flag.CommandLine)
	registerJobFlags(flag.CommandLine)
	registerArenaFlags(flag.CommandLine)
	flag.Parse()
	if err := checkPriceFlags(); err != nil {
		log.Fatal(err)
	}
	var err error
	if erc8004Registrations, err = parseERC8004Registrations(*erc8004IDs); err != nil {
		log.Fatal(err)
	}
	if assets, err = wallet.NewAssetsFor(wallet.USDCForChain(chainID, *usdc)); err != nil {
		log.Fatal(err)
	}
	resolvePublicEndpoints()
	resolveArenaEndpoints()

	// Deliberately use our own dedicated mux, never the shared global
	// http.DefaultServeMux -- the same real issue found live in the
	// faucet: a transitive dependency silently registers Go's pprof
	// debug handlers on the global default mux as an import side
	// effect. Passing nil to ListenAndServe meant this public
	// dashboard was unknowingly also serving full profiling/heap-dump
	// endpoints to the internet.
	mux := http.NewServeMux()

	for _, rt := range apiRoutes() {
		mux.HandleFunc(rt.path, withCORS(withNodeLimit(rt.handler)))
	}
	mux.HandleFunc("/api/openapi.json", withCORS(withNodeLimit(handleOpenAPI)))
	// The same document where tools look for one by convention.
	mux.HandleFunc("/openapi.json", withCORS(withNodeLimit(handleOpenAPI)))
	registerMineSubmit(mux)
	if err := registerFaucetProxy(mux); err != nil {
		log.Fatalf("--faucet-api: %v", err)
	}
	registerDiscovery(mux)
	mux.HandleFunc("/llms.txt", handleLLMsTxt)
	mux.HandleFunc("/robots.txt", handleRobotsTxt)
	mux.HandleFunc("/sitemap.xml", handleSitemap)
	mux.HandleFunc(jobFeedPath, withCORS(withNodeLimit(handleJobFeed)))
	mux.HandleFunc("/start.md", handleStartMd)
	mux.HandleFunc("/.well-known/mcp/server-card.json", withCORS(handleServerCard))
	mux.HandleFunc("/.well-known/mcp.json", withCORS(handleServerCard))
	mux.HandleFunc("/.well-known/agent-card.json", withCORS(handleAgentCard))
	// Older A2A clients still probe agent.json; same card, same 404 when
	// --public-a2a is unset.
	mux.HandleFunc("/.well-known/agent.json", withCORS(handleAgentCard))
	mux.HandleFunc("/.well-known/agent-registration.json", withCORS(handleERC8004Registration))
	// Any other /.well-known/ path is a 404, not the SPA's index.html:
	// crawlers probe these (agent-card.json, ai-plugin.json, ...) and a
	// 200 with HTML reads as a broken card rather than an absent one.
	mux.HandleFunc("/.well-known/", http.NotFound)

	// Optional: serve explorer-web's built static assets from the same
	// process/port, so production deploys are a single binary + one
	// static directory rather than two separately-run servers. In dev,
	// leave --static unset and run explorer-web's own Vite dev server
	// (which proxies /api to this process) instead.
	if *staticDir != "" {
		fileServer := http.FileServer(http.Dir(*staticDir))
		mux.Handle("/", spaFallback(*staticDir, fileServer))
	}

	addr := net.JoinHostPort(*listen, *port)
	log.Printf("Aether explorer API listening on %s (querying gRPC %s, RPC %s)", addr, grpcEndpoint, rpcEndpoint)
	go warmDirectory()
	// Every handler answers well inside these: node calls give up after
	// nodeCallTimeout and the directory's reads after a minute. A client
	// too slow to send its request or take its answer is dropped rather
	// than holding a connection.
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	log.Fatal(srv.ListenAndServe())
}
