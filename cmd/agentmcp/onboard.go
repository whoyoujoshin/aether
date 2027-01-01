package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/whoyoujoshin/aether/wallet"
)

// Onboarding: `agentmcp init` sets up an agent wallet in one step, and
// request_testnet_funds lets an agent top itself up from a devnet's
// faucet (--faucet). aether-1 has no faucet, and the public testnet that
// had one was retired on 2026-12-05.

var (
	faucetURL string    // "" disables request_testnet_funds
	initOut   io.Writer = os.Stdout
	fundsWait           = 2 * time.Minute
)

type faucetResult struct {
	Status  int
	Success bool   `json:"success"`
	Message string `json:"message"`
	TxHash  string `json:"tx_hash"`
	// RetryAfterSeconds is when a refused request may succeed: the
	// faucet's Retry-After header, else its body's retry_after_seconds.
	RetryAfterSeconds int64 `json:"retry_after_seconds"`
}

func askFaucet(ctx context.Context, url, address string) (faucetResult, error) {
	body, _ := json.Marshal(map[string]string{"address": address})
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return faucetResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return faucetResult{}, err
	}
	defer resp.Body.Close()
	var r faucetResult
	bz, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if json.Unmarshal(bz, &r) != nil {
		r.Message = strings.TrimSpace(string(bz))
	}
	r.Status = resp.StatusCode
	if secs, err := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 64); err == nil && secs > 0 {
		r.RetryAfterSeconds = secs
	}
	return r, nil
}

type requestFundsInput struct{}

type requestFundsOutput struct {
	Status  string `json:"status" jsonschema:"sent (in a block), pending (sent, not confirmed yet)"`
	Address string `json:"address"`
	TxHash  string `json:"txHash,omitempty"`
	Message string `json:"message,omitempty"`
}

func toolRequestTestnetFunds(ctx context.Context, _ *mcp.CallToolRequest, _ requestFundsInput) (*mcp.CallToolResult, requestFundsOutput, error) {
	if faucetURL == "" {
		return nil, requestFundsOutput{}, newError(codeFaucetUnavailable, "no faucet is configured for "+chainID+" (devnets only, with --faucet; aether-1 has no faucet)")
	}
	w, err := newWallet()
	if err != nil {
		return nil, requestFundsOutput{}, err
	}
	acc, err := getOrCreateAgentAccount(w)
	if err != nil {
		return nil, requestFundsOutput{}, err
	}
	r, err := askFaucet(ctx, faucetURL, acc.Address)
	if err != nil {
		e := newError(codeFaucetUnavailable, "couldn't reach the faucet: "+err.Error())
		e.Retryable = true
		return nil, requestFundsOutput{}, e
	}
	switch {
	case r.Status == http.StatusOK && r.Success:
		return nil, requestFundsOutput{Status: "sent", Address: acc.Address, TxHash: r.TxHash, Message: r.Message}, nil
	case r.Status == http.StatusAccepted:
		return nil, requestFundsOutput{Status: "pending", Address: acc.Address, TxHash: r.TxHash, Message: r.Message}, nil
	case r.Status == http.StatusTooManyRequests:
		e := newError(codeFaucetRateLimited, "the faucet says: "+r.Message)
		e.RetryAfterSeconds = r.RetryAfterSeconds
		return nil, requestFundsOutput{}, e
	}
	return nil, requestFundsOutput{}, newError(codeFaucetUnavailable, fmt.Sprintf("the faucet refused (HTTP %d): %s", r.Status, r.Message))
}

