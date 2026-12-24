package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAPI_DescribesEveryRoute(t *testing.T) {
	rec := httptest.NewRecorder()
	handleOpenAPI(rec, httptest.NewRequest("GET", "/api/openapi.json", nil))
	require.Equal(t, 200, rec.Code)
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var doc struct {
		OpenAPI string `json:"openapi"`
		Paths   map[string]struct {
			Get  openAPIOp `json:"get"`
			Post openAPIOp `json:"post"`
		} `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
	require.Equal(t, "3.1.0", doc.OpenAPI)

	routes := apiRoutes()
	require.Len(t, doc.Paths, len(routes))
	for _, rt := range routes {
		path, ok := doc.Paths[rt.path]
		require.True(t, ok, rt.path)
		op := path.Get
		if apiMethod(rt.path) == "post" {
			op = path.Post
		}
		require.NotEmpty(t, op.Summary, rt.path)
		if rt.response == nil {
			require.Contains(t, string(op.Responses["200"]), `"image/svg+xml"`, "%s serves an image", rt.path)
		} else {
			require.Contains(t, string(op.Responses["200"]), `"properties"`, "%s has no response schema", rt.path)
		}
		for _, p := range rt.params {
			found := false
			for _, q := range op.Parameters {
				found = found || (q.Name == p.name && q.Required == p.required)
			}
			require.True(t, found, "%s: parameter %s", rt.path, p.name)
		}
	}
}

type openAPIOp struct {
	Summary    string `json:"summary"`
	Parameters []struct {
		Name     string `json:"name"`
		Required bool   `json:"required"`
	} `json:"parameters"`
	Responses map[string]json.RawMessage `json:"responses"`
}

// Every /api/ route main serves comes from apiRoutes (so it's in the
// document), apart from the document itself.
func TestOpenAPI_NoRouteRegisteredOutsideTheTable(t *testing.T) {
	src, err := os.ReadFile("main.go")
	require.NoError(t, err)
	literal := regexp.MustCompile(`HandleFunc\("(/api/[^"]*)"`).FindAllStringSubmatch(string(src), -1)
	for _, m := range literal {
		require.Equal(t, "/api/openapi.json", m[1], "register API routes in apiRoutes, not main")
	}
}

// Each handler reads exactly the query parameters its route documents.
func TestOpenAPI_ParametersMatchHandlers(t *testing.T) {
	files := []string{"main.go", "detail.go", "grants.go", "ibc.go", "aa.go", "miner.go", "services.go", "agents.go", "helix.go", "locations_optin.go", "arena.go", "arena_leaderboard.go", "agentprofile.go", "agentfind.go"}
	var src strings.Builder
	for _, f := range files {
		bz, err := os.ReadFile(f)
		require.NoError(t, err)
		src.Write(bz)
	}
	read := map[string]bool{}
	for _, m := range regexp.MustCompile(`URL\.Query\(\)\.Get\("([a-z]+)"\)`).FindAllStringSubmatch(src.String(), -1) {
		read[m[1]] = true
	}
	documented := map[string]bool{}
	for _, rt := range apiRoutes() {
		for _, p := range rt.params {
			documented[p.name] = true
		}
	}
	require.Equal(t, read, documented)
}

func TestLLMsTxt(t *testing.T) {
	defer func(f string) { publicFaucet = f }(publicFaucet)
	publicFaucet = "https://faucet.example/request"
	req := httptest.NewRequest("GET", "/llms.txt", nil)
	req.Host = "explorer.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	handleLLMsTxt(rec, req)

	body := rec.Body.String()
	require.Equal(t, "text/plain; charset=utf-8", rec.Header().Get("Content-Type"))
	require.True(t, strings.HasPrefix(body, "# Aether\n\n> "), "llms.txt starts with an H1 and a blockquote summary")
	for _, want := range []string{
		"https://explorer.example/api/agents",
		"https://explorer.example/api/openapi.json",
		"POST https://faucet.example/request/batch",
		"GET https://faucet.example/status?address=",
		"io.github.whoyoujoshin/aether-wallet",
		"send_aeth",
	} {
		require.Contains(t, body, want)
	}
}

