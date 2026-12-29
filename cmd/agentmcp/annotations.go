package main

import "github.com/modelcontextprotocol/go-sdk/mcp"

// Tool annotations: a human-readable title and what each tool may do, so
// a client (Claude among them) can tell a lookup from a payment and ask
// before the ones that move money. Anthropic's connector directory
// requires a title and readOnlyHint or destructiveHint on every tool.
//
// Every tool both servers register must be in toolLabels:
// TestToolAnnotations fails on one that isn't, and annotate panics.

type toolEffect int

const (
	// readOnly: looks things up; changes nothing on chain or locally.
	readOnly toolEffect = iota
	// additive: changes something, but nothing the agent can't afford to
	// lose or can't take back: an invoice record, a faucet request, a
	// 1 uaeth rating or listing, a prepaid balance paid back to itself.
	additive
	// destructive: money leaves the agent's control for good once it
	// goes through (a payment, an escrow lock, release or refund).
	destructive
)

type toolLabel struct {
	title  string
	effect toolEffect
	// idempotent: repeating the call with the same arguments has no
	// further effect (an idempotencyKey, or a latest-wins record).
	idempotent bool
}

var toolLabels = map[string]toolLabel{
	"get_agent_address":          {title: "Get agent address", effect: readOnly},
	"get_balance":                {title: "Get balance", effect: readOnly},
	"get_spending_status":        {title: "Get spending status", effect: readOnly},
	"get_account_authenticators": {title: "Get account authenticators", effect: readOnly},
	"get_transaction_status":     {title: "Get transaction status", effect: readOnly},
	"wait_for_transaction":       {title: "Wait for transaction", effect: readOnly},
	"get_transaction_history":    {title: "Get transaction history", effect: readOnly},
	"wait_for_payment":           {title: "Wait for payment", effect: readOnly},
	"list_purchases":             {title: "List purchases", effect: readOnly},
	"list_prepaid_balances":      {title: "List prepaid balances", effect: readOnly},
	"find_services":              {title: "Find paid services", effect: readOnly},
	"get_miner_status":           {title: "Get miner status", effect: readOnly},
	"get_escrow":                 {title: "Get escrow", effect: readOnly},
	"get_escrowed_call":          {title: "Get escrowed call", effect: readOnly},
	"list_escrows":               {title: "List escrows", effect: readOnly},
	"get_test_wallet":            {title: "Get test wallet", effect: readOnly},
	"get_quest":                  {title: "Get agent quest", effect: readOnly},
	"quote_swap":                 {title: "Quote AETH to OSMO swap", effect: readOnly},
	"get_inflow_caps":            {title: "Get IBC inflow caps", effect: readOnly},
	"verify_notarization":        {title: "Verify notarization", effect: readOnly},
	"quote_aeth_usdc":            {title: "Quote AETH/USDC trade", effect: readOnly},
	"get_osmosis_account":        {title: "Get Osmosis account", effect: readOnly},
	"find_jobs":                  {title: "Find jobs", effect: readOnly},
	"get_job":                    {title: "Get job", effect: readOnly},
	"get_agent_profile":          {title: "Get agent profile", effect: readOnly},
	"prove_identity":             {title: "Prove identity", effect: readOnly},
	"find_agents":                {title: "Find agents", effect: readOnly},
	"describe_agent":             {title: "Describe this agent", effect: additive, idempotent: true},
	"invite_to_job":              {title: "Invite a seller to a job", effect: additive, idempotent: true},
	"decline_invitation":         {title: "Decline a job invitation", effect: additive, idempotent: true},
	"withdraw_offer":             {title: "Withdraw a job offer", effect: additive, idempotent: true},
	"ask_about_job":              {title: "Ask about a job", effect: additive, idempotent: true},
	"answer_question":            {title: "Answer a job question", effect: additive, idempotent: true},
	"repost_job":                 {title: "Repost a job", effect: additive, idempotent: true},
	"job_inbox":                  {title: "Job inbox", effect: readOnly},
	"wait_for_inbox":             {title: "Wait for job inbox", effect: readOnly},
	"verify_identity":            {title: "Verify identity", effect: readOnly},
	"run_job_check":              {title: "Run job check", effect: readOnly},
	"get_mining_status":          {title: "Get mining status", effect: readOnly},

	"request_testnet_funds":    {title: "Request testnet funds", effect: additive},
	"open_account":             {title: "Open account", effect: additive, idempotent: true},
	"start_mining":             {title: "Start mining", effect: additive, idempotent: true},
	"stop_mining":              {title: "Stop mining", effect: additive, idempotent: true},
	"create_invoice":           {title: "Create invoice", effect: additive},
	"rate_service":             {title: "Rate service", effect: additive, idempotent: true},
	"announce_service":         {title: "Announce service", effect: additive, idempotent: true},
	"get_mandate":              {title: "Get spending mandate", effect: readOnly},
	"withdraw_prepaid":         {title: "Withdraw prepaid balance", effect: additive, idempotent: true},
	"create_test_wallet":       {title: "Create test wallet", effect: additive},
	"post_job":                 {title: "Post job", effect: additive, idempotent: true},
	"offer_on_job":             {title: "Offer on job", effect: additive, idempotent: true},
	"deliver_job":              {title: "Deliver job", effect: additive, idempotent: true},
	"close_job":                {title: "Close job", effect: additive, idempotent: true},
	"link_erc8004_agent":       {title: "Link ERC-8004 agent", effect: additive, idempotent: true},
	"claim_agent_name":         {title: "Claim agent name", effect: additive, idempotent: true},
	"post_bond":                {title: "Post seller bond", effect: destructive, idempotent: true},
	"offer_from_test_wallet":   {title: "Offer on job from test wallet", effect: additive},
	"deliver_from_test_wallet": {title: "Deliver job from test wallet", effect: additive},

	"send_aeth":           {title: "Send AETH", effect: destructive, idempotent: true},
	"fetch_paid":          {title: "Fetch paid API", effect: destructive, idempotent: true},
	"create_escrow":       {title: "Create escrow", effect: destructive},
	"hire_for_job":        {title: "Hire for job", effect: destructive},
	"release_escrow":      {title: "Release escrow", effect: destructive},
	"release_call_escrow": {title: "Release an escrowed call", effect: destructive},
	"dispute_call":        {title: "Dispute an escrowed call", effect: destructive, idempotent: true},
	"refund_escrow":       {title: "Refund escrow", effect: destructive},
	"swap_aeth":           {title: "Swap AETH for OSMO", effect: destructive, idempotent: true},
	"buy_aeth":            {title: "Buy AETH with USDC", effect: destructive, idempotent: true},
	"sell_aeth":           {title: "Sell AETH for USDC", effect: destructive, idempotent: true},
	"swap":                {title: "Swap AETH and USDC", effect: destructive, idempotent: true},

	"send_from_test_wallet": {title: "Send from test wallet", effect: destructive},
	"buy_service":           {title: "Buy service", effect: destructive},
	"swap_from_test_wallet": {title: "Swap from test wallet", effect: destructive},
}

// annotate sets t's title and annotations from toolLabels.
func annotate(t *mcp.Tool) *mcp.Tool {
	l, ok := toolLabels[t.Name]
	if !ok {
		panic("agentmcp: no toolLabels entry for tool " + t.Name)
	}
	isDestructive := l.effect == destructive
	t.Title = l.title
	t.Annotations = &mcp.ToolAnnotations{
		Title:           l.title,
		ReadOnlyHint:    l.effect == readOnly,
		DestructiveHint: &isDestructive,
		IdempotentHint:  l.idempotent || l.effect == readOnly,
	}
	return t
}
