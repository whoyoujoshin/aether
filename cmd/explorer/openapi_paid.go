package main

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

// Paid services in /openapi.json.
//
// x402 catalogs that crawl a site (x402scan, AgentCash) find its paid
// endpoints in /openapi.json: an operation with a 402 response and
// x-payment-info (the price in USD and the x402 networks it takes). The
// explorer adds each service listed in the on-chain directory whose URL
// is on the origin the document was asked for, built from its manifest:
// the price and offers, and the request and response the manifest's
// bazaar description gives. Services on other hosts are left out: this
// document speaks only for its own site.

// openAPIListings is the directory's listings (a variable for tests).
var openAPIListings = func(ctx context.Context) ([]directory.Listing, error) {
	return serviceDirectory().Listings(ctx)
}

// openAPIListingsWait bounds how long /openapi.json waits for the
// directory; without an answer in time it is served without paid routes.
const openAPIListingsWait = 3 * time.Second

// requestOrigin is the scheme and host the request was made to.
func requestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + strings.ToLower(r.Host)
}

// withPaidServices adds the paid routes on origin to the encoded document.
func withPaidServices(r *http.Request, doc []byte) []byte {
	type result struct {
		listings []directory.Listing
		err      error
	}
	ch := make(chan result, 1)
	go func() {
		l, err := openAPIListings(r.Context())
		ch <- result{l, err}
	}()
	var listings []directory.Listing
	select {
	case res := <-ch:
		if res.err != nil {
			directoryLog.printf("service directory: %v; /openapi.json served without paid routes", res.err)
			return doc
		}
		listings = res.listings
	case <-time.After(openAPIListingsWait):
		directoryLog.printf("service directory: no answer in %s; /openapi.json served without paid routes", openAPIListingsWait)
		return doc
	}
	paid := paidPaths(listings, requestOrigin(r))
	if len(paid) == 0 {
		return doc
	}
	var m map[string]any
	if json.Unmarshal(doc, &m) != nil {
		return doc
	}
	paths, _ := m["paths"].(map[string]any)
	if paths == nil {
		return doc
	}
	for p, item := range paid {
		if _, taken := paths[p]; !taken {
			paths[p] = item
		}
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return doc
	}
	return out
}

var nonIdent = regexp.MustCompile(`[^A-Za-z0-9]+`)

// paidPaths is an OpenAPI path item for each listing served on origin.
func paidPaths(listings []directory.Listing, origin string) map[string]any {
	out := map[string]any{}
	for _, l := range listings {
		u, err := url.Parse(l.URL)
		if err != nil || strings.ToLower(u.Scheme+"://"+u.Host) != origin {
			continue
		}
		path := u.Path
		if path == "" {
			path = "/"
		}
		if strings.HasPrefix(path, "/api/") || path == "/" {
			continue // never over the explorer's own routes
		}
		method, op := paidOperation(l.Manifest, path)
		out[path] = map[string]any{method: op}
	}
	return out
}

// paidOperation documents one paid endpoint from its manifest.
func paidOperation(m paywall.Manifest, path string) (string, map[string]any) {
	method := "get"
	spec := m.Bazaar
	if spec != nil && spec.Method != "" {
		method = strings.ToLower(spec.Method)
	}
	op := map[string]any{
		"operationId": "paid_" + strings.Trim(nonIdent.ReplaceAllString(path, "_"), "_"),
		"tags":        []string{"paid"},
		"summary":     m.Name,
		"security":    []any{}, // paid by x402, no other authentication
		"description": m.Description + " Paid per request with x402: the first request answers 402 with the terms (PAYMENT-REQUIRED header); pay and retry.",
	}
	response := map[string]any{"type": "object"}
	if spec != nil && spec.Output != nil && spec.Output.Example != nil {
		response["example"] = spec.Output.Example
	}
	op["responses"] = map[string]any{
		"200": map[string]any{"description": "The paid answer", "content": map[string]any{"application/json": map[string]any{"schema": response}}},
		"402": map[string]any{"description": "Payment Required: the x402 terms are in the PAYMENT-REQUIRED header (base64 JSON)"},
	}
	if spec != nil {
		required := map[string]bool{}
		for _, r := range spec.Required {
			required[r] = true
		}
		if method == "get" || method == "head" || method == "delete" {
			var params []map[string]any
			for _, name := range sortedKeys(spec.QueryParams) {
				params = append(params, map[string]any{
					"name": name, "in": "query", "required": required[name],
					"schema": map[string]any{"type": "string"}, "example": spec.QueryParams[name],
				})
			}
			if params != nil {
				op["parameters"] = params
			}
		} else if len(spec.Body) > 0 {
			props := map[string]any{}
			for k, v := range spec.Body {
				props[k] = map[string]any{"type": jsonKind(v)}
			}
			schema := map[string]any{"type": "object", "properties": props, "example": spec.Body}
			if len(spec.Required) > 0 {
				schema["required"] = spec.Required
			}
			op["requestBody"] = map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": schema}}}
		}
	}
	if op["parameters"] == nil && op["requestBody"] == nil {
		// A service that takes no input still declares it: x402scan and
		// AgentCash skip a paid operation with neither parameters nor a
		// request body as having no input schema. An optional body that
		// may hold nothing says "no input" in the form they read.
		op["requestBody"] = map[string]any{
			"required":    false,
			"description": "No input: send the request with no body or query.",
			"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{
				"type": "object", "properties": map[string]any{}, "maxProperties": 0, "additionalProperties": false,
			}}},
		}
	}
	if info := paymentInfo(m); info != nil {
		op["x-payment-info"] = info
	}
	return method, op
}

// paymentInfo is x-payment-info: the price in USD (from a USDC offer) and
// each x402 offer the service makes.
func paymentInfo(m paywall.Manifest) map[string]any {
	var protocols []map[string]any
	var usd string
	for _, o := range m.Offers {
		if o.Scheme != x402.SchemeExact {
			continue
		}
		p := map[string]any{"scheme": o.Scheme, "network": o.Network, "asset": o.Asset, "payTo": o.PayTo, "amount": o.Price}
		if o.ERC8004 != nil {
			p["erc8004"] = o.ERC8004
		}
		protocols = append(protocols, map[string]any{"x402": p})
		if o.Symbol == "USDC" && usd == "" {
			usd = usdAmount(o.Price)
		}
	}
	for _, s := range m.Schemes {
		if s == x402.SchemeExact {
			protocols = append(protocols, map[string]any{"x402": map[string]any{
				"scheme": s, "network": "cosmos:" + m.Network, "asset": m.Denom(), "payTo": m.PayTo, "amount": m.Price,
			}})
			break
		}
	}
	if len(protocols) == 0 {
		return nil
	}
	info := map[string]any{"protocols": protocols}
	if usd != "" {
		info["price"] = map[string]any{"mode": "fixed", "currency": "USD", "amount": usd}
	}
	return info
}

// usdAmount renders USDC base units (6 decimals) as decimal USD with six
// places: "1000" -> "0.001000". "" if it isn't a whole number.
func usdAmount(units string) string {
	v, ok := new(big.Int).SetString(units, 10)
	if !ok || v.Sign() < 0 {
		return ""
	}
	q, r := new(big.Int).QuoRem(v, big.NewInt(1_000_000), new(big.Int))
	frac := r.String()
	return q.String() + "." + strings.Repeat("0", 6-len(frac)) + frac
}

func jsonKind(v any) string {
	switch v.(type) {
	case bool:
		return "boolean"
	case float64, int, int64:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "string"
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
