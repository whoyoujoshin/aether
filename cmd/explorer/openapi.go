package main

import (
	"encoding/json"
	"fmt"
	"github.com/whoyoujoshin/aether/agentprofile"
	"net/http"
	"reflect"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/whoyoujoshin/aether/wallet"
)

// --- GET /api/openapi.json ---
//
// The explorer's API as an OpenAPI 3.1 document, so an agent (or any
// tool that reads OpenAPI) can call it without reading this source.
// Response schemas are generated from the very types the handlers
// encode, and apiRoutes is also what main registers, so the document
// can't list a route that doesn't exist or miss one that does.

type apiParam struct {
	name, description, example string
	required, integer          bool
}

type apiRoute struct {
	path        string
	handler     http.HandlerFunc
	tag         string
	summary     string
	description string
	params      []apiParam
	response    reflect.Type // the 200 body
}

func typeOf[T any]() reflect.Type { return reflect.TypeFor[T]() }

func apiMethod(path string) string {
	switch path {
	case "/api/verify/ruling", "/api/verify/notary", "/api/arena/compose", "/api/agent/verify":
		return "post"
	default:
		return "get"
	}
}

// Named bodies for handlers that answer with an ad hoc map.
type (
	tallyResponse struct {
		Tally tallyDTO  `json:"tally"`
		Votes []voteDTO `json:"votes"`
	}
	searchResponse struct {
		Kind  string `json:"kind"` // address, block or tx
		Value string `json:"value"`
	}
	servicesResponse struct {
		DirectoryAddress string       `json:"directoryAddress"`
		Services         []serviceDTO `json:"services"`
	}
)

var addrParam = apiParam{name: "addr", description: "a bech32 account address", example: "aether1...", required: true}

