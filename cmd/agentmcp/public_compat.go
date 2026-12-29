package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// leaveOutOutputSchemas drops outputSchema from the public server's
// tools/list. Every caller pays for that answer in context, and the
// output schemas were about four fifths of it (~57 KB of ~70 KB for 13
// tools). A tool's result still carries structuredContent, which the
// MCP spec allows without an outputSchema. The local wallet (stdio)
// keeps them. The tools are copied: the server's own stay as they are.
func leaveOutOutputSchemas(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		if err != nil || method != "tools/list" {
			return res, err
		}
		list, ok := res.(*mcp.ListToolsResult)
		if !ok {
			return res, err
		}
		out := *list
		out.Tools = make([]*mcp.Tool, len(list.Tools))
		for i, t := range list.Tools {
			c := *t
			c.OutputSchema = nil
			out.Tools[i] = &c
		}
		return &out, nil
	}
}

// methodNotFound answers a JSON-RPC call to a method the server doesn't
// have with a JSON-RPC error (-32601), as JSON-RPC 2.0 requires. The SDK
// answers it over Streamable HTTP with a plain-text 400 ("JSON RPC not
// handled"), which a client can't match to its request. Only that answer
// is replaced; every other response, streamed or not, passes through.
func methodNotFound(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Body == nil {
			h.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "failed to read body", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) > 0 && trimmed[0] == '[' {
			// A batch would run every call in it for one request's share
			// of the caller's rate limit. MCP dropped batching in
			// 2025-06-18; this server takes one message per request.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"JSON-RPC batches are not supported: send one request per HTTP request"}}`+"\n")
			return
		}
		if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &call) != nil ||
			len(call.ID) == 0 || string(call.ID) == "null" || call.Method == "" {
			h.ServeHTTP(w, r) // a notification or not JSON: the SDK answers
			return
		}
		cw := &catch400{ResponseWriter: w}
		h.ServeHTTP(cw, r)
		if !cw.caught {
			return
		}
		if !strings.HasPrefix(cw.buf.String(), "JSON RPC not handled") {
			cw.ResponseWriter.WriteHeader(http.StatusBadRequest)
			_, _ = cw.ResponseWriter.Write(cw.buf.Bytes())
			return
		}
		resp, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      call.ID,
			"error":   map[string]any{"code": -32601, "message": "Method not found: " + call.Method},
		})
		hd := cw.ResponseWriter.Header()
		hd.Del("X-Content-Type-Options")
		hd.Set("Content-Type", "application/json")
		hd.Del("Content-Length")
		cw.ResponseWriter.WriteHeader(http.StatusOK)
		_, _ = cw.ResponseWriter.Write(resp)
	})
}

// catch400 holds back a 400 answer so methodNotFound can replace it.
type catch400 struct {
	http.ResponseWriter
	caught, wrote bool
	buf           bytes.Buffer
}

func (c *catch400) WriteHeader(code int) {
	if c.wrote || c.caught {
		return
	}
	if code == http.StatusBadRequest {
		c.caught = true
		return
	}
	c.wrote = true
	c.ResponseWriter.WriteHeader(code)
}

func (c *catch400) Write(p []byte) (int, error) {
	if c.caught {
		return c.buf.Write(p)
	}
	c.wrote = true
	return c.ResponseWriter.Write(p)
}

func (c *catch400) Flush() {
	if c.caught {
		return
	}
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (c *catch400) Unwrap() http.ResponseWriter { return c.ResponseWriter }
