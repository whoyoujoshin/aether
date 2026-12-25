package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	chainID     = "aether-rc-e2e"
	minGasPrice = "0.0001uaeth"
	sendGas     = 400_000
	escrowGas   = 600_000
	gatewayHost = "pay.e2e.local"
	consoleHost = "console.e2e.local"
)

func (s *Stack) initChain() error {
	home := s.NodeHome
	if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
		return err
	}
	if out, err := runCmd(s.Bin["aetherd"], "init", "e2e", "--chain-id", chainID, "--home", home); err != nil {
		return fmt.Errorf("aetherd init: %w\n%s", err, out)
	}
	miner, err := createAccount(s.Wallet, "miner")
	if err != nil {
		return err
	}
	s.Accounts["miner"] = miner

	show, err := runCmd(s.Bin["aetherd"], "comet", "show-validator", "--home", home)
	if err != nil {
		return fmt.Errorf("show-validator: %w\n%s", err, show)
	}
	pkJSON := strings.TrimSpace(show)
	if i := strings.Index(pkJSON, "{"); i >= 0 {
		pkJSON = pkJSON[i:]
	}
	var pk any
	if err := json.Unmarshal([]byte(pkJSON), &pk); err != nil {
		return fmt.Errorf("show-validator JSON: %w (%s)", err, pkJSON)
	}
	ops := []map[string]any{{
		"name":             "founder",
		"consensus_pubkey": pk,
		"miner":            miner.Address,
	}}
	opsPath := filepath.Join(s.Work, "operators.json")
	opsBytes, _ := json.Marshal(ops)
	if err := os.WriteFile(opsPath, opsBytes, 0o600); err != nil {
		return err
	}
	genesisOut := filepath.Join(s.Work, "genesis.json")
	if out, err := runCmd(s.Bin["rcgenesis"],
		"--base", filepath.Join(home, "config", "genesis.json"),
		"--operators", opsPath,
		"--chain-id", chainID,
		"--genesis-time", time.Now().UTC().Format(time.RFC3339),
		"--out", genesisOut,
	); err != nil {
		return fmt.Errorf("rcgenesis: %w\n%s", err, out)
	}

	for _, name := range []string{"buyer", "seller", "payee", "arbiter", "gateway"} {
		acc, err := createAccount(s.Wallet, name)
		if err != nil {
			return err
		}
		s.Accounts[name] = acc
	}

	funds := map[string]int64{
		s.Accounts["buyer"].Address:   80_000_000,
		s.Accounts["seller"].Address:  20_000_000,
		s.Accounts["payee"].Address:   5_000_000,
		s.Accounts["arbiter"].Address: 5_000_000,
		s.Accounts["gateway"].Address: 5_000_000,
		miner.Address:                 1_000_000,
	}
	if err := FundGenesis(genesisOut, funds); err != nil {
		return err
	}
	if err := copyFile(genesisOut, filepath.Join(home, "config", "genesis.json")); err != nil {
		return err
	}
	if err := rewriteNodeConfig(home, s.Ports); err != nil {
		return err
	}
	return nil
}

func (s *Stack) startNode() error {
	logPath := filepath.Join(s.Work, "logs", "aetherd.log")
	p, err := s.Procs.Start("aetherd", s.Bin["aetherd"], logPath, nil,
		"start", "--home", s.NodeHome, "--minimum-gas-prices", minGasPrice,
		"--rpc.laddr", fmt.Sprintf("tcp://127.0.0.1:%d", s.Ports.RPC),
		"--p2p.laddr", fmt.Sprintf("tcp://127.0.0.1:%d", s.Ports.P2P),
		"--grpc.address", fmt.Sprintf("127.0.0.1:%d", s.Ports.GRPC),
	)
	if err != nil {
		return err
	}
	s.node = p
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		h, err := s.Client.GetLatestHeight()
		if err == nil && h >= 1 {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("aetherd did not produce block 1; see %s", logPath)
}

func rewriteNodeConfig(home string, ports Ports) error {
	cfg := filepath.Join(home, "config", "config.toml")
	b, err := os.ReadFile(cfg)
	if err != nil {
		return err
	}
	text := string(b)
	text = regexp.MustCompile(`(?m)^timeout_commit = .*$`).ReplaceAllString(text, `timeout_commit = "1s"`)
	text = regexp.MustCompile(`(?m)^pprof_laddr = .*$`).ReplaceAllString(text, `pprof_laddr = ""`)
	text = regexp.MustCompile(`(?m)^laddr = "tcp://127.0.0.1:26657"`).ReplaceAllString(text, fmt.Sprintf(`laddr = "tcp://127.0.0.1:%d"`, ports.RPC))
	text = regexp.MustCompile(`(?m)^laddr = "tcp://0.0.0.0:26656"`).ReplaceAllString(text, fmt.Sprintf(`laddr = "tcp://127.0.0.1:%d"`, ports.P2P))
	if err := os.WriteFile(cfg, []byte(text), 0o644); err != nil {
		return err
	}
	app := filepath.Join(home, "config", "app.toml")
	ab, err := os.ReadFile(app)
	if err != nil {
		return err
	}
	at := string(ab)
	at = regexp.MustCompile(`(?m)^address = "localhost:9090"`).ReplaceAllString(at, fmt.Sprintf(`address = "127.0.0.1:%d"`, ports.GRPC))
	at = regexp.MustCompile(`(?m)^minimum-gas-prices = .*$`).ReplaceAllString(at, `minimum-gas-prices = "`+minGasPrice+`"`)
	return os.WriteFile(app, []byte(at), 0o644)
}

func runCmd(bin string, args ...string) (string, error) {
	cmd := exec.Command(bin, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}