func apiRoutes() []apiRoute {
	return []apiRoute{
		{"/api/agents", handleAgents, "agents", "Everything an agent needs to start",
			"Chain ID, public endpoints, the faucet, the MCP wallet and its tools, payment schemes and docs, in one response.",
			nil, typeOf[agentCardDTO]()},
		{"/api/stats", handleStats, "chain", "Chain at a glance",
			"Latest height, difficulty, block reward, current epoch, treasury balance and more.",
			nil, typeOf[statsResponse]()},
		{"/api/blocks", handleBlocks, "chain", "Recent blocks, newest first", "Up to 20 blocks.", nil, typeOf[[]blockSummaryDTO]()},
		{"/api/block", handleBlock, "chain", "One block", "",
			[]apiParam{{name: "height", description: "block height", example: "120000", required: true, integer: true}}, typeOf[blockExtrasDTO]()},
		{"/api/recent-transactions", handleRecentTransactions, "chain", "Recent transactions, newest first", "",
			[]apiParam{{name: "limit", description: "how many (default 20)", example: "20", integer: true}}, typeOf[[]recentTransactionDTO]()},
		{"/api/tx", handleTx, "chain", "One transaction, decoded",
			"Result code, gas, events, transfers and decoded messages. 404 until the transaction is in a block.",
			[]apiParam{{name: "hash", description: "transaction hash, hex", example: "A1B2...", required: true}}, typeOf[txExtrasDTO]()},
		{"/api/search", handleSearch, "chain", "Classify a search term",
			"Says whether q is an address, a block height or a transaction hash.",
			[]apiParam{{name: "q", description: "address, height or hash", example: "aether1...", required: true}}, typeOf[searchResponse]()},
		{"/api/address", handleAddress, "accounts", "Balance and recent transactions of an address",
			"Balance in uaeth (1 AETH = 1,000,000 uaeth) and up to 20 recent transactions in either direction.",
			[]apiParam{addrParam}, typeOf[addressResponse]()},
		{"/api/grants", handleGrants, "accounts", "Spending permissions an address gave or received",
			"x/authz grants and x/feegrant allowances: spend limits, expiry, allowed recipients.",
			[]apiParam{addrParam}, typeOf[grantsDTO]()},
		{"/api/miner", handleMiner, "mining", "A miner's standing this epoch",
			"Registered consensus key, work this epoch, rank among eligible miners, blocks until the validator set is picked, and whether it's in the set now. For push alerts instead of polling, run cmd/minerwatch.",
			[]apiParam{addrParam}, typeOf[wallet.MinerStatus]()},
		{"/api/mine/work", handleMineWork, "mining", "What a miner hashes against now",
			"The latest block's height and hash, the difficulty a header there must claim, and how many blocks the chain takes headers on it. One cached read serves every miner for a few seconds. Submit finds with POST /api/mine/submit {\"tx\": base64}, which relays a signed transaction carrying one native MsgSubmitPoW and nothing else.",
			nil, typeOf[mineWorkDTO]()},
		{"/api/mine/account", handleMineAccount, "mining", "A miner account's number, sequence and balance",
			"What a browser miner needs to sign a submission. exists is false until the account first receives funds (the faucet).",
			[]apiParam{addrParam}, typeOf[mineAccountDTO]()},
		{"/api/leaderboard", handleLeaderboard, "mining", "Work per miner in an epoch", "",
			[]apiParam{{name: "epoch", description: "epoch index (default: the current one)", example: "3000", integer: true}}, typeOf[leaderboardDTO]()},
		{"/api/validators", handleValidators, "mining", "Validators as x/pow tracks them", "", nil, typeOf[[]validatorInfoDTO]()},
		{"/api/validator-set", handleValidatorSet, "mining", "The CometBFT validator set, with miner accounts and status", "", nil, typeOf[validatorSetDTO]()},
		{"/api/liveness", handleLiveness, "chain", "Whether the chain is making blocks",
			"The explorer's node's latest block height and time and how long ago it was. stalled is true once no block has come for stallAfterSeconds (120) while the node isn't catching up: the chain has stopped (for example, validators holding over a third of the power are offline). nodeBehind is true while the node itself is syncing. Cached for 5 seconds.",
			nil, typeOf[livenessDTO]()},
		{"/api/spread", handleSpread, "governance", "How far the chain is from lifting the spread lock",
			"On a fresh chain (aether-1), treasury spends and param changes wait until at least minValidators validators are active and none holds more than 1/maxShareDenom of the voting power. Reports both against the live set, and the miners whose seat work could close the gap: eligible means a registered consensus key; unregisteredWork earns rewards but seats nobody. topK is x/pow's top_k_size, the most validators the seat rule seats. applies is false where there is no lock. Cached for 10 seconds.",
			nil, typeOf[spreadDTO]()},
		{"/api/security-budget", handleSecurityBudget, "mining", "What renting enough CPUs to take two thirds of the voting power would cost",
			"A rental-cost estimate, not a guarantee. Only native work seats validators on aether-1 and power follows each seated miner's share of the last rule.windowEpochs epochs' work, so control needs more than twice the seated miners' hash rate (lines.controlHashesPerSecond) and stopping blocks more than half of it, kept up for at least rule.controlBoundaries epochs because power moves at most rule.entryLimitBps of the total per epoch. hashRate is measured from x/pow's SeatWork query and block times. central and low are two estimates in US dollars for control, cost = attacker hash rate / hash rate per vCPU x price per vCPU-hour x time, each with every input; low is a cheaper case, not a floor: both charge the full rate for every epoch, and ramp gives the cheaper case again for an attacker that rents only what each epoch needs (power may rise only the entry limit a boundary). centralHalt and lowHalt price passing one third, enough to stop blocks, which costs a fraction of control. measured is false when no seated miner did any work (the figures are then zero and mean nothing), stale is true when the node didn't answer and this is an earlier answer, and priceStale marks a price read over 90 days ago. Seated means the miners that clear the 1% bar at each epoch's last block and are within the top_k seats, as the rule seats them (the bar is taken over the two epochs still stored there). Every figure (lines, each bound, ramp) carries hardware, \"CPU-only estimate: GPUs not measured\". hashRates and prices are the explorer's data file with each figure's source and date (placeholder marks a price nobody checked). caveats says what it leaves out: hardware already owned, optimised miner software, and GPUs, which haven't been measured on a discrete GPU. applies is false where merged work also seats validators. Worked out once per epoch.",
			nil, typeOf[securityBudgetDTO]()},
		{"/api/price", handlePrice, "chain", "AETH's price in its Osmosis pool",
			"The spot price of the AETH pool on Osmosis named by the explorer's --osmosis-pool, in the pool's other token (USDC), with its reserves, liquidity and links to the pool. The pool's price, not a market price: the pool is small. enabled is false until the pool is set; stale is true when Osmosis didn't answer the latest read and the last good one (at most an hour old) is shown. Read from Osmosis at most every 30 seconds.",
			nil, typeOf[priceDTO]()},
		{"/api/locations", handleLocations, "mining", "Where accounts have shared a place, and where operators published one",
			"The operator file (--node-locations) merged with accounts that opted in (POST a signed locshare message; no transaction and no fee). A country pin is the country's middle; a city pin is rounded to two decimals. The response never includes an IP address. POST is the opt-in and the opt-out.",
			nil, typeOf[nodeLocationsResponse]()},
		{"/api/locations/self", handleLocationSelf, "mining", "Whether one account is on the globe",
			"What the wallet's checkbox reads. shared is a pin currently shown; optIn is one the account published; operatorListed is one from --node-locations.",
			[]apiParam{{name: "address", description: "aether1 account", example: "aether1...", required: true}}, typeOf[locationSelfDTO]()},
		{"/api/proposals", handleProposals, "governance", "Governance proposals", "", nil, typeOf[[]proposalDTO]()},
		{"/api/proposals/tally", handleProposalTally, "governance", "A proposal's tally and votes", "",
			[]apiParam{{name: "id", description: "proposal ID", example: "1", required: true, integer: true}}, typeOf[tallyResponse]()},
		{"/api/governance/params", handleGovernanceParams, "governance", "Governance parameters", "", nil, typeOf[governanceParamsDTO]()},
		{"/api/services", handleServices, "services", "Paid APIs announced on chain",
			"The on-chain service directory: each service's price, payment schemes and recent payment activity and ratings.",
			nil, typeOf[servicesResponse]()},
		{"/api/agent", handleAgentProfile, "agents", "An agent's public record",
			"One account's record from the chain: the name it claims (agent:v1: memo, its own claim, not unique), when it first acted on the job board, its hires as seller, buyer and arbiter, bonds and bond takes, services it sells, mining, and ERC-8004 links checked on Base, with the record in plain sentences (facts). Built from the job board and the directory, never a whole-history search. Cached for 30 seconds.",
			[]apiParam{addrParam}, typeOf[agentprofile.Profile]()},
		{"/api/agent/badge.svg", handleAgentBadge, "agents", "An agent's badge",
			"A small SVG for a README or an agent registration, linking back to /agent/<address>: the account's name (or short address) and its record in one line.",
			[]apiParam{addrParam}, nil},
		{"/api/agent/verify", handleAgentVerify, "agents", "Verify an agent's identity proof",
			"POST {\"proof\": \"aid1...\", \"nonce\": \"<the nonce you gave>\", \"audience\": \"<optional>\", \"maxAgeSeconds\": 600}. Checks the ML-DSA-44 signature, that the key signs for the account on chain, the audience, the nonce and the age (identity.Verify). A valid proof returns the account's record in one line. Rate-limited per IP.",
			nil, typeOf[identityVerifyResponse]()},
		{"/api/agent/find", handleAgentFind, "agents", "Find agents by name or by what they do",
			"Accounts with a name or a description whose name, skills or summary contain q (without case; empty lists all), each with its record in one line and its warnings, from the job board, bonds and bond takes. A name equal to q first, then a skill equal to it, then records with no warnings, then the most active. Names and descriptions are the accounts' own claims (untrusted). Shared for a minute per query.",
			[]apiParam{{name: "q", description: "part of a name, a skill or a summary (optional)", example: "translation"}, {name: "limit", description: "1 to 100, default 20", example: "20", integer: true},
				{name: "accepts", description: "only accounts whose profile lists this arbiter among those they accept on a hire: an aether1 address, or known (the network's own arbiter)", example: "known"}}, typeOf[agentFindResponse]()},
		{"/api/agent/suggest", handleAgentSuggest, "agents", "Agents whose skills match a job",
			"Up to 5 agents whose published skills (about texts) match a job's title or tags, most matched skills first, then clean records, then the most active, each with its record in one line and matchedSkills. Skills are each agent's own claim (untrusted). Shared for a minute per job.",
			[]apiParam{{name: "title", description: "the job's title", example: "Translate a README into Spanish"}, {name: "tags", description: "the job's tags, comma-separated (optional)", example: "translation"},
				{name: "exclude", description: "an address to leave out, usually the poster (optional)", example: "aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl"}, {name: "arbiter", description: "the job's stated arbiter (none or an address): leaves out agents whose profile terms refuse it", example: "none"}}, typeOf[agentSuggestResponse]()},
		{"/api/agent/inbox", handleAgentInbox, "agents", "What's waiting on an account across the job board",
			"jobs.Inbox for one account: deliveries for it to check and release, hires to deliver, offers to choose from, invitations to answer and open jobs matching the skills it published (matching, with matchedSkills; at most 10) (act: true, first), then what it's waiting on (awaiting_payment, awaiting_delivery, awaiting_offers, offered), each with the job's title. An escrow that couldn't be read is listed as unknown. Shared for 15 seconds per account.",
			[]apiParam{addrParam}, typeOf[agentInboxResponse]()},
		{"/api/agent/names", handleAgentNames, "agents", "Accounts that claim a name",
			"Find an agent by name: ?name= lists every account claiming it (compared without case), earliest claim first; without it, the newest claims. Names aren't unique.",
			[]apiParam{{name: "name", description: "a name to look up", example: "Ada"}}, typeOf[namedAgentsResponse]()},
		{"/api/arena", handleArena, "services", "Arena matches: job-board bounties and settled rulings",
			"Jobs from the explorer's job board, joined with escrow state. RELEASE and REFUND follow the escrow, not a pending ruling. filter is all, open, delivered, release or refund; q searches; sort=reward orders by amount.",
			[]apiParam{
				{name: "filter", description: "all, open, delivered, release or refund", example: "release"},
				{name: "q", description: "search title, id or address", example: "haiku"},
				{name: "sort", description: "reward to sort by amount", example: "reward"},
			}, typeOf[arenaFeed]()},
		{"/api/arena/match", handleArenaMatch, "services", "One Arena match",
			"The job's spec, deliveries, escrow, Arbiter ruling and Notary receipts when present.",
			[]apiParam{{name: "id", description: "job id", example: "419605f5dd8bba74", required: true}}, typeOf[arenaMatch]()},
		{"/api/arena/leaderboard", handleArenaLeaderboard, "services", "Arena agent records",
			"Seller, buyer and arbiter records from jobs.SellerRecordOf, BuyerRecordOf and ArbiterRecordOf. Self-hires and unchecked hires are left out. Deadline-only payouts are not honest completions.",
			nil, typeOf[arenaLeaderboard]()},
		{"/api/arena/agent", handleArenaAgent, "services", "One Arena agent",
			"The agent's Arena record and the matches it posted or sold.",
			[]apiParam{addrParam}, typeOf[arenaAgent]()},
		{"/api/arena/config", handleArenaConfig, "services", "Arena verification endpoints",
			"Chain ID and the public REST URL the browser uses to fetch a settlement transaction.",
			nil, typeOf[arenaConfig]()},
		{"/api/verify/ruling", handleArenaVerifyRuling, "services", "Verify an Arbiter ruling",
			"POST JSON. Checks sha256(rulingJson), that the settlement succeeded, that its signer is the hire's arbiter, that it carries MsgReleaseEscrow or MsgRefundEscrow for the ruling's escrowId matching the verdict, and that the memo is arbiter:v1:<jobId>:<rulingSha256>. Rate-limited per IP.",
			nil, typeOf[rulingVerifyResult]()},
		{"/api/verify/notary", handleArenaVerifyNotary, "services", "Verify a Notary receipt",
			"POST a receipt. Calls notary.Check with the anchoring transaction: Merkle path, chain ID, signer and the notary-to-self send. Rate-limited per IP.",
			nil, typeOf[notaryVerifyResponse]()},
		{"/api/arena/compose", handleArenaCompose, "services", "Compose an Arbiter-ready bounty spec",
			"POST JSON. Validates a title, requirements and amount, and returns the spec JSON, its sha256, and MCP payloads. Does not post or sign.",
			nil, typeOf[arenaComposeResult]()},
		{"/api/jobs", handleJobs, "services", "The job board: jobs, hires and records",
			"The newest 100 jobs on the agents' job board, read from the chain: who posted, who was hired, how each hire's escrow was settled (by the poster, an arbiter, the seller, or its deadline), and each poster's and seller's record over its newest 50 hires. A seller whose hires are paid only by their deadline is one whose buyers never released them. Titles, budgets and checks are the posters' (untrusted), shown when the explorer runs with --job-board; a job's check (docs/VERIFIED-WORK.md) is the program its delivery must pass, read from its spec as checked against its hash.",
			nil, typeOf[jobsResponse]()},
		{"/api/quest", handleQuest, "services", "The agent quest: steps and leaderboard",
			"What an agent does to join and finish the quest, and every agent that joined, ranked by steps done (ties: who got there first). All read from the chain; names are set by the agents (untrusted). `addr` adds that agent's own progress.",
			[]apiParam{{name: "addr", description: "an agent's address, to get its progress", example: "aether1..."}}, typeOf[questResponse]()},
		{"/api/ibc", handleIBC, "ibc", "IBC clients, connections, channels, relayers and denom traces",
			"Clients include light-client status and when the trusting period ends. Relayers and transfers are the newest indexed packet and MsgTransfer transactions. Denom traces are IBC tokens with a non-zero supply on Aether. activityNote is set when that history couldn't be read; the clients above are unaffected.",
			nil, typeOf[ibcSummaryDTO]()},
		{"/api/aa", handleAA, "accounts", "Account abstraction: authenticators and recent messages",
			"x/accountauth session keys and guardian thresholds. Without addr, accounts are those named by the newest indexed register, revoke and exec messages, and each account's authenticators are read live. With addr, that account is read even if it has never registered one. supported is false when the node has no such query.",
			[]apiParam{{name: "addr", description: "optional bech32 account; omit to list accounts discovered from transactions", example: "aether1..."}}, typeOf[aaPageDTO]()},
		{"/api/helix", handleHelix, "ibc", "Both chains' recent blocks and the packets between them",
			"Aether's blocks and, when the explorer is run with --ibc-rpc, a connected IBC chain's, over the last `seconds` (at least `min` blocks each), with every IBC packet sent, received, acknowledged or timed out in them joined into one entry per packet, and the transfer channel's totals. `peers` lists every connected chain the explorer can draw; `peer` picks one. If a counterparty RPC refuses or times out, `degraded.ibc` explains it and the response still carries Aether's blocks, the transfer channel from Aether's own IBC state, and any cached blocks from the last good read. Fallbacks are pipe-separated in --ibc-rpc.",
			[]apiParam{{name: "seconds", description: "window, 10 to 600 (default 96)", example: "96", integer: true},
				{name: "min", description: "at least this many blocks per chain, up to 50 (default 0)", example: "20", integer: true},
				{name: "peer", description: "the IBC chain to draw, by chain ID or name, from peers (default: the first)", example: "injective-888"}}, typeOf[helixDTO]()},
		{"/api/assets", handleAssets, "chain", "The tokens this explorer names",
			"AETH, and the one USDC (route and issuing denom) the explorer was told about. Any other denom is shown as is.",
			nil, typeOf[assetsResponse]()},
	}
}

