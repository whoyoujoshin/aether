package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// The file is served only with --public-mcp, and for aethchain.org's flags
// it is registry/erc8004/registration.json, the draft in docs/ERC-8004.md.
func TestERC8004Registration(t *testing.T) {
	defer func(m, a string, r []erc8004Registration) { publicMCP, publicA2A, erc8004Registrations = m, a, r }(publicMCP, publicA2A, erc8004Registrations)
	get := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/.well-known/agent-registration.json", nil)
		req.Host = "explorer.aethchain.org"
		req.Header.Set("X-Forwarded-Proto", "https")
		handleERC8004Registration(rec, req)
		return rec
	}

	publicMCP, publicA2A, erc8004Registrations = "", "", nil
	require.Equal(t, http.StatusNotFound, get().Code)

	publicMCP, publicA2A = "https://mcp.aethchain.org/mcp", "https://mcp.aethchain.org/a2a"
	rec := get()
	require.Equal(t, http.StatusOK, rec.Code)
	var got, want any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	b, err := os.ReadFile("../../registry/erc8004/registration.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(b, &want))
	require.Equal(t, want, got)

	erc8004Registrations, err = parseERC8004Registrations(" 8453:1234, 1:567 ")
	require.NoError(t, err)
	var f erc8004File
	require.NoError(t, json.Unmarshal(get().Body.Bytes(), &f))
	require.Equal(t, []erc8004Registration{
		{AgentID: 1234, AgentRegistry: "eip155:8453:0x8004A169FB4a3325136EB29fA0ceB6D2e539a432"},
		{AgentID: 567, AgentRegistry: "eip155:1:0x8004A169FB4a3325136EB29fA0ceB6D2e539a432"},
	}, f.Registrations)

	for _, bad := range []string{"8453", "base:12", "8453:x", "0:1", "8453:-1"} {
		_, err := parseERC8004Registrations(bad)
		require.Error(t, err, bad)
	}
	r, err := parseERC8004Registrations("")
	require.NoError(t, err)
	require.Empty(t, r)
}
