package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeAPI answers POST /v1/messages from a script of responses and keeps
// every request it was sent.
type fakeAPI struct {
	mu       sync.Mutex
	bodies   []map[string]any
	headers  []http.Header
	answer   func(n int) string // the n-th response body (0-based)
	requests int
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/messages" {
		http.NotFound(w, r)
		return
	}
	b, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(b, &body)
	f.mu.Lock()
	n := f.requests
	f.requests++
	f.bodies = append(f.bodies, body)
	f.headers = append(f.headers, r.Header.Clone())
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, f.answer(n))
}

func message(stop string, content ...string) string {
	return `{"id":"msg_x","type":"message","role":"assistant","model":"claude-opus-5-5","content":[` + strings.Join(content, ",") +
		`],"stop_reason":"` + stop + `","stop_sequence":null,"usage":{"input_tokens":100,"output_tokens":50,"cache_creation_input_tokens":4000,"cache_read_input_tokens":0}}`
}

func toolUse(id, name, input string) string {
	return `{"type":"tool_use","id":"` + id + `","name":"` + name + `","input":` + input + `}`
}

// fakeWallet is an in-memory MCP server with one allowed tool and one the
// model must never be given.
func fakeWallet(t *testing.T) *mcp.ClientSession {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "fake-wallet", Version: "1"}, nil)
	type none struct{}
	type bal struct {
		Balance string `json:"balance"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "get_balance", Description: "the balance"}, func(context.Context, *mcp.CallToolRequest, none) (*mcp.CallToolResult, bal, error) {
		return nil, bal{Balance: "4250000uaeth"}, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "swap_aeth", Description: "never offered to a model"}, func(context.Context, *mcp.CallToolRequest, none) (*mcp.CallToolResult, none, error) {
		t.Error("swap_aeth was called")
		return nil, none{}, nil
	})
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := server.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "agentsim-test", Version: "1"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	return sess
}

func testModelAgent(t *testing.T, api *fakeAPI, maxCalls int) *modelAgent {
	t.Helper()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	cfg := modelConfig{name: "claude-opus-5-5", effort: "medium", every: time.Second, maxCalls: maxCalls, maxUSD: 5,
		maxTokens: 16000, baseURL: srv.URL, fallbacks: true, results: 6000}
	s := &sim{cfg: config{chainID: "aether-rc-test", duration: time.Hour, work: t.TempDir(), model: cfg, jobBudget: 200000, jobExpiry: "3m", jobWords: 6, maxOpenJobs: 2},
		start: time.Now(), seen: map[string]bool{}, jobs: map[string]*jobRecord{}}
	a := &agent{name: "model-free-1", role: "model-free", sess: fakeWallet(t), sim: s,
		res: &agentResult{Name: "model-free-1", Role: "model-free", JobFails: map[string]int{}}}
	s.agents = append(s.agents, a)
	m, err := newModelAgent(a, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.log.Close() })
	if err := m.loadTools(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.system = m.persona()
	return m
}

func TestModelAgent_AWakeUpRunsTheToolsItChooses(t *testing.T) {
	api := &fakeAPI{answer: func(n int) string {
		switch n {
		case 0:
			return message("tool_use", `{"type":"text","text":"Checking my balance."}`,
				toolUse("tu_1", "get_balance", `{}`), toolUse("tu_2", "save_notes", `{"notes":"balance checked; mine next"}`))
		default:
			return message("end_turn", `{"type":"text","text":"Waiting for finds."}`)
		}
	}}
	m := testModelAgent(t, api, 12)
	if err := m.wake(context.Background()); err != nil {
		t.Fatal(err)
	}
	if api.requests != 2 {
		t.Fatalf("%d requests, want 2", api.requests)
	}
	first := api.bodies[0]
	if first["model"] != "claude-opus-5-5" || first["fallbacks"] != "default" {
		t.Fatalf("model %v fallbacks %v", first["model"], first["fallbacks"])
	}
	if oc, _ := first["output_config"].(map[string]any); oc["effort"] != "medium" {
		t.Fatalf("output_config %v", first["output_config"])
	}
	if beta := api.headers[0].Get("anthropic-beta"); !strings.Contains(beta, "server-side-fallback-2026-07-01") {
		t.Fatalf("anthropic-beta %q", beta)
	}
	if h := api.headers[0]; h.Get("X-Api-Key") != "test-key" && h.Get("Authorization") != "Bearer test-key" {
		t.Fatalf("the API key wasn't sent: %v", h)
	}
	sys, _ := first["system"].([]any)
	if len(sys) != 1 || sys[0].(map[string]any)["cache_control"] == nil {
		t.Fatalf("system %v: want one block with cache_control", first["system"])
	}
	var names []string
	for _, tool := range first["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "get_balance,save_notes" {
		t.Fatalf("tools %v: only the allowed ones and the notes tool", names)
	}
	// The second request carries both results, in one user message after
	// the assistant's turn.
	msgs := api.bodies[1]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("%d messages in the second request", len(msgs))
	}
	last, _ := json.Marshal(msgs[2])
	if !strings.Contains(string(last), "4250000uaeth") || !strings.Contains(string(last), `"tool_use_id":"tu_2"`) {
		t.Fatalf("tool results: %s", last)
	}
	if m.notes != "balance checked; mine next" || !strings.Contains(m.wakeMessage(), "balance checked; mine next") {
		t.Fatal("the notes weren't kept for the next wake-up")
	}
	u := m.usage
	if u.Requests != 2 || u.ToolCalls != 2 || u.Tools["get_balance"] != 1 || u.CacheWrite != 8000 {
		t.Fatalf("usage %+v", *u)
	}
	// 2 × (100 in, 4000 cache write, 50 out) at $4/$20 per million.
	want := 2 * (100*4 + 4000*4*1.25 + 50*20) / 1e6
	if d := u.CostUSD - want; d > 1e-9 || d < -1e-9 {
		t.Fatalf("cost %f, want %f", u.CostUSD, want)
	}
}

func TestModelAgent_AWakeUpStopsAtItsCallLimit(t *testing.T) {
	api := &fakeAPI{answer: func(n int) string {
		return message("tool_use", toolUse("tu_"+string(rune('a'+n)), "get_balance", `{}`))
	}}
	m := testModelAgent(t, api, 2)
	if err := m.wake(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Two requests whose calls are run, then the closing one, whose call
	// isn't.
	if api.requests != 3 || m.usage.Tools["get_balance"] != 2 {
		t.Fatalf("%d requests, %d calls run", api.requests, m.usage.Tools["get_balance"])
	}
	closing, _ := json.Marshal(api.bodies[2]["messages"])
	if !strings.Contains(string(closing), "last tool call for this wake-up") {
		t.Fatal("the closing request didn't say to stop")
	}
}

func TestModelAgent_AnUnknownToolIsAnError(t *testing.T) {
	m := testModelAgent(t, &fakeAPI{answer: func(int) string { return message("end_turn") }}, 5)
	text, isErr := m.runTool(context.Background(), "swap_aeth", json.RawMessage(`{}`))
	if !isErr || !strings.Contains(text, "no tool") {
		t.Fatalf("%q %v", text, isErr)
	}
}