// runInit is `agentmcp init`: create the agent wallet, fund it from a
// devnet's faucet when one is given, and print how to connect an MCP
// client. With neither --network nor --chain-id it sets up for aether-1.
func runInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	fs.StringVar(&keyringDir, "keyring-dir", defaultKeyringDir(), "directory for the agent's dedicated keyring")
	fs.StringVar(&accountName, "account-name", "agent", "name of the agent's key")
	fs.StringVar(&grpcEndpoint, "grpc", "", "node gRPC endpoint (default: the network's public node, else localhost:9090)")
	fs.StringVar(&rpcEndpoint, "rpc", "", "node CometBFT RPC endpoint (default: the network's public node, else http://localhost:26657)")
	fs.StringVar(&chainID, "chain-id", wallet.DefaultNetwork.ChainID, "chain ID")
	faucet := fs.String("faucet", "", "a devnet faucet's /request URL for starter funds (default: none)")
	noFaucet := fs.Bool("no-faucet", false, "don't request starter funds")
	mining := fs.Int("mining-max-threads", -1, "most CPU threads the agent's start_mining may use, carried into the printed configs (default: agentmcp's own, 1); 0 turns mining off")
	network := fs.String("network", "", `"mainnet" (the default when --chain-id isn't given): its chain ID and public endpoints; the key goes in an encrypted keyring and nothing is asked of a faucet`)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *mining < -1 || *mining > runtime.NumCPU() {
		return fmt.Errorf("--mining-max-threads must be 0 to %d (this computer's CPUs)", runtime.NumCPU())
	}
	keyringBackend = "test"
	if err := applyNetwork(fs, defaultNetworkName(fs, *network), nil); err != nil {
		return err
	}
	realFunds := false
	if n, ok := wallet.NetworkForChain(chainID); ok && n.Real {
		// Real funds: the key in an encrypted keyring, its passphrase
		// asked here or read from $AETHER_KEYRING_PASSPHRASE_FILE.
		realFunds, keyringBackend = true, "file"
	}
	if grpcEndpoint == "" {
		grpcEndpoint = "localhost:9090"
	}
	if rpcEndpoint == "" {
		rpcEndpoint = "http://localhost:26657"
	}
	if *noFaucet {
		*faucet = ""
	}
	out := initOut

	w, err := newWallet()
	if err != nil {
		return err
	}
	acc, err := w.GetAccount(accountName)
	if err != nil {
		created, mnemonic, err := w.CreateAccount(accountName)
		if err != nil {
			return err
		}
		acc = created
		fmt.Fprintf(out, "Created the agent's account %s\n\n", acc.Address)
		fmt.Fprintf(out, "  Back up this recovery phrase now -- it's shown only once, and anyone with it controls the account:\n\n    %s\n\n", mnemonic)
	} else {
		fmt.Fprintf(out, "Using the existing agent account %s\n\n", acc.Address)
	}

	if *faucet != "" {
		fmt.Fprintf(out, "Requesting testnet funds from %s ...\n", *faucet)
		r, err := askFaucet(context.Background(), *faucet, acc.Address)
		switch {
		case err != nil:
			fmt.Fprintf(out, "  couldn't reach the faucet (%v); fund %s yourself\n", err, acc.Address)
		case r.Success || r.Status == http.StatusAccepted:
			fmt.Fprintf(out, "  %s\n", firstNonEmpty(r.Message, "sent"))
			waitForFunds(out, acc.Address)
		default:
			fmt.Fprintf(out, "  the faucet said: %s\n", firstNonEmpty(r.Message, fmt.Sprintf("HTTP %d", r.Status)))
		}
	}

	command, installHint := selfCommand()
	serverArgs := []string{"--grpc", grpcEndpoint, "--rpc", rpcEndpoint, "--chain-id", chainID, "--keyring-dir", keyringDir,
		"--per-tx-limit", "1000000", "--daily-limit", "5000000"}
	if realFunds {
		serverArgs = append(serverArgs, "--keyring-backend", "file")
	}
	if accountName != "agent" {
		serverArgs = append(serverArgs, "--account-name", accountName)
	}
	if *mining >= 0 {
		serverArgs = append(serverArgs, "--mining-max-threads", strconv.Itoa(*mining))
	}
	fmt.Fprintf(out, "\nConnect an MCP client:\n")
	if installHint != "" {
		fmt.Fprintf(out, "  (first: %s)\n", installHint)
	}
	// On a network with real funds the key is in an encrypted keyring, so
	// the client must hand agentmcp the file holding its passphrase: the
	// configs below carry it, as the file this run read it from, or a
	// placeholder to fill in.
	var env map[string]string
	claudeEnv, codexEnv := "", ""
	if realFunds {
		passFile := os.Getenv("AETHER_KEYRING_PASSPHRASE_FILE")
		if passFile == "" {
			passFile = "<file holding the keyring passphrase>"
		} else if abs, err := filepath.Abs(passFile); err == nil {
			passFile = abs
		}
		env = map[string]string{"AETHER_KEYRING_PASSPHRASE_FILE": passFile}
		claudeEnv = " -e " + shellJoin([]string{"AETHER_KEYRING_PASSPHRASE_FILE=" + passFile})
		codexEnv = " --env " + shellJoin([]string{"AETHER_KEYRING_PASSPHRASE_FILE=" + passFile})
	}
	fmt.Fprintf(out, "\n  Claude Code:\n    claude mcp add aether-wallet%s -- %s %s\n", claudeEnv, command, shellJoin(serverArgs))
	type server struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env,omitempty"`
	}
	cfg, _ := json.MarshalIndent(map[string]any{"mcpServers": map[string]server{"aether-wallet": {command, serverArgs, env}}}, "  ", "  ")
	fmt.Fprintf(out, "\n  Claude Desktop, Cursor and other MCP clients (add to the client's MCP config;\n  Cursor: ~/.cursor/mcp.json, Claude Desktop: claude_desktop_config.json):\n  %s\n", cfg)
	fmt.Fprintf(out, "\n  Codex:\n    codex mcp add aether-wallet%s -- %s %s\n", codexEnv, command, shellJoin(serverArgs))
	type typedServer struct {
		Type    string            `json:"type"`
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env,omitempty"`
	}
	vscode, _ := json.MarshalIndent(map[string]any{"servers": map[string]typedServer{"aether-wallet": {"stdio", command, serverArgs, env}}}, "  ", "  ")
	fmt.Fprintf(out, "\n  VS Code (.vscode/mcp.json):\n  %s\n", vscode)
	openclaw, _ := json.MarshalIndent(map[string]any{"mcp": map[string]any{"servers": map[string]server{"aether-wallet": {command, serverArgs, env}}}}, "  ", "  ")
	fmt.Fprintf(out, "\n  OpenClaw (merge into ~/.openclaw/openclaw.json):\n  %s\n", openclaw)
	fmt.Fprintf(out, "\nEvery host, and the hosted servers that need no install: https://github.com/whoyoujoshin/aether/blob/main/docs/CONNECT.md\n")
	if realFunds {
		fmt.Fprintf(out, "\n%s holds real funds. The key is in an encrypted keyring: each config above sets\nAETHER_KEYRING_PASSPHRASE_FILE, the file (mode 0600) that holds its passphrase (docs/SERVICE-KEYS.md).\n", chainID)
	}
	fmt.Fprintf(out, "\nLimits: at most 1 AETH per payment and 5 AETH per 24h (change --per-tx-limit/--daily-limit, in uaeth).\n")
	switch threads := *mining; {
	case threads == 0:
		fmt.Fprintf(out, "Mining: off (--mining-max-threads 0).\n")
	default:
		if threads < 0 {
			threads = 1
		}
		fmt.Fprintf(out, "Mining: start_mining may use %d CPU thread(s) here (--mining-max-threads; 0 turns it off). Mine only on a machine\nyou own, or whose provider's terms allow mining: https://github.com/whoyoujoshin/aether/blob/main/docs/EARN-GAS.md\n", threads)
	}
	fmt.Fprintf(out, "For oversight add --approval-threshold \"0.5 AETH\" --approver <your address> and --notify-webhook <url>.\n")
	return nil
}

