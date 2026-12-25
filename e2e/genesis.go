package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
)

// FundGenesis adds uaeth balances (and matching BaseAccounts) to a
// local genesis file. This is a test-only genesis: the live chain
// still mines every AETH.
func FundGenesis(path string, funds map[string]int64) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var g map[string]any
	if err := json.Unmarshal(raw, &g); err != nil {
		return err
	}
	app, _ := g["app_state"].(map[string]any)
	if app == nil {
		return fmt.Errorf("%s: no app_state", path)
	}
	auth, _ := app["auth"].(map[string]any)
	bank, _ := app["bank"].(map[string]any)
	if auth == nil || bank == nil {
		return fmt.Errorf("%s: missing auth or bank genesis", path)
	}
	accounts, _ := auth["accounts"].([]any)
	balances, _ := bank["balances"].([]any)
	seen := map[string]bool{}
	maxNum := int64(-1)
	for _, a := range accounts {
		m, _ := a.(map[string]any)
		if m == nil {
			continue
		}
		if addr, _ := m["address"].(string); addr != "" {
			seen[addr] = true
		}
		switch n := m["account_number"].(type) {
		case string:
			if v, err := strconv.ParseInt(n, 10, 64); err == nil && v > maxNum {
				maxNum = v
			}
		case float64:
			if int64(n) > maxNum {
				maxNum = int64(n)
			}
		}
	}
	var supply int64
	for addr, amount := range funds {
		if amount <= 0 {
			continue
		}
		if !seen[addr] {
			maxNum++
			accounts = append(accounts, map[string]any{
				"@type":          "/cosmos.auth.v1beta1.BaseAccount",
				"address":        addr,
				"pub_key":        nil,
				"account_number": strconv.FormatInt(maxNum, 10),
				"sequence":       "0",
			})
			seen[addr] = true
		}
		balances = append(balances, map[string]any{
			"address": addr,
			"coins": []any{
				map[string]any{"denom": "uaeth", "amount": strconv.FormatInt(amount, 10)},
			},
		})
		supply += amount
	}
	auth["accounts"] = accounts
	bank["balances"] = balances
	bank["supply"] = []any{
		map[string]any{"denom": "uaeth", "amount": strconv.FormatInt(supply, 10)},
	}
	out, err := json.MarshalIndent(g, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o644)
}
