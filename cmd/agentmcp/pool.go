package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdk "github.com/cosmos/cosmos-sdk/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/whoyoujoshin/aether/osmo"
	"github.com/whoyoujoshin/aether/wallet"
)

// AETH and USDC on Osmosis (docs/AGENT-POOL.md): pool 3737 pairs AETH
// with Injective-issued USDC. Aether holds no USDC (its inflow cap lists
// none), so the agent keeps an Osmosis account beside its Aether one, as
// Aether Pay does (package osmo): an ordinary secp256k1 key from its own
// 24 words, made by the owner with `agentmcp osmosis-account create` and
// never shown to the model.
//
//   quote_aeth_usdc   what a buy or sell would get, and what it costs
//   get_osmosis_account the account's address and balances
//   swap              one call: AETH <-> USDC, with a slippage limit and a size cap
//   buy_aeth          spend USDC there for AETH, and send the AETH home
//   sell_aeth         send AETH there and sell it for USDC (which stays there)
//
// A buy spends USDC on Osmosis, so it counts against its own limits
// (--osmosis-usdc-per-tx-limit, --osmosis-usdc-daily-limit; off until
// the owner sets them); a sell sends AETH from this agent, so it counts
// against send_aeth's. Each is a few transactions on two chains; every
// step is recorded under the idempotencyKey as it happens, so a retry
// with the same key follows the same trade and never trades twice.

const (
	poolStatusSwapping  = "swapping"
	poolStatusSending   = "sending"
	poolStatusInFlight  = "in_flight"
	poolStatusArrived   = "arrived"    // a buy's AETH reached Aether
	poolStatusOnOsmosis = "on_osmosis" // a sell's AETH reached the Osmosis account
	poolStatusSold      = "sold"
	poolStatusRefunded  = "refunded"
	poolStatusFailed    = "failed"
	poolStatusUncertain = "uncertain"
	poolStatusHeld      = "held" // a sell's AETH waits on Osmosis: the price moved past maxCostPercent

	sendKindPoolSell = "pool_sell"

	codeOsmosisAccountMissing = "OSMOSIS_ACCOUNT_MISSING"
	codePoolUnavailable       = "POOL_UNAVAILABLE"
	codePoolCost              = "POOL_COST_TOO_HIGH"

	poolDefaultMaxCost = 5.0

	poolTransferWindow = 30 * time.Minute

	// Conservative defaults for pool 3737, which is thin: 100 bps (1%)
	// max slippage, 1 USDC and 1 AETH per trade. The owner raises them
	// with --swap-max-slippage-bps, --swap-max-usdc and --swap-max-aeth.
	defaultSwapMaxSlippageBps = 100
	defaultSwapMaxUSDC        = 1_000_000
	defaultSwapMaxAETH        = 1_000_000
)

func init() { retryableCodes[codePoolUnavailable] = true }

var (
	// usdcPool is the Osmosis pool and channel; usdcPoolOn says whether
	// the tools are offered (aether-1 by default, --osmosis-usdc-pool off
	// turns them off).
	usdcPool   = osmo.Mainnet()
	usdcPoolOn bool
	// osmoUSDCPerTx and osmoUSDCDaily cap buy_aeth's USDC, in millionths;
	// 0 leaves buy_aeth off.
	osmoUSDCPerTx, osmoUSDCDaily int64
	// swapMaxSlippageBps is the most slippage a pool trade may ask for.
	// swapMaxUSDC and swapMaxAETH cap one trade's size, in millionths.
	swapMaxSlippageBps       = defaultSwapMaxSlippageBps
	swapMaxUSDC, swapMaxAETH = int64(defaultSwapMaxUSDC), int64(defaultSwapMaxAETH)
	// poolPollInterval is how often a trade's progress is read.
	poolPollInterval = 5 * time.Second
	// newOsmoClient and openOsmoKeyring are replaced in tests.
	newOsmoClient   = func() *osmo.Client { return osmo.NewClient(usdcPool) }
	openOsmoKeyring = defaultOsmoKeyring
)

func osmoKeyringDir() string { return filepath.Join(keyringDir, "osmosis") }

// defaultOsmoKeyring opens the Osmosis key as the agent's own keyring is
// opened: encrypted with the same passphrase file, or unencrypted where
// the agent's is.
func defaultOsmoKeyring() (keyring.Keyring, error) {
	if keyringBackend != keyring.BackendFile {
		return osmo.OpenTest(osmoKeyringDir())
	}
	f := os.Getenv(wallet.KeyringPassphraseFileEnv)
	if f == "" {
		return nil, fmt.Errorf("the Osmosis account is encrypted with the agent's passphrase: set %s", wallet.KeyringPassphraseFileEnv)
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return nil, err
	}
	return osmo.Open(osmoKeyringDir(), strings.TrimRight(string(b), "\r\n"))
}

// osmoAccount is the agent's Osmosis keyring and address.
func osmoAccount() (keyring.Keyring, string, error) {
	kr, err := openOsmoKeyring()
	if err != nil {
		return nil, "", err
	}
	addr, err := osmo.Address(kr, usdcPool.Prefix)
	if errors.Is(err, osmo.ErrNoKey) {
		return nil, "", newError(codeOsmosisAccountMissing, "this agent has no Osmosis account yet. Its owner makes one by running `agentmcp osmosis-account create` (the recovery phrase is shown to the owner there, never to you), then sends USDC (Injective-issued, USDC.inj) and a little OSMO for fees to its address")
	}
	return kr, addr, err
}

// --- amounts ---

// parseUSDC reads "5 USDC", "0.25 usdc" or "250000uusdc" as millionths.
func parseUSDC(s string) (math.Int, error) {
	t := strings.TrimSpace(s)
	if v, ok := strings.CutSuffix(t, "uusdc"); ok {
		n, ok := math.NewIntFromString(strings.TrimSpace(v))
		if !ok || !n.IsPositive() {
			return math.Int{}, newError(codeInvalidAmount, fmt.Sprintf("%q: a whole number of uusdc", s))
		}
		return n, nil
	}
	fields := strings.Fields(t)
	if len(fields) != 2 || !strings.EqualFold(fields[1], "USDC") {
		return math.Int{}, newError(codeInvalidAmount, fmt.Sprintf("%q: an amount of USDC WITH its unit, e.g. \"5 USDC\"", s))
	}
	n, err := wallet.ParseAmount(fields[0] + " AETH") // the same six decimals
	if err != nil || !n.IsPositive() {
		return math.Int{}, newError(codeInvalidAmount, fmt.Sprintf("%q: an amount of USDC WITH its unit, e.g. \"5 USDC\"", s))
	}
	return n, nil
}

