package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

func paidListing(url, name string, bazaar *x402.BazaarSpec) directory.Listing {
	return directory.Listing{
		Announcement: directory.Announcement{URL: url, Announcer: "aether1payee"},
		Manifest: paywall.Manifest{
			X402Version: 2, Name: name, Description: name + ", paid.", Network: "aether-1", PayTo: "aether1payee",
			Price: "1", Asset: "uaeth", Schemes: []string{"aether-memo", "exact"},
			Offers: []paywall.ManifestOffer{{
				Scheme: "exact", Network: x402.NetworkBase, Asset: "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913",
				PayTo: "0x224F319286af68cb958918CA423f6A7a76c77302", Price: "1000", Symbol: "USDC", PriceAmount: "0.001",
				ERC8004: &x402.ERC8004Agent{Registry: "eip155:8453:0x8004A169FB4a3325136EB29fA0ceB6D2e539a432", AgentID: "1237117"},
			}},
			Bazaar: bazaar,
		},
	}
}

func openAPIFor(t *testing.T, host string, listings []directory.Listing, err error) map[string]any {
	t.Helper()
	old := openAPIListings
	openAPIListings = func(context.Context) ([]directory.Listing, error) { return listings, err }
	t.Cleanup(func() { openAPIListings = old })
	req := httptest.NewRequest("GET", "/openapi.json", nil)
	req.Host = host
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	handleOpenAPI(rec, req)
	require.Equal(t, 200, rec.Code)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
	return doc
}

// Each paid service on this host is an operation with a 402 response and
// x-payment-info; services elsewhere, and paths over /api/, are left out.
func TestOpenAPI_PaidServicesOnThisHost(t *testing.T) {
	address := &x402.BazaarSpec{Method: "GET", QueryParams: map[string]string{"addr": "aether1xyz"}, Required: []string{"addr"},
		Output: &x402.BazaarOutput{Type: "json", Example: map[string]any{"address": "aether1xyz"}}}
	doc := openAPIFor(t, "explorer.example", []directory.Listing{
		paidListing("https://explorer.example/svc/hello", "Aether hello", nil),
		paidListing("https://explorer.example/svc/address", "Aether address report", address),
		paidListing("https://elsewhere.example/svc/other", "Someone else's", nil),
		paidListing("https://explorer.example/api/stats", "Over a free route", nil),
		paidListing("http://explorer.example/svc/plain", "Other scheme", nil),
	}, nil)
	paths := doc["paths"].(map[string]any)
	require.Contains(t, paths, "/api/agents", "the free routes stay")
	require.NotContains(t, paths, "/svc/other")
	require.NotContains(t, paths, "/svc/plain")
	stats := paths["/api/stats"].(map[string]any)["get"].(map[string]any)
	require.Equal(t, "stats", stats["operationId"], "a listing never replaces a free route")
	require.Equal(t, []any{}, stats["security"], "a free route declares no authentication")

	hello := paths["/svc/hello"].(map[string]any)["get"].(map[string]any)
	require.Equal(t, "Aether hello", hello["summary"])
	require.Equal(t, "paid_svc_hello", hello["operationId"])
	require.Equal(t, []any{}, hello["security"], "paid by x402, no other authentication")
	require.Contains(t, hello["responses"].(map[string]any), "402")
	info := hello["x-payment-info"].(map[string]any)
	require.Equal(t, map[string]any{"mode": "fixed", "currency": "USD", "amount": "0.001000"}, info["price"])
	protocols := info["protocols"].([]any)
	require.Len(t, protocols, 2)
	base := protocols[0].(map[string]any)["x402"].(map[string]any)
	require.Equal(t, "eip155:8453", base["network"])
	require.Equal(t, "1000", base["amount"])
	require.Equal(t, "0x224F319286af68cb958918CA423f6A7a76c77302", base["payTo"])
	require.Equal(t, "1237117", base["erc8004"].(map[string]any)["agentId"])
	aeth := protocols[1].(map[string]any)["x402"].(map[string]any)
	require.Equal(t, "cosmos:aether-1", aeth["network"])
	require.Equal(t, "uaeth", aeth["asset"])

	// hello takes no input and says so, in the form catalogs read.
	none := hello["requestBody"].(map[string]any)
	require.Equal(t, false, none["required"])
	empty := none["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	require.Equal(t, float64(0), empty["maxProperties"])
	require.NotContains(t, hello, "parameters")

	addr := paths["/svc/address"].(map[string]any)["get"].(map[string]any)
	require.NotContains(t, addr, "requestBody", "a service with parameters needs no empty body")
	params := addr["parameters"].([]any)
	require.Len(t, params, 1)
	p := params[0].(map[string]any)
	require.Equal(t, "addr", p["name"])
	require.Equal(t, true, p["required"])
	require.Equal(t, "aether1xyz", p["example"])
	ok := addr["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	require.Equal(t, map[string]any{"address": "aether1xyz"}, ok["example"])
}

// A POST service documents its JSON body.
func TestOpenAPI_PaidServiceWithBody(t *testing.T) {
	spec := &x402.BazaarSpec{Method: "POST", BodyType: "json", Body: map[string]any{"text": "hi", "n": float64(2)}, Required: []string{"text"}}
	doc := openAPIFor(t, "explorer.example", []directory.Listing{paidListing("https://explorer.example/svc/echo", "Echo", spec)}, nil)
	op := doc["paths"].(map[string]any)["/svc/echo"].(map[string]any)["post"].(map[string]any)
	schema := op["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	require.Equal(t, []any{"text"}, schema["required"])
	require.Equal(t, "number", schema["properties"].(map[string]any)["n"].(map[string]any)["type"])
}

// Without the directory the document is served all the same.
func TestOpenAPI_PaidServicesUnavailable(t *testing.T) {
	doc := openAPIFor(t, "explorer.example", nil, errors.New("node down"))
	require.Contains(t, doc["paths"].(map[string]any), "/api/agents")
}

func TestUSDAmount(t *testing.T) {
	for in, want := range map[string]string{"1000": "0.001000", "5000": "0.005000", "1": "0.000001", "2500000": "2.500000", "x": ""} {
		require.Equal(t, want, usdAmount(in), in)
	}
}
