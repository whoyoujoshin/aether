// Package arena indexes Aether's job board, Arbiter rulings and Notary
// receipts into matches a human or an agent can inspect and verify
// (docs/ARENA.md). It holds no key and writes nothing to the chain.
package arena

import (
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/notary"
)

const (
	RulingVersion = "arbiter:v1"
	MemoPrefix    = "arbiter:v1:"

	VerdictRelease = "release"
	VerdictRefund  = "refund"

	// Arena statuses shown as badges.
	StatusOpen      = "OPEN"
	StatusHired     = "HIRED"
	StatusDelivered = "DELIVERED"
	StatusRelease   = "RELEASE"
	StatusRefund    = "REFUND"
	StatusClosed    = "CLOSED"
	StatusSettled   = "SETTLED" // escrow settled without a release/refund we can name
)

// DefaultMainnet is the public aether-1 endpoints the live indexer reads.
var DefaultMainnet = Endpoints{
	Explorer:    "https://explorer.aethchain.org",
	Jobs:        "https://explorer.aethchain.org/jobs",
	Arbiter:     "https://explorer.aethchain.org/svc/arbiter",
	Notary:      "https://explorer.aethchain.org/svc/notary",
	RPC:         "https://rpc.aethchain.org",
	ChainID:     "aether-1",
	ArbiterAddr: "aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c",
	NotaryAddr:  "aether15aymgl76wkvlnnf5vkqe7738jp4e2dudsfyv5pmw7h8gjjcqw23qxu6v8j",
}

// Endpoints are the HTTP (and optional gRPC) sources the indexer reads.
type Endpoints struct {
	Explorer    string
	Jobs        string
	Arbiter     string
	Notary      string
	RPC         string
	GRPC        string
	ChainID     string
	ArbiterAddr string
	NotaryAddr  string
}

// Finding is one Arbiter finding (arbiter:v1).
type Finding struct {
	Requirement string `json:"requirement"`
	Met         bool   `json:"met"`
	Note        string `json:"note"`
}

// RulingDoc is the arbiter:v1 document whose sha256 is on chain.
type RulingDoc struct {
	Version      string            `json:"version"`
	ChainID      string            `json:"chainId"`
	Arbiter      string            `json:"arbiter"`
	JobID        string            `json:"jobId"`
	EscrowID     uint64            `json:"escrowId"`
	Buyer        string            `json:"buyer"`
	Seller       string            `json:"seller"`
	Amount       string            `json:"amount"`
	SpecHash     string            `json:"specHash"`
	DeliveryHash string            `json:"deliveryHash,omitempty"`
	DeliveryTx   string            `json:"deliveryTx,omitempty"`
	Method       string            `json:"method"`
	Model        string            `json:"model,omitempty"`
	Check        *jobs.CheckResult `json:"check,omitempty"`
	Findings     []Finding         `json:"findings,omitempty"`
	Verdict      string            `json:"verdict"`
	Reasons      string            `json:"reasons"`
	DecidedAt    string            `json:"decidedAt"`
}

// Ruling is a published Arbiter ruling plus the settlement it named.
type Ruling struct {
	Status       string     `json:"status"`
	Ruling       *RulingDoc `json:"ruling,omitempty"`
	RulingJSON   string     `json:"rulingJson"`
	RulingSHA256 string     `json:"rulingSha256"`
	Memo         string     `json:"memo"`
	TxHash       string     `json:"txHash"`
	Height       int64      `json:"height,omitempty"`
	Note         string     `json:"note,omitempty"`
	Model        string     `json:"model,omitempty"`
	Verdict      string     `json:"verdict,omitempty"`
	Method       string     `json:"method,omitempty"`
}

// Tx is the on-chain settlement (or any) transaction the verifier reads.
type Tx struct {
	Hash      string   `json:"hash"`
	Height    int64    `json:"height"`
	Code      uint32   `json:"code"`
	Memo      string   `json:"memo"`
	Timestamp string   `json:"timestamp,omitempty"`
	Signer    string   `json:"signer,omitempty"`
	MsgTypes  []string `json:"msgTypes,omitempty"`
}

// Delivery is one hired seller's delivery, with its text when the host has it.
type Delivery struct {
	Hash      string `json:"hash"`
	TxHash    string `json:"txHash"`
	Height    int64  `json:"height"`
	Available bool   `json:"available"`
	Content   string `json:"content,omitempty"`
}

// NotaryProof is a delivery hash's Notary receipt, when one exists.
type NotaryProof struct {
	Hash     string           `json:"hash"`
	Receipts []notary.Receipt `json:"receipts,omitempty"`
	Present  bool             `json:"present"`
}

