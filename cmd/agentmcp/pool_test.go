package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/osmo"
)

// poolFake is Osmosis's REST as the pool tools read it: a pool of 1,000
// AETH and 1,000 USDC (spot price 1), estimates at 0.8% under spot, and
// swaps and transfers that move the account's balances.
type poolFake struct {
	mu         sync.Mutex
	cfg        osmo.Config
	balances   sdk.Coins
	txs        []string // message type URLs, in order
	events     map[string]string
	pendingN   int // how many more times the packet reads as pending
	estimates  int
	worseAfter int // after this many estimates, quote worseBps instead of 992
	worseBps   int64
}

func (f *poolFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/cosmos/auth/v1beta1/account_info/"):
		io.WriteString(w, `{"info":{"account_number":"42","sequence":"7"}}`)
	case strings.HasPrefix(p, "/cosmos/bank/v1beta1/balances/"):
		var bs []map[string]string
		for _, c := range f.balances {
			bs = append(bs, map[string]string{"denom": c.Denom, "amount": c.Amount.String()})
		}
		json.NewEncoder(w).Encode(map[string]any{"balances": bs})
	case p == "/osmosis/txfees/v1beta1/cur_eip_base_fee":
		io.WriteString(w, `{"base_fee":"0.0030"}`)
	case p == "/osmosis/poolmanager/v1beta1/pools/3737":
		io.WriteString(w, `{"pool":{"pool_params":{"swap_fee":"0.003000000000000000"},"pool_assets":[`+
			`{"token":{"denom":"`+f.cfg.AETHDenom()+`","amount":"1000000000"}},{"token":{"denom":"`+f.cfg.USDC+`","amount":"1000000000"}}]}}`)
	case p == "/osmosis/poolmanager/v1beta1/3737/estimate/single_pool_swap_exact_amount_in":
		f.estimates++
		in, err := sdk.ParseCoinNormalized(r.URL.Query().Get("token_in"))
		if err != nil {
			w.WriteHeader(400)
			return
		}
		bps := int64(992) // 0.8% under spot
		if f.worseAfter > 0 && f.estimates > f.worseAfter && f.worseBps > 0 {
			bps = f.worseBps
		}
		out := in.Amount.MulRaw(bps).QuoRaw(1000)
		io.WriteString(w, `{"token_out_amount":"`+out.String()+`"}`)
	case p == "/cosmos/tx/v1beta1/simulate":
		io.WriteString(w, `{"gas_info":{"gas_used":"150000"}}`)
	case p == "/cosmos/tx/v1beta1/txs" && r.Method == http.MethodPost:
		var req struct {
			TxBytes string `json:"tx_bytes"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		b, _ := base64.StdEncoding.DecodeString(req.TxBytes)
		hash := f.apply(b)
		json.NewEncoder(w).Encode(map[string]any{"tx_response": map[string]any{"txhash": hash, "code": 0}})
	case strings.HasPrefix(p, "/cosmos/tx/v1beta1/txs/"):
		hash := strings.TrimPrefix(p, "/cosmos/tx/v1beta1/txs/")
		ev, ok := f.events[hash]
		if !ok {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, `{"tx_response":{"height":"100","txhash":"`+hash+`","code":0,"events":`+ev+`}}`)
	case strings.HasPrefix(p, "/ibc/core/channel/v1/channels/channel-111112/ports/transfer/packet_commitments/"):
		if f.pendingN > 0 {
			f.pendingN--
			io.WriteString(w, `{"commitment":"q83v"}`)
			return
		}
		w.WriteHeader(404)
		io.WriteString(w, `{"code":5,"message":"packet commitment not found"}`)
	default:
		w.WriteHeader(500)
	}
}

// apply records a broadcast transaction and does what it would do.
func (f *poolFake) apply(b []byte) string {
	var raw txtypes.TxRaw
	var body txtypes.TxBody
	_ = raw.Unmarshal(b)
	_ = body.Unmarshal(raw.BodyBytes)
	typ := body.Messages[0].TypeUrl
	f.txs = append(f.txs, typ)
	hash := strings.ToUpper(strings.Repeat("cd", 31)) + string(rune('A'+len(f.txs)))
	switch typ {
	case "/osmosis.poolmanager.v1beta1.MsgSwapExactAmountIn":
		aeth := f.balances.AmountOf(f.cfg.AETHDenom())
		if aeth.IsPositive() { // a sell: all the AETH for USDC
			f.balances = f.balances.Sub(sdk.NewCoin(f.cfg.AETHDenom(), aeth)).Add(sdk.NewCoin(f.cfg.USDC, aeth.MulRaw(992).QuoRaw(1000)))
			f.events[hash] = `[{"type":"token_swapped","attributes":[{"key":"tokens_out","value":"` + aeth.MulRaw(992).QuoRaw(1000).String() + f.cfg.USDC + `"}]}]`
			return hash
		}
		f.balances = f.balances.Sub(sdk.NewInt64Coin(f.cfg.USDC, 2_500_000)).Add(sdk.NewInt64Coin(f.cfg.AETHDenom(), 2_480_000))
		f.events[hash] = `[{"type":"token_swapped","attributes":[{"key":"tokens_out","value":"2480000` + f.cfg.AETHDenom() + `"}]}]`
	default: // the transfer home
		f.balances = f.balances.Sub(sdk.NewCoin(f.cfg.AETHDenom(), f.balances.AmountOf(f.cfg.AETHDenom())))
		f.events[hash] = `[{"type":"send_packet","attributes":[{"key":"packet_sequence","value":"9"}]}]`
	}
	return hash
}

func setupPool(t *testing.T) (*poolFake, keyring.Keyring) {
	t.Helper()
	setupAgent(t)
	cfg := osmo.Mainnet()
	fake := &poolFake{cfg: cfg, events: map[string]string{}, pendingN: 2,
		balances: sdk.NewCoins(sdk.NewInt64Coin(cfg.USDC, 10_000_000), sdk.NewInt64Coin("uosmo", 1_000_000))}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg.REST = []string{srv.URL}
	kr, err := osmo.OpenTest(filepath.Join(t.TempDir(), "osmosis"))
	require.NoError(t, err)
	origPool, origOn, origClient, origKR, origPoll := usdcPool, usdcPoolOn, newOsmoClient, openOsmoKeyring, poolPollInterval
	origSlip, origUSDC, origAETH := swapMaxSlippageBps, swapMaxUSDC, swapMaxAETH
	usdcPool, usdcPoolOn, poolPollInterval = cfg, true, 10*time.Millisecond
	osmoUSDCPerTx, osmoUSDCDaily = 5_000_000, 6_000_000
	// Existing trades spend 2.5 USDC and 100 AETH; keep those tests
	// inside a raised cap. The swap tests set the conservative defaults.
	swapMaxSlippageBps, swapMaxUSDC, swapMaxAETH = 5000, 10_000_000, 200_000_000
	newOsmoClient = func() *osmo.Client { return osmo.NewClient(cfg) }
	openOsmoKeyring = func() (keyring.Keyring, error) { return kr, nil }
	t.Cleanup(func() {
		usdcPool, usdcPoolOn, newOsmoClient, openOsmoKeyring, poolPollInterval = origPool, origOn, origClient, origKR, origPoll
		osmoUSDCPerTx, osmoUSDCDaily = 0, 0
		swapMaxSlippageBps, swapMaxUSDC, swapMaxAETH = origSlip, origUSDC, origAETH
	})
	return fake, kr
}

func TestPool_QuoteAndCost(t *testing.T) {
	setupPool(t)
	_, q, err := toolQuoteAethUSDC(context.Background(), nil, quoteAethUSDCInput{Side: "buy", Amount: "2.5 USDC"})
	require.NoError(t, err)
	require.Equal(t, "2.48", q.Out.Amount)
	require.Equal(t, "2455200", q.MinOutput.Base, "1% under the estimate")
	require.Equal(t, "1.000000", q.SpotPrice)
	require.InDelta(t, 0.81, q.CostPercent, 0.01)
	require.Equal(t, uint64(3737), q.Pool.ID)

	_, q, err = toolQuoteAethUSDC(context.Background(), nil, quoteAethUSDCInput{Side: "sell", Amount: "100 AETH", SlippagePercent: 2})
	require.NoError(t, err)
	require.Equal(t, "USDC", q.Out.Asset)
	require.Equal(t, "99.2", q.Out.Amount)
	require.InDelta(t, 0.8, q.CostPercent, 0.01)

	for _, bad := range []quoteAethUSDCInput{{Side: "buy", Amount: "2.5"}, {Side: "buy", Amount: "2.5 AETH"}, {Side: "swap", Amount: "1 AETH"}, {Side: "sell", Amount: "0 AETH"}} {
		_, _, err := toolQuoteAethUSDC(context.Background(), nil, bad)
		require.Error(t, err, "%+v", bad)
	}
}

func TestPool_NoAccountSaysHowToMakeOne(t *testing.T) {
	setupPool(t)
	_, _, err := toolGetOsmosisAccount(context.Background(), nil, struct{}{})
	require.ErrorContains(t, err, "agentmcp osmosis-account create")
	require.Equal(t, codeOsmosisAccountMissing, err.(*agentError).Code)
}

// A buy swaps, sends the AETH home, follows the packet to its arrival,
// and a retry under the same key trades nothing more.
func TestPool_BuyAeth(t *testing.T) {
	fake, kr := setupPool(t)
	addr, _, err := osmo.Create(kr, "osmo")
	require.NoError(t, err)

	_, acct, err := toolGetOsmosisAccount(context.Background(), nil, struct{}{})
	require.NoError(t, err)
	require.Equal(t, addr, acct.Address)
	require.Equal(t, "10", acct.USDC.Amount)

	// What quote_aeth_usdc showed for 2.5 USDC: 2.48 AETH, 2,455,200 uaeth at 1%.
	in := poolTradeInput{Amount: "2.5 USDC", MinOutput: "2455200", IdempotencyKey: "buy-1", WaitSeconds: 20}
	_, out, err := toolBuyAeth(context.Background(), nil, in)
	require.NoError(t, err)
	require.Equal(t, poolStatusArrived, out.Status, "%+v", out)
	require.Equal(t, "2.48", out.Got.Amount)
	require.NotEmpty(t, out.SwapTx)
	require.NotEmpty(t, out.SendTx)
	require.Equal(t, []string{"/osmosis.poolmanager.v1beta1.MsgSwapExactAmountIn", "/ibc.applications.transfer.v1.MsgTransfer"}, fake.txs)

	_, again, err := toolBuyAeth(context.Background(), nil, in)
	require.NoError(t, err)
	require.True(t, again.Replayed)
	require.Equal(t, poolStatusArrived, again.Status)
	require.Len(t, fake.txs, 2, "a retry under the same key traded again")

	// The 2.5 USDC counts: another 5 would pass the 6 USDC a day.
	_, _, err = toolBuyAeth(context.Background(), nil, poolTradeInput{Amount: "5 USDC", MinOutput: "4910400", IdempotencyKey: "buy-2"})
	require.Equal(t, codeDailyLimit, err.(*agentError).Code, "%v", err)
	_, _, err = toolBuyAeth(context.Background(), nil, poolTradeInput{Amount: "5.5 USDC", MinOutput: "5401440", IdempotencyKey: "buy-3"})
	require.Equal(t, codePerTxLimit, err.(*agentError).Code, "%v", err)
	// Too costly is refused before anything is signed.
	_, _, err = toolBuyAeth(context.Background(), nil, poolTradeInput{Amount: "1 USDC", MinOutput: "982080", IdempotencyKey: "buy-4", MaxCostPercent: 0.5})
	require.Equal(t, codePoolCost, err.(*agentError).Code, "%v", err)
	// Another trade under a used key is a conflict.
	_, _, err = toolBuyAeth(context.Background(), nil, poolTradeInput{Amount: "1 USDC", IdempotencyKey: "buy-1"})
	require.Equal(t, codeIdempotencyConflict, err.(*agentError).Code, "%v", err)
	require.Len(t, fake.txs, 2)
}

func TestPool_BuyOffWithoutLimits(t *testing.T) {
	_, kr := setupPool(t)
	_, _, err := osmo.Create(kr, "osmo")
	require.NoError(t, err)
	osmoUSDCPerTx, osmoUSDCDaily = 0, 0
	_, _, err = toolBuyAeth(context.Background(), nil, poolTradeInput{Amount: "1 USDC", IdempotencyKey: "k"})
	require.Equal(t, codeAssetNotEnabled, err.(*agentError).Code)
}

// A sell whose AETH reached Osmosis is sold at a fresh quote, and held
// when the price has moved past its cost limit.
func TestPool_SellFromOsmosis(t *testing.T) {
	fake, kr := setupPool(t)
	addr, _, err := osmo.Create(kr, "osmo")
	require.NoError(t, err)
	fake.balances = fake.balances.Add(sdk.NewInt64Coin(fake.cfg.AETHDenom(), 100_000_000))
	c := newOsmoClient()

	held := &poolTrade{Kind: "sell", Status: poolStatusOnOsmosis, Amount: "100000000", MinOut: "98208000", Floor: "98208000", Slippage: 1, MaxCost: 0.5, OsmoAddr: addr, CreatedAt: time.Now()}
	advanceTrade(context.Background(), c, kr, "sell-held", held, time.Now().Add(10*time.Second))
	require.Equal(t, poolStatusHeld, held.Status)
	require.Contains(t, held.Error, "maxCostPercent")
	require.Empty(t, fake.txs)

	t2 := &poolTrade{Kind: "sell", Status: poolStatusOnOsmosis, Amount: "100000000", MinOut: "98208000", Floor: "98208000", Slippage: 1, MaxCost: 5, OsmoAddr: addr, CreatedAt: time.Now()}
	advanceTrade(context.Background(), c, kr, "sell-1", t2, time.Now().Add(10*time.Second))
	require.Equal(t, poolStatusSold, t2.Status, "%+v", t2)
	require.Equal(t, "99200000", t2.Got)
	require.Equal(t, math.NewInt(99_200_000+10_000_000), fake.balances.AmountOf(fake.cfg.USDC))
	got, err := loadTrade("sell-1")
	require.NoError(t, err)
	require.Equal(t, poolStatusSold, got.Status, "the steps are saved as they happen")
}

func TestPool_ParseAndConfigure(t *testing.T) {
	for in, want := range map[string]int64{"5 USDC": 5_000_000, "0.25 usdc": 250_000, "1250000uusdc": 1_250_000} {
		got, err := parseUSDC(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got.Int64(), in)
	}
	for _, bad := range []string{"5", "5 AETH", "-1 USDC", "0 USDC", "x uusdc"} {
		_, err := parseUSDC(bad)
		require.Error(t, err, bad)
	}
	origPool, origOn, origChain := usdcPool, usdcPoolOn, chainID
	t.Cleanup(func() {
		usdcPool, usdcPoolOn, chainID = origPool, origOn, origChain
		osmoUSDCPerTx, osmoUSDCDaily = 0, 0
	})
	chainID = "aether-1"
	require.NoError(t, configurePool("", "", "", ""))
	require.True(t, usdcPoolOn, "on by default on aether-1")
	require.NoError(t, configurePool("off", "", "", ""))
	require.False(t, usdcPoolOn)
	chainID = "aether-rc-dev"
	require.NoError(t, configurePool("", "", "", ""))
	require.False(t, usdcPoolOn, "off elsewhere unless named")
	require.NoError(t, configurePool("12", "http://a/, http://b", "2 USDC", "10 USDC"))
	require.True(t, usdcPoolOn)
	require.Equal(t, uint64(12), usdcPool.Pool)
	require.Equal(t, []string{"http://a", "http://b"}, usdcPool.REST)
	require.Equal(t, int64(2_000_000), osmoUSDCPerTx)
	require.Error(t, configurePool("", "", "2 USDC", ""))
	require.Error(t, configurePool("", "", "20 USDC", "10 USDC"))
	require.Error(t, configurePool("x", "", "", ""))
}
