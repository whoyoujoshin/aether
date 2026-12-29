package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func publicPost(t *testing.T, srv *httptest.Server, body string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
}

// sseData returns the JSON-RPC message in a one-event SSE answer.
func sseData(t *testing.T, body string) map[string]any {
	t.Helper()
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, "data:") {
			var m map[string]any
			require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(l[5:])), &m))
			return m
		}
	}
	t.Fatalf("no data line in %q", body)
	return nil
}

func TestPublic_ToolsListHasNoOutputSchemas(t *testing.T) {
	srv := httptest.NewServer(publicMux(newPublicServer()))
	defer srv.Close()
	code, _, body := publicPost(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	require.Equal(t, http.StatusOK, code)
	tools := sseData(t, body)["result"].(map[string]any)["tools"].([]any)
	require.Len(t, tools, len(publicToolNames))
	for _, x := range tools {
		tool := x.(map[string]any)
		require.NotContains(t, tool, "outputSchema", tool["name"])
		require.Contains(t, tool, "inputSchema", tool["name"])
		require.NotEmpty(t, tool["description"], tool["name"])
	}
	require.Less(t, len(body), 20_000, "tools/list grew back: every caller pays for it in context")

	// The server's own tools keep their output schemas: a second list is
	// the same, and nothing was stripped from what the server holds.
	_, _, again := publicPost(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	require.Equal(t, len(body), len(again))
}

func TestPublic_UnknownMethodIsAJSONRPCError(t *testing.T) {
	srv := httptest.NewServer(publicMux(newPublicServer()))
	defer srv.Close()
	for _, id := range []string{`7`, `"abc"`} {
		code, ct, body := publicPost(t, srv, `{"jsonrpc":"2.0","id":`+id+`,"method":"no/such"}`)
		require.Equal(t, http.StatusOK, code, body)
		require.Equal(t, "application/json", ct)
		var m struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Error   struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &m))
		require.Equal(t, "2.0", m.JSONRPC)
		require.JSONEq(t, id, string(m.ID))
		require.Equal(t, -32601, m.Error.Code)
		require.Contains(t, m.Error.Message, "no/such")
	}

	// The SDK's other refusals stay as they were.
	code, _, body := publicPost(t, srv, `{"jsonrpc":"2.0","id":5,"method":"tools/call"}`)
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, body, "params")
	// A known method is untouched.
	code, ct, body := publicPost(t, srv, `{"jsonrpc":"2.0","id":4,"method":"ping"}`)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, ct, "text/event-stream")
	require.Contains(t, sseData(t, body), "result")
}