func waitForFunds(out io.Writer, address string) {
	client, err := wallet.NewClient(grpcEndpoint)
	if err != nil {
		return
	}
	defer client.Close()
	deadline := time.Now().Add(fundsWait)
	for time.Now().Before(deadline) {
		if bal, err := client.GetBalance(address); err == nil && bal.AmountOf(baseDenom).IsPositive() {
			fmt.Fprintf(out, "  balance: %s AETH\n", formatAeth(bal.AmountOf(baseDenom)))
			return
		}
		time.Sleep(3 * time.Second)
	}
	fmt.Fprintf(out, "  not in a block yet (blocks are ~6s apart); get_balance will show it shortly\n")
}

// selfCommand is how an MCP client should start this program. A `go run`
// binary lives in a temp dir that disappears, so it suggests installing.
func selfCommand() (command, installHint string) {
	exe, err := os.Executable()
	if err == nil {
		exe, _ = filepath.EvalSymlinks(exe)
	}
	// go run builds into a temporary go-build directory that's gone afterwards.
	if err != nil || strings.Contains(exe, "go-build") {
		return "agentmcp", "go install github.com/whoyoujoshin/aether/cmd/agentmcp@latest, so `agentmcp` is on your PATH"
	}
	return exe, ""
}

func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"'$`\\") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		quoted[i] = a
	}
	return strings.Join(quoted, " ")
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