func usdcDTO(n math.Int) amountDTO {
	return amountDTO{Asset: "USDC", Amount: formatMicro(n.BigInt()), Base: n.String(), Denom: usdcPool.USDC}
}

// --- quoting ---

type quoteAethUSDCInput struct {
	Side            string  `json:"side" jsonschema:"buy (spend USDC for AETH) or sell (spend AETH for USDC)"`
	Amount          string  `json:"amount" jsonschema:"what you'd spend, WITH its unit: \"5 USDC\" for a buy, \"100 AETH\" for a sell"`
	SlippagePercent float64 `json:"slippagePercent,omitempty" jsonschema:"how far below the quote a trade may fill, for minOutput (default 1, at most 50)"`
}

type poolDTO struct {
	ID      uint64    `json:"id"`
	AETH    amountDTO `json:"aeth"`
	USDC    amountDTO `json:"usdc"`
	SwapFee string    `json:"swapFee"`
}

type quoteAethUSDCOutput struct {
	Side           string    `json:"side"`
	In             amountDTO `json:"in"`
	Out            amountDTO `json:"out" jsonschema:"Osmosis's own estimate, after the pool's swap fee and Osmosis's taker fee"`
	MinOutput      amountDTO `json:"minOutput" jsonschema:"the estimate less slippagePercent: the least a trade on this quote fills at"`
	SpotPrice      string    `json:"spotPrice" jsonschema:"USDC per AETH in the pool before the trade"`
	EffectivePrice string    `json:"effectivePrice" jsonschema:"USDC per AETH this trade gets"`
	CostPercent    float64   `json:"costPercent" jsonschema:"what fees and price impact take together, in percent of the trade at the spot price"`
	Pool           poolDTO   `json:"pool"`
	Note           string    `json:"note"`
}

func poolOff() error {
	return newError(codeSwapNotConfigured, "the AETH/USDC pool tools are off on this server (they are on for aether-1; --osmosis-usdc-pool sets the pool)")
}

func toolQuoteAethUSDC(ctx context.Context, _ *mcp.CallToolRequest, in quoteAethUSDCInput) (*mcp.CallToolResult, quoteAethUSDCOutput, error) {
	out, err := quotePool(ctx, newOsmoClient(), in)
	return nil, out, err
}

func quotePool(ctx context.Context, c *osmo.Client, in quoteAethUSDCInput) (quoteAethUSDCOutput, error) {
	var out quoteAethUSDCOutput
	if !usdcPoolOn {
		return out, poolOff()
	}
	side := strings.ToLower(strings.TrimSpace(in.Side))
	if in.SlippagePercent < 0 || in.SlippagePercent > 50 {
		return out, newError(codeInvalidArgument, "slippagePercent is between 0 and 50")
	}
	slip := in.SlippagePercent
	if slip == 0 {
		slip = 1
	}
	var amount math.Int
	var err error
	switch side {
	case "buy":
		amount, err = parseUSDC(in.Amount)
	case "sell":
		amount, err = wallet.ParseAmount(in.Amount)
		if err == nil && !amount.IsPositive() {
			err = errors.New("must be more than zero")
		}
		if err != nil {
			err = newError(codeInvalidAmount, fmt.Sprintf("%q: an amount of AETH WITH its unit, e.g. \"100 AETH\": %v", in.Amount, err))
		}
	default:
		return out, newError(codeInvalidArgument, `side is "buy" or "sell"`)
	}
	if err != nil {
		return out, err
	}
	qctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pool, err := c.ReadPool(qctx)
	if err != nil {
		return out, newError(codePoolUnavailable, "Osmosis: "+err.Error())
	}
	inDenom, outDenom := usdcPool.USDC, usdcPool.AETHDenom()
	if side == "sell" {
		inDenom, outDenom = outDenom, inDenom
	}
	est, err := c.Quote(qctx, sdk.NewCoin(inDenom, amount), outDenom)
	if err != nil {
		return out, newError(codePoolUnavailable, "Osmosis: "+err.Error())
	}
	minOut := poolMinOut(est, slip)
	spot := new(big.Rat).SetFrac(pool.USDC.BigInt(), pool.AETH.BigInt())
	var eff *big.Rat
	if side == "buy" {
		eff = new(big.Rat).SetFrac(amount.BigInt(), est.BigInt())
		out.In, out.Out, out.MinOutput = usdcDTO(amount), newAmountDTO(est), newAmountDTO(minOut)
	} else {
		eff = new(big.Rat).SetFrac(est.BigInt(), amount.BigInt())
		out.In, out.Out, out.MinOutput = newAmountDTO(amount), usdcDTO(est), usdcDTO(minOut)
	}
	out.Side = side
	out.SpotPrice = spot.FloatString(6)
	out.EffectivePrice = eff.FloatString(6)
	out.CostPercent = poolCost(side, spot, eff)
	out.Pool = poolDTO{ID: usdcPool.Pool, AETH: newAmountDTO(pool.AETH), USDC: usdcDTO(pool.USDC), SwapFee: pool.SwapFee}
	out.Note = "Read-only: nothing moved. The pool is small and moves with every trade: quote just before you trade, and keep costPercent in mind."
	return out, nil
}

// poolMinOut is est less slip percent, rounded down.
func poolMinOut(est math.Int, slip float64) math.Int {
	keep := big.NewRat(int64((100-slip)*10000+0.5), 100*10000)
	n := new(big.Rat).Mul(new(big.Rat).SetInt(est.BigInt()), keep)
	return math.NewIntFromBigInt(new(big.Int).Quo(n.Num(), n.Denom()))
}

// poolCost is what a trade at eff loses against the spot price, in percent.
func poolCost(side string, spot, eff *big.Rat) float64 {
	if spot.Sign() == 0 {
		return 100
	}
	r, _ := new(big.Rat).Quo(eff, spot).Float64()
	if side == "buy" {
		return roundPct((r - 1) * 100)
	}
	return roundPct((1 - r) * 100)
}

func roundPct(f float64) float64 { return float64(int64(f*100+0.5)) / 100 }

// --- the account ---

