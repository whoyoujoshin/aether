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
	last, err := s.store.LastCall(ep.ID)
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
	eps, _ := s.store.ListActive()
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
		"updatedAt": time.Now().UTC().Format(time.RFC3339),
	}
}

func (s *Server) openAPI() map[string]any {
	eps, _ := s.store.ListActive()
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
	eps, _ := s.store.ListActive()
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
	}
}
