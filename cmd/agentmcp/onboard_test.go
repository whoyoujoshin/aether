package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func fakeFaucet(t *testing.T, status int, body string) (*httptest.Server, *atomic.Value) {
	var got atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		got.Store(req["address"])
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func TestRequestTestnetFunds(t *testing.T) {
	setupAgent(t)
	defer func(u string) { faucetURL = u }(faucetURL)
	w, _ := newWallet()
	agent, _ := getOrCreateAgentAccount(w)

	srv, got := fakeFaucet(t, http.StatusOK, `{"success":true,"message":"sent 10 AETH","tx_hash":"ABC"}`)
	faucetURL = srv.URL
	_, out, err := toolRequestTestnetFunds(context.Background(), nil, requestFundsInput{})
	require.NoError(t, err)
	require.Equal(t, requestFundsOutput{Status: "sent", Address: agent.Address, TxHash: "ABC", Message: "sent 10 AETH"}, out)
	require.Equal(t, agent.Address, got.Load(), "funds go to the agent's own address")

	srv, _ = fakeFaucet(t, http.StatusAccepted, `{"success":false,"message":"not yet confirmed","tx_hash":"DEF"}`)
	faucetURL = srv.URL
	_, out, err = toolRequestTestnetFunds(context.Background(), nil, requestFundsInput{})
	require.NoError(t, err)
	require.Equal(t, "pending", out.Status)

	srv, _ = fakeFaucet(t, http.StatusTooManyRequests, `{"success":false,"code":"address_cooldown","message":"please wait 23h59m","retry_after_seconds":86340}`)
	faucetURL = srv.URL
	_, _, err = toolRequestTestnetFunds(context.Background(), nil, requestFundsInput{})
	ae := requireCode(t, err, codeFaucetRateLimited)
	require.Contains(t, ae.Message, "23h59m")
	require.EqualValues(t, 86340, ae.RetryAfterSeconds, "the faucet's wait is passed on")

	faucetURL = "http://127.0.0.1:1"
	_, _, err = toolRequestTestnetFunds(context.Background(), nil, requestFundsInput{})
	ae = requireCode(t, err, codeFaucetUnavailable)
	require.True(t, ae.Retryable)

	faucetURL = ""
	_, _, err = toolRequestTestnetFunds(context.Background(), nil, requestFundsInput{})
	requireCode(t, err, codeFaucetUnavailable)
}

func TestInit_CreatesFundsAndPrintsClientConfig(t *testing.T) {
	setupAgent(t)
	dir := t.TempDir()
	srv, got := fakeFaucet(t, http.StatusOK, `{"success":true,"message":"sent"}`)
	var buf bytes.Buffer
	origOut, origWait := initOut, fundsWait
	initOut, fundsWait = &buf, 10*time.Millisecond
	t.Cleanup(func() { initOut, fundsWait = origOut, origWait })

	keys := filepath.Join(dir, "agent keys")
	require.NoError(t, runInit([]string{"--keyring-dir", keys, "--chain-id", "aether-devnet", "--faucet", srv.URL, "--grpc", "127.0.0.1:1"}))
	out := buf.String()
	require.Contains(t, out, "Created the agent's account aether1")
	require.Contains(t, out, "recovery phrase")
	addr := strings.Fields(strings.SplitN(out, "account ", 2)[1])[0]
	require.Equal(t, addr, got.Load(), "the new account is what gets funded")
	require.Contains(t, out, "claude mcp add aether-wallet -- agentmcp", "a go-test binary isn't a stable command: suggest installing")
	require.Contains(t, out, "'"+keys+"'", "paths with spaces are quoted for the shell")

	// The printed JSON is valid config naming the same keyring.
	start := strings.Index(out, "{")
	var cfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.NewDecoder(strings.NewReader(out[start:])).Decode(&cfg))
	require.Contains(t, cfg.MCPServers["aether-wallet"].Args, keys)

	// And a line or block for each other host, naming the same keyring.
	require.Contains(t, out, "codex mcp add aether-wallet -- agentmcp")
	for _, host := range []string{"VS Code (.vscode/mcp.json):", "OpenClaw (merge into ~/.openclaw/openclaw.json):"} {
		i := strings.Index(out, host)
		require.Positive(t, i, host)
		var block map[string]any
		require.NoError(t, json.NewDecoder(strings.NewReader(out[i+len(host):])).Decode(&block), host)
		bz, _ := json.Marshal(block)
		require.Contains(t, string(bz), `"aether-wallet"`, host)
		require.Contains(t, string(bz), strings.ReplaceAll(keys, `\`, `\\`), host)
	}

	// Running it again reuses the account and never prints the phrase again.
	buf.Reset()
	require.NoError(t, runInit([]string{"--keyring-dir", keys, "--no-faucet", "--chain-id", "aether-devnet"}))
	require.Contains(t, buf.String(), "Using the existing agent account "+addr)
	require.NotContains(t, buf.String(), "recovery phrase")
	require.Contains(t, buf.String(), "--grpc localhost:9090 --rpc http://localhost:26657", "a devnet gets no public defaults")
}

func TestInit_CarriesTheMiningCapIntoEveryConfig(t *testing.T) {
	setupAgent(t)
	keys := filepath.Join(t.TempDir(), "keys")
	var buf bytes.Buffer
	origOut := initOut
	initOut = &buf
	t.Cleanup(func() { initOut = origOut })

	// Without the flag the configs leave the cap to agentmcp's default.
	require.NoError(t, runInit([]string{"--keyring-dir", keys, "--no-faucet", "--chain-id", "aether-devnet"}))
	require.Equal(t, 1, strings.Count(buf.String(), "--mining-max-threads"), "only the closing note names it")
	require.Contains(t, buf.String(), "Mining: start_mining may use 1 CPU thread(s)")

	// With it, every host's config carries the owner's cap.
	buf.Reset()
	require.NoError(t, runInit([]string{"--keyring-dir", keys, "--no-faucet", "--chain-id", "aether-devnet", "--mining-max-threads", "0"}))
	out := buf.String()
	require.Contains(t, out, "claude mcp add aether-wallet -- agentmcp")
	// Claude Code, the JSON config, Codex, VS Code and OpenClaw each name
	// the cap once, and the closing note once more.
	require.Equal(t, 6, strings.Count(out, "--mining-max-threads"), out)
	require.Equal(t, 2, strings.Count(out, "--mining-max-threads 0\n"), "the two shell lines")
	require.Equal(t, 3, strings.Count(out, `"--mining-max-threads",`), "the three JSON configs")
	require.Contains(t, out, "Mining: off (--mining-max-threads 0).")

	// A cap past this computer's CPUs is refused before anything is made.
	require.Error(t, runInit([]string{"--keyring-dir", keys, "--no-faucet", "--chain-id", "aether-devnet", "--mining-max-threads", strconv.Itoa(runtime.NumCPU() + 1)}))
}