type getOsmosisAccountOutput struct {
	Address  string    `json:"address" jsonschema:"this agent's osmo1... address: send it USDC (USDC.inj) to buy AETH, and a little OSMO for fees"`
	USDC     amountDTO `json:"usdc"`
	OSMO     amountDTO `json:"osmo"`
	AETH     amountDTO `json:"aeth" jsonschema:"AETH waiting on Osmosis: from a sell not yet sold, or a buy whose transfer home came back"`
	BuyLimit string    `json:"buyLimit" jsonschema:"what buy_aeth may spend: per trade and per rolling 24h, or off"`
	Note     string    `json:"note"`
}

func toolGetOsmosisAccount(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, getOsmosisAccountOutput, error) {
	var out getOsmosisAccountOutput
	if !usdcPoolOn {
		return nil, out, poolOff()
	}
	_, addr, err := osmoAccount()
	if err != nil {
		return nil, out, err
	}
	qctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	held, err := newOsmoClient().Balances(qctx, addr)
	if err != nil {
		return nil, out, newError(codePoolUnavailable, "Osmosis: "+err.Error())
	}
	out.Address = addr
	out.USDC = usdcDTO(held.AmountOf(usdcPool.USDC))
	o := held.AmountOf("uosmo")
	out.OSMO = amountDTO{Asset: "OSMO", Amount: formatMicro(o.BigInt()), Base: o.String(), Denom: "uosmo"}
	out.AETH = newAmountDTO(held.AmountOf(usdcPool.AETHDenom()))
	out.BuyLimit = "off: the owner hasn't set --osmosis-usdc-per-tx-limit and --osmosis-usdc-daily-limit"
	if osmoUSDCPerTx > 0 && osmoUSDCDaily > 0 {
		out.BuyLimit = fmt.Sprintf("%s USDC a trade, %s USDC per 24h", formatMicro(big.NewInt(osmoUSDCPerTx)), formatMicro(big.NewInt(osmoUSDCDaily)))
	}
	out.Note = "Fees on Osmosis are paid in OSMO, or in USDC when the account holds no OSMO."
	return nil, out, nil
}

// --- trades ---

