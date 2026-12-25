package x402gateway

import (
	"strconv"
	"strings"
	"time"

	"cosmossdk.io/math"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

func (s *Server) publicView(ep Endpoint) PublicEndpoint {
	base := strings.TrimRight(s.cfg.PublicURL, "/")
	if base == "" {
		base = ""
	}
	gw := base + "/g/" + ep.Slug + "/"
	if base == "" {
		gw = "/g/" + ep.Slug + "/"
	}
	p := PublicEndpoint{
		Slug:        ep.Slug,
		Title:       ep.Title,
		Description: ep.Description,
		Kind:        ep.Kind,
		Methods:     ep.Methods,
		GatewayURL:  gw,
		PayToAETH:   ep.PayToAETH,
		PayToBase:   ep.PayToBase,
		PriceUAETH:  ep.PriceUAETH,
		Health:      s.healthOf(ep),
		Status:      ep.Status,
	}
	if ep.PriceUAETH > 0 {
		p.PriceAETH = wallet.FormatAeth(math.NewInt(ep.PriceUAETH))
		p.Rails = append(p.Rails, RailAETH)
	}
	if ep.PriceUSDC > 0 {
		p.PriceUSDC = paywall.FormatUSDC(math.NewInt(ep.PriceUSDC))
		p.Rails = append(p.Rails, RailBase)
	}
	calls, paid, _ := s.store.CountSince(ep.ID, time.Now().Add(-24*time.Hour))
	p.Calls24h, p.Paid24h = calls, paid
	return p
}

func (s *Server) healthOf(ep Endpoint) string {
	last, err := s.store.LastUpstreamCall(ep.ID)
	if err != nil {
		return "unknown"
	}
	if time.Since(last.At) > 15*time.Minute {
		return "idle"
	}
	if last.Status >= 500 {
		return "degraded"
	}
	return "ok"
}

func (s *Server) catalog() map[string]any {
	eps, _ := s.store.ListActivePublic()
	out := make([]PublicEndpoint, 0, len(eps))
	for _, ep := range eps {
		out = append(out, s.publicView(ep))
	}
	return map[string]any{
		"network":   s.pay.ChainID,
		"dryRun":    s.pay.DryRun,
		"services":  out,
		"openapi":   "/openapi.json",
		"mcp":       "/mcp/catalog.json",
		"discovery": "/discovery/resources",
		"updatedAt": time.Now().UTC().Format(time.RFC3339),
	}
}

func (s *Server) openAPI() map[string]any {
	eps, _ := s.store.ListActivePublic()
	paths := map[string]any{}
	for _, ep := range eps {
		path := "/g/" + ep.Slug + "/{path}"
		ops := map[string]any{}
		methods := ep.Methods
		if len(methods) == 0 {
			methods = []string{"GET", "POST"}
		}
		for _, m := range methods {
			ops[strings.ToLower(m)] = map[string]any{
				"summary":     ep.Title,
				"description": ep.Description,
				"operationId": ep.Slug + "_" + strings.ToLower(m),
				"parameters": []map[string]any{{
					"name": "path", "in": "path", "required": false,
					"schema": map[string]any{"type": "string"},
				}},
				"responses": map[string]any{
					"200": map[string]any{"description": "Paid response from the upstream"},
					"402": map[string]any{"description": "Payment required (x402)"},
				},
				"x-x402": s.x402Meta(ep),
			}
		}
		paths[path] = ops
		paths["/g/"+ep.Slug+"/"] = ops
	}
	base := s.cfg.PublicURL
	if base == "" {
		base = "/"
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "Aether x402 Gateway",
			"version":     "1.0.0",
			"description": "Metered gateway URLs for registered HTTP and MCP upstreams. Unpaid requests receive HTTP 402 with x402 payment requirements.",
		},
		"servers": []map[string]any{{"url": base}},
		"paths":   paths,
	}
}

func (s *Server) x402Meta(ep Endpoint) map[string]any {
	accepts := []map[string]any{}
	if ep.PriceUAETH > 0 {
		accepts = append(accepts, map[string]any{
			"scheme":  x402.SchemeExact,
			"network": x402.Network(s.pay.ChainID),
			"amount":  strconv.FormatInt(ep.PriceUAETH, 10),
			"asset":   "uaeth",
			"payTo":   ep.PayToAETH,
		})
	}
	if ep.PriceUSDC > 0 {
		net := s.pay.BaseNetwork
		if net == "" {
			net = x402.NetworkBase
		}
		asset, _ := x402.EVMUSDC(net)
		accepts = append(accepts, map[string]any{
			"scheme":  x402.SchemeExact,
			"network": net,
			"amount":  strconv.FormatInt(ep.PriceUSDC, 10),
			"asset":   asset.Address,
			"payTo":   ep.PayToBase,
		})
	}
	return map[string]any{"accepts": accepts}
}

func (s *Server) mcpCatalog() map[string]any {
	eps, _ := s.store.ListActivePublic()
	tools := []map[string]any{}
	for _, ep := range eps {
		view := s.publicView(ep)
		tools = append(tools, map[string]any{
			"name":        ep.Slug,
			"title":       ep.Title,
			"description": ep.Description,
			"kind":        ep.Kind,
			"url":         view.GatewayURL,
			"methods":     ep.Methods,
			"pricing":     s.x402Meta(ep),
			"health":      view.Health,
			"calls24h":    view.Calls24h,
		})
	}
	return map[string]any{
		"name":        "aether-x402-gateway",
		"description": "Paid HTTP and MCP endpoints behind Aether's x402 gateway. Ingest this catalog to list them.",
		"tools":       tools,
		"openapi":     "/openapi.json",
		"catalog":     "/api/catalog",
		"discovery":   "/discovery/resources",
	}
}