// Match is one job on the arena: spec, hire, delivery, optional Notary
// proof and optional Arbiter ruling.
type Match struct {
	ID            string       `json:"id"`
	Status        string       `json:"status"`
	State         string       `json:"state"`
	Title         string       `json:"title,omitempty"`
	Budget        string       `json:"budget,omitempty"`
	DeliverWithin string       `json:"deliverWithin,omitempty"`
	Tags          []string     `json:"tags,omitempty"`
	Description   string       `json:"description,omitempty"`
	Requirements  []string     `json:"requirements,omitempty"`
	SpecHash      string       `json:"specHash,omitempty"`
	SpecJSON      string       `json:"specJson,omitempty"`
	Poster        string       `json:"poster"`
	Height        int64        `json:"height"`
	Time          string       `json:"time,omitempty"`
	Offers        int          `json:"offers"`
	Seller        string       `json:"seller,omitempty"`
	Amount        string       `json:"amount,omitempty"`
	AmountUaeth   int64        `json:"amountUaeth,omitempty"`
	Arbiter       string       `json:"arbiter,omitempty"`
	OnExpiry      string       `json:"onExpiry,omitempty"`
	EscrowID      uint64       `json:"escrowId,omitempty"`
	Escrow        string       `json:"escrow,omitempty"`
	SettledBy     string       `json:"settledBy,omitempty"`
	HireTx        string       `json:"hireTx,omitempty"`
	Deliveries    []Delivery   `json:"deliveries,omitempty"`
	Ruling        *Ruling      `json:"ruling,omitempty"`
	Notary        *NotaryProof `json:"notary,omitempty"`
	CheckReady    *CheckReady  `json:"checkReady,omitempty"`
	PostTx        string       `json:"postTx,omitempty"`
}

// CheckReady is GET /svc/arbiter/check?job= for a delivered hire.
type CheckReady struct {
	Ready   bool   `json:"ready"`
	Method  string `json:"method,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// Stats is the live banner.
type Stats struct {
	Mode          string `json:"mode"`
	ChainID       string `json:"chainId"`
	Jobs          int    `json:"jobs"`
	Open          int    `json:"open"`
	Delivered     int    `json:"delivered"`
	Settled       int    `json:"settled"`
	Releases      int    `json:"releases"`
	Refunds       int    `json:"refunds"`
	EscrowedUaeth int64  `json:"escrowedUaeth"`
	EscrowedAETH  string `json:"escrowedAeth"`
	Rulings       int    `json:"rulings"`
	UpdatedAt     string `json:"updatedAt"`
	Note          string `json:"note"`
}

// AgentStats is one buyer or seller on the leaderboard.
type AgentStats struct {
	Address       string   `json:"address"`
	Role          string   `json:"role"` // buyer, seller, or both
	JobsPosted    int      `json:"jobsPosted"`
	JobsCompleted int      `json:"jobsCompleted"`
	Hires         int      `json:"hires"`
	Delivered     int      `json:"delivered"`
	Releases      int      `json:"releases"`
	Refunds       int      `json:"refunds"`
	ReleaseRate   float64  `json:"releaseRate"`
	EarnedUaeth   int64    `json:"earnedUaeth"`
	EarnedAETH    string   `json:"earnedAeth"`
	EscrowedUaeth int64    `json:"escrowedUaeth"`
	EscrowedAETH  string   `json:"escrowedAeth"`
	RecentRulings []string `json:"recentRulings,omitempty"`
}

// Leaderboard ranks agents by settled earnings, then release rate.
type Leaderboard struct {
	Agents []AgentStats `json:"agents"`
	Note   string       `json:"note"`
}

// RulingVerifyRequest is POST /api/verify/ruling.
type RulingVerifyRequest struct {
	JobID        string `json:"jobId,omitempty"`
	RulingJSON   string `json:"rulingJson"`
	RulingSHA256 string `json:"rulingSha256"`
	TxHash       string `json:"txHash,omitempty"`
	Memo         string `json:"memo,omitempty"`
}

// RulingVerifyResult is every check the ruling verifier ran.
type RulingVerifyResult struct {
	Valid          bool     `json:"valid"`
	HashMatch      bool     `json:"hashMatch"`
	ComputedSHA256 string   `json:"computedSha256"`
	MemoMatch      bool     `json:"memoMatch"`
	ExpectedMemo   string   `json:"expectedMemo"`
	TxFound        bool     `json:"txFound"`
	TxSucceeded    bool     `json:"txSucceeded"`
	TxCode         uint32   `json:"txCode"`
	TxHash         string   `json:"txHash,omitempty"`
	TxHeight       int64    `json:"txHeight,omitempty"`
	TxMemo         string   `json:"txMemo,omitempty"`
	JobID          string   `json:"jobId,omitempty"`
	Problems       []string `json:"problems,omitempty"`
}

// NotaryVerifyRequest is POST /api/verify/notary: a receipt, or a hash
// whose receipts the indexer looks up.
type NotaryVerifyRequest struct {
	Hash    string          `json:"hash,omitempty"`
	Agent   string          `json:"agent,omitempty"`
	Receipt *notary.Receipt `json:"receipt,omitempty"`
}

// ComposeRequest is POST /api/bounties/compose.
type ComposeRequest struct {
	Title         string   `json:"title"`
	Description   string   `json:"description,omitempty"`
	Requirements  []string `json:"requirements"`
	Amount        string   `json:"amount"`
	DeliverWithin string   `json:"deliverWithin,omitempty"`
	Arbiter       string   `json:"arbiter,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	OnExpiry      string   `json:"onExpiry,omitempty"`
}

// ComposeResult is a ready-to-post bounty.
type ComposeResult struct {
	Spec       jobs.Spec        `json:"spec"`
	SpecJSON   string           `json:"specJson"`
	SpecSHA256 string           `json:"specSha256"`
	Amount     string           `json:"amount"`
	Arbiter    string           `json:"arbiter"`
	OnExpiry   string           `json:"onExpiry"`
	CLI        []string         `json:"cli"`
	MCP        []ComposeMCPCall `json:"mcp"`
	Prompt     string           `json:"prompt"`
	Notes      []string         `json:"notes"`
}

// ComposeMCPCall is one agentmcp tool invocation.
type ComposeMCPCall struct {
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments"`
}