// poolTrade is one buy or sell, as far as it has got.
type poolTrade struct {
	Kind      string    `json:"kind"` // buy or sell
	Status    string    `json:"status"`
	Amount    string    `json:"amount"`             // what's spent: millionths of USDC (buy) or uaeth (sell)
	MinOut    string    `json:"minOut,omitempty"`   // what the swap is signed with: never under Floor
	Floor     string    `json:"floor,omitempty"`    // the caller's minOutput (swap_floor.go); never changed once recorded
	Got       string    `json:"got,omitempty"`      // what the swap paid
	Slippage  float64   `json:"slippage"`           // percent
	MaxCost   float64   `json:"maxCost"`            // percent
	OsmoAddr  string    `json:"osmoAddr"`           // the Osmosis account
	Aether    string    `json:"aether"`             // this agent's Aether account
	Before    string    `json:"before,omitempty"`   // the Osmosis account's balance of what's swapped, before the swap
	SwapTx    string    `json:"swapTx,omitempty"`   // on Osmosis
	SendTx    string    `json:"sendTx,omitempty"`   // the transfer: on Osmosis (buy) or Aether (sell)
	Sequence  uint64    `json:"sequence,omitempty"` // its packet
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

type poolTradeInput struct {
	Amount          string  `json:"amount" jsonschema:"what to spend, WITH its unit: \"5 USDC\" for buy_aeth, \"100 AETH\" for sell_aeth"`
	MinOutput       string  `json:"minOutput,omitempty" jsonschema:"required for a new trade: the least to accept, in the output's smallest unit (uaeth for buy_aeth, millionths of a USDC for sell_aeth), as quote_aeth_usdc showed it to you (its minOutput.base). The swap is never signed under it, and nothing is signed if a fresh quote is already under it"`
	SlippagePercent float64 `json:"slippagePercent,omitempty" jsonschema:"how far below a fresh estimate the swap may fill (default 1, at most 50). It can only raise the signed minimum above minOutput, never lower it"`
	MaxCostPercent  float64 `json:"maxCostPercent,omitempty" jsonschema:"refuse if fees and price impact together would take more than this (default 5). The pool is small: a trade of a few USDC moves its price"`
	IdempotencyKey  string  `json:"idempotencyKey" jsonschema:"unique ID for this trade. Calling again with the same key never trades twice: it follows up the same trade. Use a new key only for a new trade"`
	WaitSeconds     int     `json:"waitSeconds,omitempty" jsonschema:"how long to follow it before answering (default 90, max 300); a trade takes a minute or two"`
}

type poolTradeOutput struct {
	Status     string               `json:"status" jsonschema:"buy: swapping, sending, in_flight (call again with the same idempotencyKey to keep following it), arrived (the AETH is on Aether), refunded (the transfer home came back: the AETH is in the Osmosis account, call again to send it again). sell: sending, in_flight, on_osmosis, held (the price moved past maxCostPercent: the AETH waits on Osmosis), sold (the USDC is in the Osmosis account), refunded (the AETH came back to this agent). Either: failed (see error; nothing more will happen), uncertain (see message), pending_approval"`
	Kind       string               `json:"kind"`
	Spent      amountDTO            `json:"spent"`
	MinOutput  *amountDTO           `json:"minOutput,omitempty"`
	Got        *amountDTO           `json:"got,omitempty" jsonschema:"what the swap paid"`
	Quote      *quoteAethUSDCOutput `json:"quote,omitempty" jsonschema:"the quote the trade was made on (first call only)"`
	SwapTx     string               `json:"swapTx,omitempty" jsonschema:"the swap, on Osmosis"`
	SendTx     string               `json:"sendTx,omitempty" jsonschema:"the transfer: on Osmosis for a buy, on Aether for a sell"`
	OsmoAddr   string               `json:"osmosisAccount"`
	Error      string               `json:"error,omitempty"`
	ApprovalID string               `json:"approvalId,omitempty"`
	Message    string               `json:"message,omitempty"`
	Replayed   bool                 `json:"replayed,omitempty"`
}

func toolBuyAeth(ctx context.Context, _ *mcp.CallToolRequest, in poolTradeInput) (*mcp.CallToolResult, poolTradeOutput, error) {
	out, err := poolTradeTool(ctx, "buy", in)
	return nil, out, err
}

func toolSellAeth(ctx context.Context, _ *mcp.CallToolRequest, in poolTradeInput) (*mcp.CallToolResult, poolTradeOutput, error) {
	out, err := poolTradeTool(ctx, "sell", in)
	return nil, out, err
}

func loadTrade(key string) (*poolTrade, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	st, err := loadState()
	if err != nil {
		return nil, err
	}
	t := st.PoolTrades[key]
	if t == nil {
		return nil, nil
	}
	cp := *t
	return &cp, nil
}

// saveTrade records what's been learned; release frees its spend from
// the budget (nothing left this agent for good).
func saveTrade(key string, t *poolTrade, release bool) {
	stateMu.Lock()
	defer stateMu.Unlock()
	st, err := loadState()
	if err != nil {
		return
	}
	cp := *t
	st.PoolTrades[key] = &cp
	if release {
		if !st.releaseSpend(poolSpendTag(key)) && t.SendTx != "" {
			st.releaseSpend(t.SendTx)
		}
	}
	_ = st.save()
}

func poolSpendTag(key string) string { return "pool:" + key }

func poolTradeTool(ctx context.Context, kind string, in poolTradeInput) (poolTradeOutput, error) {
	out := poolTradeOutput{Kind: kind}
	if !usdcPoolOn {
		return out, poolOff()
	}
	if granter != "" {
		return out, newError(codeInvalidArgument, "trading isn't available in grant mode: run without --granter, with this agent's own funds")
	}
	if in.IdempotencyKey == "" {
		return out, newError(codeInvalidArgument, "idempotencyKey is required")
	}
	if err := checkIdempotencyKey(in.IdempotencyKey); err != nil {
		return out, err
	}
	if in.SlippagePercent < 0 || in.SlippagePercent > 50 {
		return out, newError(codeInvalidArgument, "slippagePercent is between 0 and 50")
	}
	if in.MaxCostPercent < 0 || in.MaxCostPercent > 100 {
		return out, newError(codeInvalidArgument, "maxCostPercent is between 0 and 100")
	}
	slip, maxCost := in.SlippagePercent, in.MaxCostPercent
	if slip == 0 {
		slip = defaultTradeSlippagePercent()
	}
	if err := checkSlippageLimit(slip); err != nil {
		return out, err
	}
	if maxCost == 0 {
		maxCost = poolDefaultMaxCost
	}
	var amount math.Int
	var err error
	if kind == "buy" {
		amount, err = parseUSDC(in.Amount)
	} else {
		amount, err = wallet.ParseAmount(in.Amount)
		if err != nil || !amount.IsPositive() {
			err = newError(codeInvalidAmount, fmt.Sprintf("%q: an amount of AETH WITH its unit, e.g. \"100 AETH\"", in.Amount))
		}
	}
	if err != nil {
		return out, err
	}
	if err := checkSwapSizeCap(kind, amount); err != nil {
		return out, err
	}
	// The floor: what the caller was shown and asks for (swap_floor.go).
	floor, err := parseMinOutput(in.MinOutput, poolOutUnit(kind))
	if err != nil {
		return out, err
	}
	if kind == "buy" {
		out.Spent = usdcDTO(amount)
	} else {
		out.Spent = newAmountDTO(amount)
	}
	deadline := time.Now().Add(clampWait(in.WaitSeconds))
	kr, osmoAddr, err := osmoAccount()
	if err != nil {
		return out, err
	}
	out.OsmoAddr = osmoAddr
	c := newOsmoClient()

	t, err := loadTrade(in.IdempotencyKey)
	if err != nil {
		return out, err
	}
	if t != nil {
		if t.Kind != kind || t.Amount != amount.String() || (!floor.IsNil() && t.Floor != "" && t.Floor != floor.String()) {
			return out, newError(codeIdempotencyConflict, fmt.Sprintf("idempotencyKey %q was already used for another trade; use a new key for a new one", in.IdempotencyKey))
		}
		out.Replayed = true
		switch {
		case t.Status == poolStatusHeld && in.MaxCostPercent > 0:
			// A sell held on price may go on under a new maxCostPercent.
			t.MaxCost = maxCost
			saveTrade(in.IdempotencyKey, t, false)
		case t.Kind == "buy" && t.Status == poolStatusRefunded && t.Got != "":
			// The AETH came back to the Osmosis account: send it home again.
			t.Status, t.SendTx, t.Sequence, t.Error = poolStatusSending, "", 0, ""
			saveTrade(in.IdempotencyKey, t, false)
		}
	} else {
		t, err = startTrade(ctx, c, kind, in.IdempotencyKey, amount, floor, slip, maxCost, osmoAddr, &out)
		if err != nil || t == nil {
			return out, err
		}
	}
	advanceTrade(ctx, c, kr, in.IdempotencyKey, t, deadline)
	return tradeOutput(t, out), nil
}

// startTrade quotes, checks the cost and the limits, and records the
// trade (and for a sell, signs and sends the transfer). nil, nil: it
// waits for the owner's approval (out says so). floor is the caller's
// minOutput: the trade is recorded with it, a sell's approval names it,
// and a quote already under it starts nothing.
func startTrade(ctx context.Context, c *osmo.Client, kind, key string, amount, floor math.Int, slip, maxCost float64, osmoAddr string, out *poolTradeOutput) (*poolTrade, error) {
	if kind == "buy" {
		if osmoUSDCPerTx <= 0 || osmoUSDCDaily <= 0 {
			return nil, newError(codeAssetNotEnabled, "buy_aeth is off: its owner hasn't set --osmosis-usdc-per-tx-limit and --osmosis-usdc-daily-limit")
		}
		if amount.GT(math.NewInt(osmoUSDCPerTx)) {
			return nil, newError(codePerTxLimit, fmt.Sprintf("%s USDC exceeds the per-trade limit of %s USDC", formatMicro(amount.BigInt()), formatMicro(big.NewInt(osmoUSDCPerTx))))
		}
	} else if err := checkPoolSellLimits(amount); err != nil {
		return nil, err
	}
	if floor.IsNil() || !floor.IsPositive() {
		return nil, minOutputRequired(poolOutUnitText(kind), "quote_aeth_usdc (or swap's preview)")
	}
	side := quoteAethUSDCInput{Side: kind, Amount: out.Spent.Base + map[string]string{"buy": "uusdc", "sell": "uaeth"}[kind], SlippagePercent: slip}
	q, err := quotePool(ctx, c, side)
	if err != nil {
		return nil, err
	}
	out.Quote = &q
	if q.CostPercent > maxCost {
		return nil, newError(codePoolCost, fmt.Sprintf("fees and price impact would take %.2f%%, over maxCostPercent %.2f%%: trade less, or raise maxCostPercent if that's acceptable", q.CostPercent, maxCost))
	}
	if est, ok := math.NewIntFromString(q.Out.Base); !ok || est.LT(floor) {
		return nil, underFloor(q.Out.Base, floor.String(), poolOutUnitText(kind))
	}
	// Recorded and approved at the caller's floor. The swap itself may
	// be signed above it, never under (refreshSwapFloor).
	minOut := floor
	w, err := newWallet()
	if err != nil {
		return nil, err
	}
	me, err := getOrCreateAgentAccount(w)
	if err != nil {
		return nil, err
	}
	t := &poolTrade{Kind: kind, Amount: amount.String(), MinOut: minOut.String(), Floor: floor.String(), Slippage: slip, MaxCost: maxCost,
		OsmoAddr: osmoAddr, Aether: me.Address, CreatedAt: time.Now()}

	if kind == "buy" {
		bctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		held, err := c.Balances(bctx, osmoAddr)
		cancel()
		if err != nil {
			return nil, newError(codePoolUnavailable, "Osmosis: "+err.Error())
		}
		if held.AmountOf(usdcPool.USDC).LT(amount) {
			return nil, newError(codeInsufficientFunds, fmt.Sprintf("the Osmosis account %s holds %s USDC, less than %s", osmoAddr, formatMicro(held.AmountOf(usdcPool.USDC).BigInt()), formatMicro(amount.BigInt())))
		}
		t.Status, t.Before = poolStatusSwapping, held.AmountOf(usdcPool.USDC).String()
		stateMu.Lock()
		defer stateMu.Unlock()
		st, err := loadState()
		if err != nil {
			return nil, err
		}
		now := time.Now()
		if st.spentInWindow(now, usdcPool.USDC)+amount.Int64() > osmoUSDCDaily {
			return nil, newError(codeDailyLimit, fmt.Sprintf("%s USDC would take buy_aeth past its rolling 24h limit of %s USDC (%s already spent)",
				formatMicro(amount.BigInt()), formatMicro(big.NewInt(osmoUSDCDaily)), formatMicro(big.NewInt(st.spentInWindow(now, usdcPool.USDC)))))
		}
		st.Events = append(st.Events, spendEvent{Time: now, Amount: amount.Int64(), Denom: usdcPool.USDC, TxHash: poolSpendTag(key)})
		st.PoolTrades[key] = t
		return t, st.save()
	}

	// A sell: send the AETH to the Osmosis account over the channel.
	dial, err := dialChain()
	if err != nil {
		return nil, err
	}
	defer dial.close()
	stateMu.Lock()
	defer stateMu.Unlock()
	st, err := loadState()
	if err != nil {
		return nil, err
	}
	if err := checkLimits(st, wallet.AETH, amount); err != nil {
		return nil, err
	}
	gate := sendAethInput{To: osmoAddr, Amount: amount.String() + wallet.AETH.BaseUnit,
		Memo: fmt.Sprintf("sell for at least %s USDC on Osmosis", formatMicro(minOut.BigInt())), IdempotencyKey: key}
	if proceed, p, err := approvalGate(st, me.Address, gate, wallet.AETH, amount); !proceed {
		if err != nil {
			return nil, err
		}
		out.Status, out.ApprovalID, out.Message = statusPendingApproval, p.ApprovalID, "selling "+wallet.AETH.Format(amount)+" needs the owner's approval: "+p.Message
		return nil, nil
	}
	msg := &transfertypes.MsgTransfer{
		SourcePort: transfertypes.PortID, SourceChannel: usdcPool.AetherChannel,
		Token: sdk.NewCoin(baseDenom, amount), Sender: me.Address, Receiver: osmoAddr,
		TimeoutTimestamp: uint64(time.Now().Add(poolTransferWindow).UnixNano()),
	}
	rec, err := signAndRecord(st, dial, w, me.Address, key, msg, &sendRecord{Kind: sendKindPoolSell, To: osmoAddr, Amount: amount.String()}, true)
	if err != nil {
		return nil, err
	}
	consumeApproval(st, gate.IdempotencyKey)
	t.Status, t.SendTx = poolStatusSending, rec.TxHash
	st.PoolTrades[key] = t
	if err := st.save(); err != nil {
		return nil, err
	}
	return t, broadcastRecorded(st, dial, rec)
}

// checkPoolSellLimits is send_aeth's limits on a sell, checked before quoting.
func checkPoolSellLimits(amount math.Int) error {
	stateMu.Lock()
	defer stateMu.Unlock()
	st, err := loadState()
	if err != nil {
		return err
	}
	return checkLimits(st, wallet.AETH, amount)
}

// advanceTrade moves t on until it settles or deadline passes, saving
// each step.
func advanceTrade(ctx context.Context, c *osmo.Client, kr keyring.Keyring, key string, t *poolTrade, deadline time.Time) {
	ctx, cancel := context.WithDeadline(ctx, deadline.Add(-2*time.Second))
	defer cancel()
	save := func(release bool) { saveTrade(key, t, release) }
	for ctx.Err() == nil {
		before := t.Status
		switch t.Status {
		case poolStatusSwapping:
			poolSwap(ctx, c, kr, t, save)
		case poolStatusSending:
			if t.Kind == "buy" {
				poolSendHome(ctx, c, kr, t, save)
			} else {
				poolFollowAetherSend(ctx, t, save)
			}
		case poolStatusInFlight:
			if t.Kind == "buy" {
				poolFollowHome(ctx, c, t, save)
			} else {
				poolFollowAetherPacket(t, save)
			}
		case poolStatusOnOsmosis, poolStatusHeld:
			poolReadyToSell(ctx, c, t, save)
		default: // arrived, sold, refunded, failed, uncertain
			return
		}
		if t.Status == before {
			select {
			case <-ctx.Done():
			case <-time.After(poolPollInterval):
			}
		}
		if t.Status == poolStatusHeld || t.Status == poolStatusRefunded {
			return
		}
	}
}

// poolSwap makes (or follows up) the trade's swap on Osmosis.
func poolSwap(ctx context.Context, c *osmo.Client, kr keyring.Keyring, t *poolTrade, save func(bool)) {
	inDenom, outDenom := usdcPool.USDC, usdcPool.AETHDenom()
	if t.Kind == "sell" {
		inDenom, outDenom = outDenom, inDenom
	}
	if t.SwapTx != "" {
		r, err := c.Tx(ctx, t.SwapTx)
		if errors.Is(err, osmo.ErrNotFound) || err != nil {
			return // not in a block yet, or Osmosis didn't answer: ask again
		}
		poolSwapped(r, outDenom, t, save)
		return
	}
	amount, _ := math.NewIntFromString(t.Amount)
	minOut, _ := math.NewIntFromString(t.MinOut)
	held, err := c.Balances(ctx, t.OsmoAddr)
	if err != nil {
		return
	}
	if before, ok := math.NewIntFromString(t.Before); ok && t.Before != "" && held.AmountOf(inDenom).LT(before) {
		// It went down with no swap recorded: one may have gone out.
		t.Status, t.Error = poolStatusUncertain, fmt.Sprintf("the Osmosis account's %s went down from %s to %s with no swap recorded: check its history on an Osmosis explorer before trading again", inDenom, before, held.AmountOf(inDenom))
		save(false)
		return
	}
	if t.Before == "" {
		t.Before = held.AmountOf(inDenom).String()
		save(false)
	}
	if err := refreshSwapFloor(ctx, c, t); err != nil {
		msg := tradeErrorText(err)
		if t.Kind == "sell" {
			t.Status, t.Error = poolStatusHeld, msg
		} else {
			t.Status, t.Error = poolStatusFailed, msg
		}
		save(t.Kind == "buy")
		return
	}
	minOut, _ = math.NewIntFromString(t.MinOut)
	c.Broadcast = func(hash string) {
		t.SwapTx = hash
		save(false)
	}
	defer func() { c.Broadcast = nil }()
	var r osmo.TxResult
	if t.Kind == "buy" {
		r, _, err = c.Swap(ctx, kr, amount, minOut)
	} else {
		r, _, err = c.Sell(ctx, kr, amount, minOut)
	}
	if err != nil {
		if t.SwapTx == "" {
			// Never broadcast: refused before Osmosis took it.
			t.Status, t.Error = poolStatusFailed, "the swap wasn't sent: "+err.Error()
			if t.Kind == "sell" {
				t.Status = poolStatusHeld // the AETH waits on Osmosis
			}
			save(t.Kind == "buy")
		} else if r.Code != 0 {
			t.Status, t.Error = poolStatusFailed, "the swap failed on Osmosis (nothing was swapped): "+r.Log
			if t.Kind == "sell" {
				t.Status, t.SwapTx = poolStatusHeld, ""
			}
			save(t.Kind == "buy")
		}
		return // otherwise: broadcast, not in a block yet
	}
	poolSwapped(r, outDenom, t, save)
}

func poolSwapped(r osmo.TxResult, outDenom string, t *poolTrade, save func(bool)) {
	if r.Code != 0 {
		t.Status, t.Error = poolStatusFailed, fmt.Sprintf("the swap failed on Osmosis (nothing was swapped): %s", r.Log)
		if t.Kind == "sell" {
			t.Status, t.SwapTx = poolStatusHeld, ""
		}
		save(t.Kind == "buy")
		return
	}
	got, err := osmo.SwappedOut(r, outDenom)
	if err != nil {
		t.Status, t.Error = poolStatusUncertain, err.Error()
		save(false)
		return
	}
	t.Got = got.String()
	if t.Kind == "buy" {
		t.Status = poolStatusSending
	} else {
		t.Status = poolStatusSold
	}
	save(false)
}

// poolSendHome sends a buy's AETH home over the channel.
func poolSendHome(ctx context.Context, c *osmo.Client, kr keyring.Keyring, t *poolTrade, save func(bool)) {
	if t.SendTx != "" {
		r, err := c.Tx(ctx, t.SendTx)
		if err != nil {
			return
		}
		if r.Code != 0 {
			t.Status, t.SendTx, t.Error = poolStatusRefunded, "", "the transfer home failed on Osmosis: "+r.Log+" (the AETH is in the Osmosis account: call again with the same idempotencyKey to send it again)"
			save(false)
			return
		}
		if seq, err := osmo.PacketSequence(r); err == nil {
			t.Status, t.Sequence = poolStatusInFlight, seq
			save(false)
		}
		return
	}
	got, _ := math.NewIntFromString(t.Got)
	c.Broadcast = func(hash string) {
		t.SendTx = hash
		save(false)
	}
	defer func() { c.Broadcast = nil }()
	r, seq, err := c.SendHome(ctx, kr, got, t.Aether)
	if err != nil {
		if t.SendTx == "" || r.Code != 0 {
			t.Status, t.SendTx, t.Error = poolStatusRefunded, "", "bought, but the transfer home wasn't made: "+err.Error()+" (the AETH is in the Osmosis account: call again with the same idempotencyKey to send it again)"
			save(false)
		}
		return
	}
	t.Status, t.Sequence = poolStatusInFlight, seq
	save(false)
}

// poolFollowHome follows a buy's packet to Aether.
func poolFollowHome(ctx context.Context, c *osmo.Client, t *poolTrade, save func(bool)) {
	pending, err := c.PacketPending(ctx, t.Sequence)
	if err != nil || pending {
		return
	}
	// Settled: it arrived, or it timed out and came back to Osmosis.
	held, err := c.Balances(ctx, t.OsmoAddr)
	got, _ := math.NewIntFromString(t.Got)
	if err != nil {
		return
	}
	if held.AmountOf(usdcPool.AETHDenom()).GTE(got) {
		t.Status, t.Error = poolStatusRefunded, "the transfer home didn't reach Aether: the AETH is back in the Osmosis account (call again with the same idempotencyKey to send it again)"
	} else {
		t.Status, t.Error = poolStatusArrived, ""
	}
	save(false)
}

// poolFollowAetherSend waits for a sell's transfer to land on Aether.
func poolFollowAetherSend(ctx context.Context, t *poolTrade, save func(bool)) {
	c, err := dialChain()
	if err != nil {
		return
	}
	defer c.close()
	tx, err := awaitTransaction(ctx, c, t.SendTx, time.Now().Add(poolPollInterval))
	if err != nil || tx.Status == statusPending {
		return
	}
	if tx.Status == statusFailed {
		t.Status, t.Error = poolStatusFailed, "the transfer failed on Aether: "+tx.RawLog
		save(true)
		return
	}
	sc, ok := c.(swapChain)
	if !ok {
		return
	}
	seq, err := sc.sentPacketSequence(t.SendTx, usdcPool.AetherChannel)
	if err != nil {
		return
	}
	t.Status, t.Sequence = poolStatusInFlight, seq
	save(false)
}

// poolFollowAetherPacket follows a sell's packet to Osmosis.
func poolFollowAetherPacket(t *poolTrade, save func(bool)) {
	c, err := dialChain()
	if err != nil {
		return
	}
	defer c.close()
	sc, ok := c.(swapChain)
	if !ok {
		return
	}
	o, err := sc.sentPacketOutcome(usdcPool.AetherChannel, t.Sequence)
	if err != nil {
		return
	}
	switch o.Status {
	case wallet.PacketFailed, wallet.PacketTimedOut:
		t.Status, t.Error = poolStatusRefunded, "the transfer didn't reach Osmosis, so nothing was sold: the AETH came back to this agent"
		save(true)
	case wallet.PacketAcked, wallet.PacketSettled:
		t.Status = poolStatusOnOsmosis
		save(false)
	}
}

// poolReadyToSell sells AETH that reached the Osmosis account, at a fresh
// quote within the trade's cost, and never for less than the trade's
// floor: while Osmosis pays less than that, the AETH waits (held).
func poolReadyToSell(ctx context.Context, c *osmo.Client, t *poolTrade, save func(bool)) {
	amount, _ := math.NewIntFromString(t.Amount)
	held, err := c.Balances(ctx, t.OsmoAddr)
	if err != nil || held.AmountOf(usdcPool.AETHDenom()).LT(amount) {
		return // not shown there yet
	}
	q, err := quotePool(ctx, c, quoteAethUSDCInput{Side: "sell", Amount: t.Amount + "uaeth", SlippagePercent: t.Slippage})
	if err != nil {
		return
	}
	if q.CostPercent > t.MaxCost {
		t.Status, t.Error = poolStatusHeld, fmt.Sprintf("the AETH is on Osmosis, but selling now would cost %.2f%%, over maxCostPercent %.2f%%: call again later with the same idempotencyKey, or with a higher maxCostPercent", q.CostPercent, t.MaxCost)
		save(false)
		return
	}
	floor := tradeFloor(t)
	if !floor.IsPositive() {
		t.Status, t.Error = poolStatusHeld, "the AETH is on Osmosis, but this trade has no minOutput recorded, so nothing was signed: it waits there"
		save(false)
		return
	}
	if est, ok := math.NewIntFromString(q.Out.Base); !ok || est.LT(floor) {
		t.Status, t.Error = poolStatusHeld, fmt.Sprintf("the AETH is on Osmosis, but selling now would pay %s USDC, under the minOutput you gave (%s USDC): it waits there, and nothing was signed. Call again later with the same idempotencyKey; it sells once the pool pays that much again",
			q.Out.Amount, formatMicro(floor.BigInt()))
		save(false)
		return
	}
	minOut := floor
	if freshMin, ok := math.NewIntFromString(q.MinOutput.Base); ok && freshMin.GT(minOut) {
		minOut = freshMin
	}
	t.MinOut, t.Status, t.Error, t.Before = minOut.String(), poolStatusSwapping, "", held.AmountOf(usdcPool.AETHDenom()).String()
	save(false)
}

// refreshSwapFloor takes a fresh quote immediately before signing and
// refuses if that quote's output is below the trade's minOutput, or if
// fees and impact now exceed maxCostPercent. A better fresh minOutput
// raises what the swap is signed with; nothing here lowers it, and it is
// never under the floor the caller gave (tradeFloor), whatever the
// record's minOut says.
func refreshSwapFloor(ctx context.Context, c *osmo.Client, t *poolTrade) error {
	unit := "uusdc"
	if t.Kind == "sell" {
		unit = "uaeth"
	}
	q, err := quotePool(ctx, c, quoteAethUSDCInput{Side: t.Kind, Amount: t.Amount + unit, SlippagePercent: t.Slippage})
	if err != nil {
		return err
	}
	freshOut, ok := math.NewIntFromString(q.Out.Base)
	if !ok {
		return newError(codePoolUnavailable, "Osmosis: the fresh quote had no output")
	}
	minOut, ok := math.NewIntFromString(t.MinOut)
	if !ok || minOut.IsNil() || t.MinOut == "" {
		minOut = math.ZeroInt()
	}
	if floor := tradeFloor(t); floor.GT(minOut) {
		minOut = floor
	}
	if !minOut.IsPositive() {
		return newError(codeMinOutputRequired, "this trade has no minOutput recorded, so nothing was signed: start a new trade with one")
	}
	t.MinOut = minOut.String()
	if freshOut.LT(minOut) {
		return newError(codeSlippageExceeded, fmt.Sprintf("a fresh quote would pay %s, below minOutput %s: the price moved past the slippage limit, so nothing was signed", q.Out.Amount, t.MinOut))
	}
	if q.CostPercent > t.MaxCost {
		return newError(codePoolCost, fmt.Sprintf("a fresh quote's fees and price impact would take %.2f%%, over maxCostPercent %.2f%%: nothing was signed", q.CostPercent, t.MaxCost))
	}
	if freshMin, ok := math.NewIntFromString(q.MinOutput.Base); ok && freshMin.GT(minOut) {
		t.MinOut = freshMin.String()
	}
	return nil
}

// poolOutUnit is the smallest unit of what a pool trade receives, as a
// minOutput may name it after its number: a buy receives AETH, a sell
// USDC. poolOutUnitText says it for a message.
func poolOutUnit(kind string) string {
	if kind == "buy" {
		return "uaeth"
	}
	return "uusdc"
}

func poolOutUnitText(kind string) string {
	if kind == "buy" {
		return "uaeth"
	}
	return "millionths of a USDC"
}

func tradeErrorText(err error) string {
	var ae *agentError
	if errors.As(err, &ae) {
		return ae.Message
	}
	return err.Error()
}

func defaultTradeSlippagePercent() float64 {
	bps := defaultSwapMaxSlippageBps
	if swapMaxSlippageBps < bps {
		bps = swapMaxSlippageBps
	}
	return float64(bps) / 100
}

func slippageBps(percent float64) int {
	return int(percent*100 + 0.5)
}

func checkSlippageLimit(percent float64) error {
	if slippageBps(percent) > swapMaxSlippageBps {
		return newError(codeSlippageAboveMax, fmt.Sprintf("slippage %.2f%% is over this server's max of %d bps (%.2f%%); lower slippagePercent, or the owner raises --swap-max-slippage-bps",
			percent, swapMaxSlippageBps, float64(swapMaxSlippageBps)/100))
	}
	return nil
}

func checkSwapSizeCap(kind string, amount math.Int) error {
	cap, unit, flag := int64(swapMaxAETH), "AETH", "--swap-max-aeth"
	if kind == "buy" {
		cap, unit, flag = swapMaxUSDC, "USDC", "--swap-max-usdc"
	}
	if amount.GT(math.NewInt(cap)) {
		return newError(codeSwapSizeCap, fmt.Sprintf("%s %s exceeds the swap size cap of %s %s (the owner raises %s)",
			formatMicro(amount.BigInt()), unit, formatMicro(big.NewInt(cap)), unit, flag))
	}
	return nil
}

// configureSwapCaps sets the pool trade size and slippage caps from flags.
// Empty size flags keep the conservative defaults.
func configureSwapCaps(maxSlippageBps int, maxUSDC, maxAETH string) error {
	if maxSlippageBps <= 0 || maxSlippageBps > 5000 {
		return fmt.Errorf("--swap-max-slippage-bps: 1 to 5000, not %d", maxSlippageBps)
	}
	swapMaxSlippageBps = maxSlippageBps
	if strings.TrimSpace(maxUSDC) != "" {
		n, err := parseUSDC(maxUSDC)
		if err != nil {
			return fmt.Errorf("--swap-max-usdc: %v", err)
		}
		swapMaxUSDC = n.Int64()
	} else {
		swapMaxUSDC = defaultSwapMaxUSDC
	}
	if strings.TrimSpace(maxAETH) != "" {
		n, err := wallet.ParseAmount(maxAETH)
		if err != nil || !n.IsPositive() {
			return fmt.Errorf("--swap-max-aeth: an amount of AETH WITH its unit, e.g. \"1 AETH\"")
		}
		swapMaxAETH = n.Int64()
	} else {
		swapMaxAETH = defaultSwapMaxAETH
	}
	return nil
}

func tradeOutput(t *poolTrade, out poolTradeOutput) poolTradeOutput {
	out.Status, out.SwapTx, out.SendTx, out.Error = t.Status, t.SwapTx, t.SendTx, t.Error
	min, _ := math.NewIntFromString(t.MinOut)
	got, _ := math.NewIntFromString(t.Got)
	if t.Kind == "buy" {
		if t.MinOut != "" {
			m := newAmountDTO(min)
			out.MinOutput = &m
		}
		if t.Got != "" {
			g := newAmountDTO(got)
			out.Got = &g
		}
	} else {
		if t.MinOut != "" {
			m := usdcDTO(min)
			out.MinOutput = &m
		}
		if t.Got != "" {
			g := usdcDTO(got)
			out.Got = &g
		}
	}
	switch t.Status {
	case poolStatusSwapping, poolStatusSending, poolStatusInFlight, poolStatusOnOsmosis:
		out.Message = "under way: call again with the same arguments and idempotencyKey to keep following it (it won't trade twice)"
	case poolStatusArrived:
		out.Message = "done: the AETH is in this agent's Aether account"
	case poolStatusSold:
		out.Message = "done: the USDC is in this agent's Osmosis account (get_osmosis_account)"
	}
	return out
}

// configurePool sets the AETH/USDC pool tools from their flags.
func configurePool(pool, rest, perTx, daily string) error {
	switch strings.TrimSpace(pool) {
	case "":
		usdcPoolOn = onMainnet()
	case "off":
		usdcPoolOn = false
	default:
		id, err := strconv.ParseUint(pool, 10, 64)
		if err != nil || id == 0 {
			return fmt.Errorf("--osmosis-usdc-pool: a pool number or \"off\", not %q", pool)
		}
		usdcPool.Pool, usdcPoolOn = id, true
	}
	if rest != "" {
		usdcPool.REST = nil
		for _, u := range strings.Split(rest, ",") {
			if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
				usdcPool.REST = append(usdcPool.REST, u)
			}
		}
	}
	if (perTx == "") != (daily == "") {
		return errors.New("--osmosis-usdc-per-tx-limit and --osmosis-usdc-daily-limit go together")
	}
	if perTx != "" {
		p, err := parseUSDC(perTx)
		if err != nil {
			return fmt.Errorf("--osmosis-usdc-per-tx-limit: %v", err)
		}
		d, err := parseUSDC(daily)
		if err != nil {
			return fmt.Errorf("--osmosis-usdc-daily-limit: %v", err)
		}
		if p.GT(d) {
			return errors.New("--osmosis-usdc-per-tx-limit is over --osmosis-usdc-daily-limit")
		}
		osmoUSDCPerTx, osmoUSDCDaily = p.Int64(), d.Int64()
	}
	return nil
}