// On aether-1, llms.txt tells an agent it can fund itself and where the
// job board is, and names the public MCP server when there is one.
func TestLLMsTxt_MainnetFundYourselfAndFindWork(t *testing.T) {
	savedChain, savedMCP := chainID, publicMCP
	t.Cleanup(func() { chainID, publicMCP = savedChain, savedMCP })
	chainID, publicMCP = "aether-1", "https://mcp.example/mcp"
	req := httptest.NewRequest("GET", "/llms.txt", nil)
	req.Host = "explorer.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	handleLLMsTxt(rec, req)
	body := rec.Body.String()
	for _, want := range []string{
		"## Fund yourself and find work",
		"open_account",
		"start_mining",
		"https://open.aethchain.org/request",
		"https://pool.aethchain.org",
		"docs/MERGED-MINING.md",
		"https://explorer.example/job-board",
		"https://explorer.example/job-board/start",
		"find_jobs",
		"offer_on_job",
		"https://mcp.example/mcp",
		"AGENTS.md",
	} {
		require.Contains(t, body, want)
	}
}

// robots.txt and sitemap.xml are real files, not the HTML app.
func TestRobotsAndSitemap(t *testing.T) {
	req := httptest.NewRequest("GET", "/robots.txt", nil)
	req.Host = "explorer.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	handleRobotsTxt(rec, req)
	require.Equal(t, "text/plain; charset=utf-8", rec.Header().Get("Content-Type"))
	robots := rec.Body.String()
	require.True(t, strings.HasPrefix(robots, "User-agent: *\n"))
	require.Contains(t, robots, "Disallow: /api/\n")
	require.Contains(t, robots, "Allow: /api/openapi.json\n")
	require.Contains(t, robots, "Sitemap: https://explorer.example/sitemap.xml\n")
	require.Contains(t, robots, "https://explorer.example/llms.txt")

	rec = httptest.NewRecorder()
	handleSitemap(rec, httptest.NewRequest("GET", "/sitemap.xml", nil))
	require.Equal(t, "application/xml; charset=utf-8", rec.Header().Get("Content-Type"))
	sitemap := rec.Body.String()
	require.True(t, strings.HasPrefix(sitemap, `<?xml version="1.0" encoding="UTF-8"?>`))
	require.Contains(t, sitemap, "<loc>http://example.com/job-board</loc>")
	require.Contains(t, sitemap, "<loc>http://example.com/job-board/start</loc>")
	require.Contains(t, sitemap, "<loc>http://example.com/arena</loc>")
	require.Contains(t, sitemap, "<loc>http://example.com/about</loc>")
	require.Contains(t, sitemap, "<loc>http://example.com/llms.txt</loc>")
	require.NotContains(t, sitemap, "/quest", "retired pages aren't advertised")
}

func TestFaucetEndpoints(t *testing.T) {
	batch, status := faucetEndpoints("https://f.example/request")
	require.Equal(t, "https://f.example/request/batch", batch)
	require.Equal(t, "https://f.example/status", status)
	batch, _ = faucetEndpoints("https://f.example/drip")
	require.Empty(t, batch, "an unknown faucet layout isn't guessed at")
}

// The document is also at /openapi.json, where tools look for one by
// convention (without it the SPA's HTML answered there).
func TestOpenAPI_AlsoAtTheRoot(t *testing.T) {
	src, err := os.ReadFile("main.go")
	require.NoError(t, err)
	require.Contains(t, string(src), `mux.HandleFunc("/openapi.json", withCORS(withNodeLimit(handleOpenAPI)))`)
}

// Older A2A clients probe agent.json; it is the same card as agent-card.json.
func TestA2A_AgentJSONAliasRegistered(t *testing.T) {
	src, err := os.ReadFile("main.go")
	require.NoError(t, err)
	require.Contains(t, string(src), `mux.HandleFunc("/.well-known/agent.json", withCORS(handleAgentCard))`)
}

// info.x-guidance is set: catalogs of x402 services read it.
func TestOpenAPI_HasGuidance(t *testing.T) {
	doc, err := openAPIDoc()
	require.NoError(t, err)
	var m struct {
		Info map[string]any `json:"info"`
	}
	require.NoError(t, json.Unmarshal(doc, &m))
	g, _ := m.Info["x-guidance"].(string)
	require.Contains(t, g, "/api/agents")
	contact, _ := m.Info["contact"].(map[string]any)
	require.Equal(t, "support@aethchain.org", contact["email"], "catalogs ask for info.contact")
}