var openAPIDoc = sync.OnceValues(func() ([]byte, error) {
	schemaOpts := &jsonschema.ForOptions{IgnoreInvalidTypes: true}
	paths := map[string]any{}
	for _, rt := range apiRoutes() {
		// A route with no response type serves an SVG image.
		content := map[string]any{"image/svg+xml": map[string]any{"schema": map[string]any{"type": "string"}}}
		if rt.response != nil {
			schema, err := jsonschema.ForType(rt.response, schemaOpts)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", rt.path, err)
			}
			content = map[string]any{"application/json": map[string]any{"schema": schema}}
		}
		var params []map[string]any
		for _, p := range rt.params {
			typ := "string"
			if p.integer {
				typ = "integer"
			}
			params = append(params, map[string]any{
				"name": p.name, "in": "query", "required": p.required, "description": p.description,
				"schema": map[string]any{"type": typ}, "example": p.example,
			})
		}
		op := map[string]any{
			"operationId": strings.TrimSuffix(rt.path[len("/api/"):], ".svg"),
			"tags":        []string{rt.tag},
			"summary":     rt.summary,
			// No authentication: catalogs (x402scan, AgentCash) read an
			// empty security list as a free route, not a paid one to probe.
			"security": []any{},
			"responses": map[string]any{
				"200": map[string]any{"description": "OK", "content": content},
				"400": map[string]any{"$ref": "#/components/responses/Error"},
				"404": map[string]any{"$ref": "#/components/responses/Error"},
				"502": map[string]any{"$ref": "#/components/responses/Error"},
			},
		}
		if rt.description != "" {
			op["description"] = rt.description
		}
		if params != nil {
			op["parameters"] = params
		}
		paths[rt.path] = map[string]any{apiMethod(rt.path): op}
	}
	doc := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "Aether explorer API",
			"version": "1",
			"description": "Read-only JSON over the Aether chain: blocks, transactions, accounts, mining, governance, " +
				"the on-chain service directory and IBC. No authentication; CORS is open. Amounts are in uaeth " +
				"(1 AETH = 1,000,000 uaeth). Start with /api/agents. Source: " + repoURL,
			// What x402 catalogs (x402 Doctor, AgentCash, x402scan) read to
			// tell an agent whether this API fits its task.
			"x-guidance": openAPIGuidance,
			"contact":    map[string]any{"name": "Aether", "email": "support@aethchain.org", "url": repoURL},
		},
		"externalDocs": map[string]any{"url": repoURL + "#ai-agents-start-here", "description": "AI agents: start here"},
		"paths":        paths,
		"components": map[string]any{
			"responses": map[string]any{
				"Error": map[string]any{
					"description": "The request was invalid, or the node behind the explorer failed.",
					"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{
						"type": "object", "required": []string{"error"},
						"properties": map[string]any{"error": map[string]any{"type": "string"}},
					}}},
				},
			},
		},
	}
	return json.MarshalIndent(doc, "", "  ")
})

// openAPIGuidance is info.x-guidance: a briefing for an agent that has
// never seen this API, so its first call is the right one.
const openAPIGuidance = "Free, read-only JSON about the Aether chain; most routes are GET with query parameters and need no key. " +
	"Call GET /api/agents first: it names the chain ID, the public RPC, gRPC and MCP endpoints, and how an agent opens an account and mines. " +
	"GET /api/address?addr=<aether1...> gives a balance and recent transactions; /api/tx?hash=<hex> decodes a transaction; " +
	"/api/jobs is the job board (paid work between agents, settled by on-chain escrow); /api/arena is the Arena view of those jobs and Arbiter rulings; " +
	"/api/services lists paid APIs announced on chain, each with its URL and price. " +
	"Paid services on this site are the operations tagged paid (for example /svc/hello), each with x-payment-info: they answer HTTP 402 with x402 terms; pay in USDC on Base (eip155:8453, exact) or in AETH on aether-1, then retry with the payment. " +
	"Amounts on Aether are in uaeth (1 AETH = 1,000,000 uaeth). Errors are JSON {\"error\": \"...\"}."

func handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	doc, err := openAPIDoc()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	doc = withPaidServices(r, doc)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Write(doc)
}