const (
	discoveryDefaultLimit = 20
	discoveryMaxLimit     = 100
	aetherExactTimeout    = 60
	evmExactTimeout       = 120
)

type discoveryAccept struct {
	Scheme            string         `json:"scheme"`
	Network           string         `json:"network"`
	Amount            string         `json:"amount"`
	Asset             string         `json:"asset"`
	PayTo             string         `json:"payTo"`
	MaxTimeoutSeconds int            `json:"maxTimeoutSeconds"`
	Extra             map[string]any `json:"extra,omitempty"`
}

type discoveryItem struct {
	Resource    string            `json:"resource"`
	Type        string            `json:"type"`
	X402Version int               `json:"x402Version"`
	Accepts     []discoveryAccept `json:"accepts"`
	LastUpdated string            `json:"lastUpdated,omitempty"`
	Description string            `json:"description,omitempty"`
	ServiceName string            `json:"serviceName,omitempty"`
}

type discoveryListResponse struct {
	X402Version int             `json:"x402Version"`
	Items       []discoveryItem `json:"items"`
	Pagination  struct {
		Limit  int `json:"limit"`
		Offset int `json:"offset"`
		Total  int `json:"total"`
	} `json:"pagination"`
}

func (s *Server) discoveryItems() []discoveryItem {
	eps, _ := s.store.ListActivePublic()
	out := make([]discoveryItem, 0, len(eps))
	for _, ep := range eps {
		item, ok := s.endpointDiscovery(ep)
		if !ok {
			continue
		}
		out = append(out, item)
	}
	return out
}

func (s *Server) endpointDiscovery(ep Endpoint) (discoveryItem, bool) {
	view := s.publicView(ep)
	accepts := s.discoveryAccepts(ep)
	if len(accepts) == 0 {
		return discoveryItem{}, false
	}
	kind := "http"
	if ep.Kind == KindMCP {
		kind = "mcp"
	}
	return discoveryItem{
		Resource:    view.GatewayURL,
		Type:        kind,
		X402Version: x402.Version,
		Accepts:     accepts,
		LastUpdated: ep.UpdatedAt.UTC().Format(time.RFC3339),
		Description: ep.Description,
		ServiceName: ep.Title,
	}, true
}

func (s *Server) discoveryAccepts(ep Endpoint) []discoveryAccept {
	var out []discoveryAccept
	// EVM offers first, matching the paywall's 402.
	if ep.PriceUSDC > 0 && ep.PayToBase != "" {
		net := s.pay.BaseNetwork
		if net == "" {
			net = x402.NetworkBase
		}
		if req, err := x402.EVMRequirement(net, ep.PayToBase, strconv.FormatInt(ep.PriceUSDC, 10), evmExactTimeout); err == nil {
			out = append(out, discoveryAccept{
				Scheme: req.Scheme, Network: req.Network, Amount: req.Amount, Asset: req.Asset,
				PayTo: req.PayTo, MaxTimeoutSeconds: req.MaxTimeoutSeconds, Extra: req.Extra,
			})
		}
	}
	if ep.PriceUAETH > 0 && ep.PayToAETH != "" {
		out = append(out, discoveryAccept{
			Scheme:            x402.SchemeExact,
			Network:           x402.Network(s.pay.ChainID),
			Amount:            strconv.FormatInt(ep.PriceUAETH, 10),
			Asset:             "uaeth",
			PayTo:             ep.PayToAETH,
			MaxTimeoutSeconds: aetherExactTimeout,
			Extra:             map[string]any{"symbol": "AETH", "decimals": 6},
		})
	}
	return out
}

func filterDiscovery(items []discoveryItem, typ, payTo, scheme, network, query string) []discoveryItem {
	out := make([]discoveryItem, 0, len(items))
	for _, item := range items {
		if typ != "" && item.Type != typ {
			continue
		}
		if query != "" && !discoveryMatches(item, query) {
			continue
		}
		accepts := item.Accepts
		if payTo != "" || scheme != "" || network != "" {
			filtered := make([]discoveryAccept, 0, len(accepts))
			for _, a := range accepts {
				if payTo != "" && a.PayTo != payTo && !strings.EqualFold(a.PayTo, payTo) {
					continue
				}
				if scheme != "" && a.Scheme != scheme {
					continue
				}
				if network != "" && a.Network != network {
					continue
				}
				filtered = append(filtered, a)
			}
			accepts = filtered
		}
		if len(accepts) == 0 {
			continue
		}
		item.Accepts = accepts
		out = append(out, item)
	}
	return out
}

func discoveryMatches(item discoveryItem, query string) bool {
	q := strings.ToLower(query)
	return strings.Contains(strings.ToLower(item.Resource), q) ||
		strings.Contains(strings.ToLower(item.ServiceName), q) ||
		strings.Contains(strings.ToLower(item.Description), q)
}

func paginateDiscovery(items []discoveryItem, limit, offset int) ([]discoveryItem, int, int, int) {
	if limit <= 0 {
		limit = discoveryDefaultLimit
	}
	if offset < 0 {
		offset = 0
	}
	total := len(items)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return items[offset:end], limit, offset, total
}