// runOsmosisAccountCommand is `agentmcp osmosis-account create|show`: the
// owner makes the agent's Osmosis account on the machine the server runs
// on, and only the owner sees its recovery phrase.
func runOsmosisAccountCommand(args []string) error {
	if len(args) == 0 || (args[0] != "create" && args[0] != "show") {
		return errors.New("usage: agentmcp osmosis-account create|show [--keyring-dir DIR] [--keyring-backend file|test]")
	}
	fs := flag.NewFlagSet("osmosis-account", flag.ExitOnError)
	fs.StringVar(&keyringDir, "keyring-dir", defaultKeyringDir(), "the agent's keyring directory (the Osmosis key goes in its osmosis folder)")
	fs.StringVar(&keyringBackend, "keyring-backend", "file", `"file" (encrypted with the passphrase in $`+wallet.KeyringPassphraseFileEnv+`, as the agent's own key) or "test" (unencrypted)`)
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	kr, err := openOsmoKeyring()
	if err != nil {
		return err
	}
	addr, err := osmo.Address(kr, usdcPool.Prefix)
	if args[0] == "show" || err == nil {
		if err != nil {
			return err
		}
		fmt.Printf("The agent's Osmosis account: %s\n", addr)
		if args[0] == "create" {
			fmt.Println("It already exists; nothing was made.")
		}
		return nil
	}
	if !errors.Is(err, osmo.ErrNoKey) {
		return err
	}
	addr, mnemonic, err := osmo.Create(kr, usdcPool.Prefix)
	if err != nil {
		return err
	}
	fmt.Printf("The agent's Osmosis account: %s\n\n", addr)
	fmt.Printf("Back up this recovery phrase now -- it's shown only once, and anyone with it controls the account (Keplr and Leap open it too):\n\n    %s\n\n", mnemonic)
	fmt.Println("Send it USDC (Injective-issued, USDC.inj, on Osmosis) and a little OSMO for fees. buy_aeth stays off until the server runs with --osmosis-usdc-per-tx-limit and --osmosis-usdc-daily-limit.")
	return nil
}
