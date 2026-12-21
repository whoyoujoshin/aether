// Package x402gateway is the multi-tenant Aether x402 Gateway: a
// self-serve reverse proxy that puts any HTTP or MCP upstream behind
// Aether's x402 payment challenge (AETH and/or USDC on Base), records
// every call in SQLite, and publishes a public catalog, OpenAPI spec
// and MCP catalog.
package x402gateway

import "time"

const (
	KindHTTP = "http"
	KindMCP  = "mcp"

	StatusActive = "active"
	StatusPaused = "paused"

	RailAETH = "aeth"
	RailBase = "base"

	Window24h = "24h"
	Window7d  = "7d"
	Window30d = "30d"
	WindowAll = "all"
)

// Account is a developer tenant. The API key is never stored in the
// clear: only its SHA-256 hash lives in SQLite.
type Account struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	PayToAETH string    `json:"payToAeth,omitempty"`
	PayToBase string    `json:"payToBase,omitempty"`
}

// Endpoint is one registered upstream, served at /g/<slug>/.
type Endpoint struct {
	ID          string    `json:"id"`
	AccountID   string    `json:"accountId"`
	Slug        string    `json:"slug"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Kind        string    `json:"kind"`
	UpstreamURL string    `json:"upstreamUrl"`
	Methods     []string  `json:"methods"`
	PayToAETH   string    `json:"payToAeth,omitempty"`
	PayToBase   string    `json:"payToBase,omitempty"`
	PriceUAETH  int64     `json:"priceUaeth,omitempty"`
	PriceUSDC   int64     `json:"priceUsdc,omitempty"` // USDC base units (6 decimals)
	AuthHeader  string    `json:"authHeader,omitempty"`
	AuthValue   string    `json:"-"` // never serialized
	AuthSet     bool      `json:"authSet"`
	TimeoutMS   int       `json:"timeoutMs"`
	RateLimit   int       `json:"rateLimit"` // requests per minute, 0 = default
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	InvoiceKey  []byte    `json:"-"`
}

// PublicEndpoint is what the catalog and unauthenticated API return:
// no upstream URL, no auth header, no invoice secret.
type PublicEndpoint struct {
	Slug        string   `json:"slug"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Kind        string   `json:"kind"`
	Methods     []string `json:"methods"`
	GatewayURL  string   `json:"gatewayUrl"`
	PayToAETH   string   `json:"payToAeth,omitempty"`
	PayToBase   string   `json:"payToBase,omitempty"`
	PriceUAETH  int64    `json:"priceUaeth,omitempty"`
	PriceAETH   string   `json:"priceAeth,omitempty"`
	PriceUSDC   string   `json:"priceUsdc,omitempty"`
	Rails       []string `json:"rails"`
	Health      string   `json:"health"`
	Calls24h    int64    `json:"calls24h"`
	Paid24h     int64    `json:"paid24h"`
	Status      string   `json:"status"`
}

// Call is one request that reached a gateway endpoint.
type Call struct {
	ID         int64     `json:"id"`
	EndpointID string    `json:"endpointId"`
	Slug       string    `json:"slug"`
	At         time.Time `json:"at"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Status     int       `json:"status"`
	LatencyMS  int64     `json:"latencyMs"`
	Paid       bool      `json:"paid"`
	Rail       string    `json:"rail,omitempty"`
	Payer      string    `json:"payer,omitempty"`
	TxHash     string    `json:"txHash,omitempty"`
	Amount     string    `json:"amount,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// Stats is aggregate usage and revenue for one endpoint and window.
type Stats struct {
	Window     string           `json:"window"`
	Calls      int64            `json:"calls"`
	Challenges int64            `json:"challenges"`
	Paid       int64            `json:"paid"`
	Failed     int64            `json:"failed"`
	Revenue    map[string]int64 `json:"revenue"` // rail -> base units
	Series     []StatsBucket    `json:"series"`
}

// StatsBucket is one point of a usage chart.
type StatsBucket struct {
	At    time.Time `json:"at"`
	Calls int64     `json:"calls"`
	Paid  int64     `json:"paid"`
}

// EndpointInput is the management API body for create and update.
type EndpointInput struct {
	Slug        string   `json:"slug"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Kind        string   `json:"kind"`
	UpstreamURL string   `json:"upstreamUrl"`
	Methods     []string `json:"methods"`
	PayToAETH   string   `json:"payToAeth"`
	PayToBase   string   `json:"payToBase"`
	PriceUAETH  int64    `json:"priceUaeth"`
	PriceUSDC   string   `json:"priceUsdc"` // decimal USDC, e.g. "0.001"
	AuthHeader  string   `json:"authHeader"`
	AuthValue   string   `json:"authValue"`
	TimeoutMS   int      `json:"timeoutMs"`
	RateLimit   int      `json:"rateLimit"`
}
