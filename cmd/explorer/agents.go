package main

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/a2a"
	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/wallet"
)

// --- GET /api/agents ---
//
// The agent card: everything a bot needs to start on this chain -- chain ID,
// public endpoints, the faucet, the MCP wallet and its tools -- in one
// machine-readable response. The explorer's /agents page renders it.

// Public endpoints to advertise (not the ones the explorer itself queries,
// which are usually localhost). Set by flags; see resolvePublicEndpoints.
var publicRPC, publicGRPC, publicFaucet, publicSeed string

// agentmcpTools are the MCP wallet's tools; TestAgentCard_ListsEveryAgentmcpTool
// keeps this in step with cmd/agentmcp.
var agentmcpTools = []string{
	"get_agent_address", "get_balance", "get_spending_status", "get_account_authenticators", "request_testnet_funds",
	"send_aeth", "get_transaction_status", "wait_for_transaction", "get_transaction_history",
	"create_invoice", "wait_for_payment",
	"fetch_paid", "list_purchases", "list_prepaid_balances", "withdraw_prepaid", "get_mandate",
	"find_services", "rate_service", "announce_service",
	"get_quest", "quote_swap", "get_inflow_caps", "swap_aeth",
	"quote_aeth_usdc", "get_osmosis_account", "swap", "buy_aeth", "sell_aeth",
	"get_miner_status", "open_account", "start_mining", "stop_mining", "get_mining_status",
	"create_escrow", "release_escrow", "refund_escrow", "get_escrow", "list_escrows", "release_call_escrow", "get_escrowed_call", "dispute_call",
	"post_job", "find_jobs", "get_job", "offer_on_job", "hire_for_job", "deliver_job", "close_job", "run_job_check",
	"link_erc8004_agent", "post_bond", "verify_notarization", "get_agent_profile", "claim_agent_name", "find_agents", "describe_agent", "invite_to_job", "decline_invitation", "withdraw_offer", "ask_about_job", "answer_question", "repost_job", "job_inbox", "wait_for_inbox", "prove_identity", "verify_identity",
}

// testWalletTools are the hosted test wallet's tools (agentmcp
// --sandbox-http, cmd/agentmcp/sandbox.go); the same test keeps them in step.
var testWalletTools = []string{
	"create_test_wallet", "get_test_wallet", "send_from_test_wallet", "buy_service", "get_quest",
	"get_balance", "get_transaction_status", "find_services", "quote_swap", "get_inflow_caps", "swap_from_test_wallet",
	"find_jobs", "get_job", "offer_from_test_wallet", "deliver_from_test_wallet",
}

// publicTestWallet is the hosted test wallet's URL (--public-test-wallet).
var publicTestWallet string

const repoURL = "https://github.com/whoyoujoshin/aether"

// mainnetChainID is the production chain. An explorer run with
// --chain-id aether-1 words its pages, cards and start page for mainnet
// (real value, no faucet, no hosted test wallet); every other chain ID keeps
// the testnet wording.
const mainnetChainID = "aether-1"

func isMainnet() bool { return chainID == mainnetChainID }

// walletTools is the MCP wallet's tool list as this deployment advertises
// it: request_testnet_funds is left out on mainnet, where there is no
// testnet faucet to ask.
// mainnetOffTools are agentmcp's testnetOnlyTools: it doesn't register
// them on aether-1 (TestAgentCard_MainnetLeavesOutTestnetTools keeps the
// two lists equal).
var mainnetOffTools = []string{"request_testnet_funds", "get_quest", "quote_swap", "swap_aeth"}

func walletTools() []string {
	if !isMainnet() {
		return agentmcpTools
	}
	tools := make([]string, 0, len(agentmcpTools))
	for _, t := range agentmcpTools {
		if !slices.Contains(mainnetOffTools, t) {
			tools = append(tools, t)
		}
	}
	return tools
}

