package osmo

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
)

// audit3 WAL-2: the fee of every Osmosis transaction is worked out from
// what the REST node says (base fee, simulated gas, spot price). A lying
// node must not be able to have the wallet sign away the account's OSMO
// or USDC as fee: above a ceiling (2 OSMO, 1 USDC) nothing is signed.

// audit3FeeNode answers the fee questions with whatever the test sets,
// raw, and records the fee of every transaction it is sent.
type audit3FeeNode struct {
	mu       sync.Mutex
	cfg      Config
	balances sdk.Coins
	baseFee  string // the raw JSON body of cur_eip_base_fee
	spot     string // the raw JSON body of spot_price_by_denom ("" : not a fee token)
	simulate string // the raw JSON body of simulate
	fees     []txtypes.Fee
}

func (n *audit3FeeNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/cosmos/auth/v1beta1/account_info/"):
		io.WriteString(w, `{"info":{"account_number":"42","sequence":"7"}}`)
	case strings.HasPrefix(p, "/cosmos/bank/v1beta1/balances/"):
		var bs []map[string]string
		for _, c := range n.balances {
			bs = append(bs, map[string]string{"denom": c.Denom, "amount": c.Amount.String()})
		}
		json.NewEncoder(w).Encode(map[string]any{"balances": bs})
	case p == "/osmosis/txfees/v1beta1/cur_eip_base_fee":
		io.WriteString(w, n.baseFee)
	case p == "/osmosis/txfees/v1beta1/spot_price_by_denom":
		if n.spot == "" {
			w.WriteHeader(400)
			io.WriteString(w, `{"code":3,"message":"not a fee token"}`)
			return
		}
		io.WriteString(w, n.spot)
	case p == "/cosmos/tx/v1beta1/simulate":
		io.WriteString(w, n.simulate)
	case p == "/cosmos/tx/v1beta1/txs" && r.Method == http.MethodPost:
		var req struct {
			TxBytes string `json:"tx_bytes"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		b, _ := base64.StdEncoding.DecodeString(req.TxBytes)
		var raw txtypes.TxRaw
		var ai txtypes.AuthInfo
		if raw.Unmarshal(b) == nil && ai.Unmarshal(raw.AuthInfoBytes) == nil && ai.Fee != nil {
			n.fees = append(n.fees, *ai.Fee)
		}
		// Refused, so the caller doesn't wait for a block: the point is
		// that it was signed and sent at all.
		io.WriteString(w, `{"tx_response":{"txhash":"AB","code":13,"raw_log":"this test's node takes nothing"}}`)
	default:
		w.WriteHeader(404)
	}
}

func (n *audit3FeeNode) signed() []txtypes.Fee {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]txtypes.Fee(nil), n.fees...)
}

const (
	audit3HonestBaseFee  = `{"base_fee":"0.0030"}`
	audit3HonestSimulate = `{"gas_info":{"gas_used":"150000"}}`
	audit3HonestSpot     = `{"poolID":"1","spot_price":"5.0"}`
)

func audit3FeeSetup(t *testing.T, held ...sdk.Coin) (*audit3FeeNode, *Client, keyring.Keyring) {
	t.Helper()
	cfg := Mainnet()
	node := &audit3FeeNode{cfg: cfg, balances: sdk.NewCoins(held...), baseFee: audit3HonestBaseFee, simulate: audit3HonestSimulate, spot: audit3HonestSpot}
	srv := httptest.NewServer(node)
	t.Cleanup(srv.Close)
	cfg.REST = []string{srv.URL}
	kr, err := OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Create(kr, "osmo"); err != nil {
		t.Fatal(err)
	}
	return node, NewClient(cfg), kr
}

func audit3Units(n sdkmath.Int) string {
	return fmt.Sprintf("%s.%06s", n.QuoRaw(1_000_000), n.ModRaw(1_000_000))
}

// audit3Paths are the three things the wallet signs on Osmosis.
func audit3Paths(c *Client, kr keyring.Keyring) map[string]func() error {
	ctx := context.Background()
	return map[string]func() error{
		"a 0.10 USDC swap": func() error {
			_, _, err := c.Swap(ctx, kr, sdkmath.NewInt(100_000), sdkmath.NewInt(1))
			return err
		},
		"a send home of 1 AETH": func() error {
			_, _, err := c.SendHome(ctx, kr, sdkmath.NewInt(1_000_000), "aether1someone")
			return err
		},
		"a withdrawal of 0.10 USDC": func() error {
			_, err := c.SendTo(ctx, kr, "osmo1someoneelse", sdk.NewInt64Coin(c.Cfg.USDC, 100_000))
			return err
		},
	}
}

// The report's first case: the node names a base fee of 140 uosmo a gas,
// and the account holds 50 OSMO.
func TestAudit3_Fee_GasPriceHasACeiling(t *testing.T) {
	cfg := Mainnet()
	node, c, kr := audit3FeeSetup(t, sdk.NewInt64Coin(cfg.USDC, 3_000_000), sdk.NewInt64Coin("uosmo", 50_000_000), sdk.NewInt64Coin(cfg.AETHDenom(), 2_000_000))
	node.baseFee = `{"base_fee":"140"}`
	for what, do := range audit3Paths(c, kr) {
		before := len(node.signed())
		err := do()
		for _, f := range node.signed()[before:] {
			t.Errorf("signed a fee of %s (%s OSMO) for %s because the node said so", f.Amount, audit3Units(f.Amount.AmountOf("uosmo")), what)
		}
		if err == nil || !strings.Contains(err.Error(), "ceiling") {
			t.Errorf("%s: want a refusal naming the ceiling, got %v", what, err)
		}
	}
}

// The same through the simulated gas: an honest price, a dishonest
// amount of gas.
func TestAudit3_Fee_SimulatedGasHasACeiling(t *testing.T) {
	cfg := Mainnet()
	for _, gasUsed := range []string{
		"400000000",            // 560,020,000 gas at 0.0045: 2.52 OSMO
		"9000000000000",        // far beyond a block
		"13176245766935394012", // ×14 wraps a uint64 to a small number
		"18446744073709551615", // the largest uint64
	} {
		node, c, kr := audit3FeeSetup(t, sdk.NewInt64Coin(cfg.USDC, 3_000_000), sdk.NewInt64Coin("uosmo", 50_000_000), sdk.NewInt64Coin(cfg.AETHDenom(), 2_000_000))
		node.simulate = `{"gas_info":{"gas_used":"` + gasUsed + `"}}`
		for what, do := range audit3Paths(c, kr) {
			before := len(node.signed())
			err := do()
			for _, f := range node.signed()[before:] {
				t.Errorf("simulated gas %s: signed a fee of %s for %d gas for %s because the node said so", gasUsed, f.Amount, f.GasLimit, what)
			}
			if err == nil {
				t.Errorf("simulated gas %s, %s: no error", gasUsed, what)
			}
		}
	}
}

// The report's second case: no OSMO, so the fee is paid in USDC at the
// node's spot price, and the node names a price that makes the fee
// nearly all the USDC left.
func TestAudit3_Fee_USDCFeeHasACeiling(t *testing.T) {
	cfg := Mainnet()
	node, c, kr := audit3FeeSetup(t, sdk.NewInt64Coin(cfg.USDC, 3_000_000), sdk.NewInt64Coin(cfg.AETHDenom(), 2_000_000))
	node.spot = `{"poolID":"1","spot_price":"0.00045"}` // 1035 uosmo "costs" 2.875 USDC
	for what, do := range audit3Paths(c, kr) {
		before := len(node.signed())
		err := do()
		for _, f := range node.signed()[before:] {
			t.Errorf("signed a fee of %s USDC for %s because the node said so", audit3Units(f.Amount.AmountOf(cfg.USDC)), what)
		}
		if err == nil || !strings.Contains(err.Error(), "ceiling") {
			t.Errorf("%s: want a refusal naming the ceiling, got %v", what, err)
		}
	}
	// A gas price over the OSMO ceiling isn't laundered through USDC by
	// a spot price that makes it look cheap.
	node.baseFee = `{"base_fee":"140"}`
	node.spot = `{"poolID":"1","spot_price":"1000000"}`
	before := len(node.signed())
	_, _, err := c.Swap(context.Background(), kr, sdkmath.NewInt(100_000), sdkmath.NewInt(1))
	if n := len(node.signed()) - before; n != 0 || err == nil {
		t.Errorf("a 48.3 OSMO fee paid as a few millionths of a USDC: signed %d, err %v", n, err)
	}
}

// Answers that aren't usable numbers are errors: nothing is signed on
// them, and nothing panics.
func TestAudit3_Fee_UnusableNodeAnswers(t *testing.T) {
	cfg := Mainnet()
	type lie struct{ baseFee, simulate, spot string }
	var lies []lie
	for _, v := range []string{`"0"`, `"0.0"`, `"-1"`, `"-0.0030"`, `""`, `"abc"`, `"NaN"`, `"Inf"`, `"+Inf"`, `"1e30"`, `"1e-30"`, `"0x10"`, `"1/3"`, `" 0.003"`, `"0.003 "`, `"."`, `"1."`, `".5"`, `"1.2.3"`, `null`,
		`"` + strings.Repeat("9", 400) + `"`, `"0.` + strings.Repeat("0", 400) + `1"`} {
		lies = append(lies, lie{baseFee: `{"base_fee":` + v + `}`})
		lies = append(lies, lie{spot: `{"spot_price":` + v + `}`})
	}
	lies = append(lies, lie{baseFee: `{}`}, lie{spot: `{}`})
	for _, v := range []string{`"0"`, `"-5"`, `""`, `"abc"`, `"1.5"`, `"1e6"`, `"99999999999999999999999999"`, `null`} {
		lies = append(lies, lie{simulate: `{"gas_info":{"gas_used":` + v + `}}`})
	}
	lies = append(lies, lie{simulate: `{}`}, lie{simulate: `{"gas_info":null}`})
	for _, l := range lies {
		// With OSMO for the base-fee and gas cases; without, so the fee
		// goes through the spot price, for the spot cases.
		held := []sdk.Coin{sdk.NewInt64Coin(cfg.USDC, 3_000_000), sdk.NewInt64Coin(cfg.AETHDenom(), 2_000_000)}
		if l.spot == "" {
			held = append(held, sdk.NewInt64Coin("uosmo", 50_000_000))
		}
		node, c, kr := audit3FeeSetup(t, held...)
		name := "honest"
		if l.baseFee != "" {
			node.baseFee, name = l.baseFee, "base fee "+l.baseFee
		}
		if l.simulate != "" {
			node.simulate, name = l.simulate, "simulate "+l.simulate
		}
		if l.spot != "" {
			node.spot, name = l.spot, "spot price "+l.spot
		}
		if len(name) > 80 {
			name = name[:80] + "…"
		}
		for what, do := range audit3Paths(c, kr) {
			before := len(node.signed())
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("%s, %s: panic: %v", name, what, r)
					}
				}()
				err = do()
			}()
			for _, f := range node.signed()[before:] {
				t.Errorf("%s: signed a fee of %s for %d gas for %s", name, f.Amount, f.GasLimit, what)
			}
			if err == nil {
				t.Errorf("%s, %s: no error", name, what)
			}
		}
	}
}

// Honest answers still sign, in OSMO and in USDC, and a fee right at the
// ceiling passes.
func TestAudit3_Fee_HonestFeesStillSign(t *testing.T) {
	cfg := Mainnet()
	node, c, kr := audit3FeeSetup(t, sdk.NewInt64Coin(cfg.USDC, 3_000_000), sdk.NewInt64Coin("uosmo", 50_000_000), sdk.NewInt64Coin(cfg.AETHDenom(), 2_000_000))
	for what, do := range audit3Paths(c, kr) {
		before := len(node.signed())
		_ = do() // the node refuses every broadcast: the error isn't the point
		got := node.signed()[before:]
		if len(got) != 1 || got[0].Amount.String() != "1035uosmo" || got[0].GasLimit != 230_000 {
			t.Errorf("%s: signed %v", what, got)
		}
	}
	// 230,000 gas at 8.69565… uosmo is exactly 2,000,000 uosmo: at the
	// ceiling, signed. One more uosmo isn't.
	node.baseFee = `{"base_fee":"5.797101449275362"}` // ×1.5 ×230,000 = 1,999,999.99…, rounded up to 2,000,000
	before := len(node.signed())
	c.Swap(context.Background(), kr, sdkmath.NewInt(100_000), sdkmath.NewInt(1))
	if got := node.signed()[before:]; len(got) != 1 || got[0].Amount.String() != "2000000uosmo" {
		t.Errorf("at the ceiling: signed %v", got)
	}
	node.baseFee = `{"base_fee":"5.7971015"}`
	before = len(node.signed())
	c.Swap(context.Background(), kr, sdkmath.NewInt(100_000), sdkmath.NewInt(1))
	if got := node.signed()[before:]; len(got) != 0 {
		t.Errorf("one uosmo over the ceiling: signed %v", got)
	}

	// In USDC: 259 at the honest price.
	node2, c2, kr2 := audit3FeeSetup(t, sdk.NewInt64Coin(cfg.USDC, 3_000_000), sdk.NewInt64Coin(cfg.AETHDenom(), 2_000_000))
	c2.Swap(context.Background(), kr2, sdkmath.NewInt(100_000), sdkmath.NewInt(1))
	if got := node2.signed(); len(got) != 1 || got[0].Amount.String() != "259"+cfg.USDC {
		t.Errorf("in USDC: signed %v", got)
	}
}
