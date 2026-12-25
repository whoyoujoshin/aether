package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestFundGenesisAddsBalances(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "genesis.json")
	g := map[string]any{
		"app_state": map[string]any{
			"auth": map[string]any{"accounts": []any{}},
			"bank": map[string]any{"balances": []any{}, "supply": []any{}},
		},
	}
	raw, _ := json.Marshal(g)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := FundGenesis(path, map[string]int64{"aether1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqnrql8a": 123}); err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	bank := out["app_state"].(map[string]any)["bank"].(map[string]any)
	bals := bank["balances"].([]any)
	if len(bals) != 1 {
		t.Fatalf("balances: %v", bals)
	}
}

func TestPortFreeAndAlloc(t *testing.T) {
	p, err := FreePort()
	if err != nil {
		t.Fatal(err)
	}
	if !PortFree(p) {
		t.Fatalf("port %d not free after release", p)
	}
}