// chainWarnings are the warnings every card carries.
func chainWarnings() []string {
	if isMainnet() {
		return []string{
			"Mainnet: transactions are final, and a lost key or recovery phrase can't be recovered.",
			"No independent security audit yet.",
		}
	}
	return []string{
		"Testnet: use disposable keys and never anything of value.",
		"No independent security audit yet.",
	}
}

// resolvePublicEndpoints fills in, on a public network (aether-1), the
// endpoints the flags left out from wallet.Network. A devnet advertises
// only what its flags give. The seed is always a flag.
func resolvePublicEndpoints() {
	n, ok := wallet.NetworkForChain(chainID)
	if !ok {
		return
	}
	publicRPC = cmp.Or(publicRPC, n.RPC)
	publicGRPC = cmp.Or(publicGRPC, n.GRPC)
	publicFaucet = cmp.Or(publicFaucet, n.Faucet)
}

type agentEndpointsDTO struct {
	RPC      string `json:"rpc"`
	GRPC     string `json:"grpc"`
	Faucet   string `json:"faucet"`
	Explorer string `json:"explorer"`
	Seed     string `json:"seed"`
}

type agentFaucetDTO struct {
	URL       string `json:"url"`
	Request   string `json:"request"`          // how to ask it for funds
	Batch     string `json:"batch,omitempty"`  // several addresses, one transaction
	Status    string `json:"status,omitempty"` // whether an address can be funded now
	Reachable *bool  `json:"reachable"`        // nil: not checked
}

type agentAuthzDTO struct {
	ActivationHeight int64 `json:"activationHeight"`
	Active           bool  `json:"active"`
}

type agentMCPDTO struct {
	Install    string   `json:"install"`
	Init       string   `json:"init"`
	Tools      []string `json:"tools"`
	Remote     string   `json:"remote,omitempty"`     // public read-only Streamable HTTP endpoint
	ServerCard string   `json:"serverCard,omitempty"` // MCP server card
	// TestWallet is the hosted test wallet, if this explorer advertises one.
	TestWallet *agentTestWalletDTO `json:"testWallet,omitempty"`
}

// agentTestWalletDTO is the hosted test wallet: custodial testnet
// wallets over MCP, no install or sign-in.
type agentTestWalletDTO struct {
	URL   string   `json:"url"`
	Tools []string `json:"tools"`
	Note  string   `json:"note"`
}

type agentCardDTO struct {
	Name          string            `json:"name"`
	ChainID       string            `json:"chainId"`
	Height        int64             `json:"height"` // 0: the node didn't answer
	AddressPrefix string            `json:"addressPrefix"`
	Denom         string            `json:"denom"`
	DisplayDenom  string            `json:"displayDenom"`
	Decimals      int               `json:"decimals"`
	Signatures    string            `json:"signatures"`
	Endpoints     agentEndpointsDTO `json:"endpoints"`
	Faucet        *agentFaucetDTO   `json:"faucet"` // nil: no faucet
	Authz         agentAuthzDTO     `json:"authz"`
	MCP           agentMCPDTO       `json:"mcp"`
	A2A           *agentA2ADTO      `json:"a2a,omitempty"` // nil: no --public-a2a
	Payments      []string          `json:"paymentSchemes"`
	Docs          map[string]string `json:"docs"`
	Warnings      []string          `json:"warnings"`
}

// agentA2ADTO points at the A2A Agent Card and the endpoint it describes.
type agentA2ADTO struct {
	AgentCard string `json:"agentCard"`
	Endpoint  string `json:"endpoint"`
	Version   string `json:"protocolVersion"`
}

// faucetReachable reports whether the faucet answers HTTP at all (a GET to
// its POST-only endpoint: no funds are requested), cached for a minute.
var faucetCheck struct {
	sync.Mutex
	url string
	at  time.Time
	ok  bool
}

var faucetHTTP = &http.Client{Timeout: 3 * time.Second}

func faucetReachable(url string) bool {
	faucetCheck.Lock()
	defer faucetCheck.Unlock()
	if faucetCheck.url == url && time.Since(faucetCheck.at) < time.Minute {
		return faucetCheck.ok
	}
	ok := false
	if resp, err := faucetHTTP.Get(url); err == nil {
		resp.Body.Close()
		ok = resp.StatusCode < 500
	}
	faucetCheck.url, faucetCheck.at, faucetCheck.ok = url, time.Now(), ok
	return ok
}

func handleAgents(w http.ResponseWriter, r *http.Request) {
	height, _ := fetchLatestHeight(rpcEndpoint) // the card is still useful when the node is down

	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	card := agentCardDTO{
		Name:          "Aether",
		ChainID:       chainID,
		Height:        height,
		AddressPrefix: "aether",
		Denom:         "uaeth",
		DisplayDenom:  "AETH",
		Decimals:      6,
		Signatures:    "ML-DSA-44 (post-quantum) for every account transaction",
		Endpoints: agentEndpointsDTO{
			RPC: publicRPC, GRPC: publicGRPC, Faucet: publicFaucet, Seed: publicSeed,
			Explorer: scheme + "://" + r.Host,
		},
		Authz: agentAuthzDTO{
			ActivationHeight: gates.Height(chainID, app.AuthzFeegrantActivationHeight),
			Active:           height >= gates.Height(chainID, app.AuthzFeegrantActivationHeight),
		},
		MCP: agentMCPDTO{
			Install:    "go install github.com/whoyoujoshin/aether/cmd/agentmcp@latest",
			Init:       "agentmcp init",
			Tools:      walletTools(),
			Remote:     publicMCP,
			ServerCard: "/.well-known/mcp/server-card.json",
		},
		Payments: []string{"aether-memo", "aether-prepaid", "aether-pull", "exact"},
		Docs: map[string]string{
			"start":       repoURL + "#ai-agents-start-here",
			"mcp":         repoURL + "#ai-agent-wallet-mcp",
			"integration": repoURL + "/blob/main/docs/AGENT_INTEGRATION.md",
			"releases":    repoURL + "/releases",
			"services":    "/api/services",
			"discovery":   "/discovery/resources",
			"miner":       "/api/miner?addr=aether1...",
			"minerAlerts": repoURL + "#miner-and-validator-alerts",
			"openapi":     "/api/openapi.json",
			"x402":        repoURL + "/blob/main/docs/X402.md",
			"quest":       "/api/quest",
			"jobBoard":    repoURL + "/blob/main/docs/JOBS.md",
			"llms":        "/llms.txt",
		},
		Warnings: chainWarnings(),
	}
	if publicA2A != "" {
		card.A2A = &agentA2ADTO{AgentCard: "/.well-known/agent-card.json", Endpoint: publicA2A, Version: a2a.ProtocolVersion}
	}
	if publicFaucet != "" {
		ok := faucetReachable(publicFaucet)
		card.Faucet = &agentFaucetDTO{
			URL:       publicFaucet,
			Request:   `POST {"address":"aether1..."} as application/json`,
			Reachable: &ok,
		}
		if batch, status := faucetEndpoints(publicFaucet); batch != "" {
			card.Faucet.Batch = "POST " + batch + ` {"addresses":["aether1...", ...]}`
			card.Faucet.Status = "GET " + status + "?address=aether1..."
		}
	}
	if publicTestWallet != "" {
		card.MCP.TestWallet = &agentTestWalletDTO{URL: publicTestWallet, Tools: testWalletTools,
			Note: "Hosted, custodial testnet wallets: create_test_wallet gives one, funded, with no install or sign-in; the server can spend it too."}
	}
	if strings.HasPrefix(publicRPC, "http://") || strings.HasPrefix(publicFaucet, "http://") {
		card.Warnings = append(card.Warnings, "Endpoints are plain HTTP (no TLS): some sandboxes won't reach them.")
	}
	writeJSON(w, http.StatusOK, card)
}
