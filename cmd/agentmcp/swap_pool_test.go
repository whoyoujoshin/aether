package main

import (
	"context"
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/osmo"
)

func setupPoolSwap(t *testing.T) (*poolFake, string) {
	t.Helper()
	fake, kr := setupPool(t)
	addr, _, err := osmo.Create(kr, "osmo")
	require.NoError(t, err)
	swapMaxSlippageBps, swapMaxUSDC, swapMaxAETH = defaultSwapMaxSlippageBps, defaultSwapMaxUSDC, defaultSwapMaxAETH
	return fake, addr
}

func TestSwap_PreviewQuotesWithoutSigning(t *testing.T) {
	fake, _ := setupPoolSwap(t)
	_, out, err := toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "1 USDC", Preview: true})
	require.NoError(t, err)
	require.Equal(t, "preview", out.Status)
	require.True(t, out.Preview)
	require.Equal(t, "buy", out.Kind)
	require.NotNil(t, out.Quote)
	require.Equal(t, "0.992", out.Quote.Out.Amount)
	require.NotNil(t, out.MinOutput)
	require.Empty(t, fake.txs, "preview signed a trade")
}

func TestSwap_BuyUSDCForAETH(t *testing.T) {
	fake, _ := setupPoolSwap(t)
	// What the preview showed for 1 USDC: 0.992 AETH, 982,080 uaeth at 1%.
	in := swapInput{From: "usdc", To: "aeth", Amount: "1 USDC", MinOutput: "982080", IdempotencyKey: "swap-buy-1", WaitSeconds: 20}
	_, out, err := toolSwap(context.Background(), nil, in)
	require.NoError(t, err)
	require.Equal(t, poolStatusArrived, out.Status, "%+v", out)
	require.Equal(t, "buy", out.Kind)
	require.Equal(t, "USDC", out.From)
	require.Equal(t, "AETH", out.To)
	require.NotEmpty(t, out.SwapTx)
	require.Equal(t, []string{"/osmosis.poolmanager.v1beta1.MsgSwapExactAmountIn", "/ibc.applications.transfer.v1.MsgTransfer"}, fake.txs)

	_, again, err := toolSwap(context.Background(), nil, in)
	require.NoError(t, err)
	require.True(t, again.Replayed)
	require.Equal(t, poolStatusArrived, again.Status)
	require.Len(t, fake.txs, 2, "a retry under the same key swapped again")
}

func TestSwap_SizeCap(t *testing.T) {
	fake, _ := setupPoolSwap(t)
	_, _, err := toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "1.000001 USDC", IdempotencyKey: "big-buy"})
	requireCode(t, err, codeSwapSizeCap)
	_, _, err = toolSwap(context.Background(), nil, swapInput{From: "AETH", To: "USDC", Amount: "1.000001 AETH", IdempotencyKey: "big-sell"})
	requireCode(t, err, codeSwapSizeCap)
	_, _, err = toolBuyAeth(context.Background(), nil, poolTradeInput{Amount: "2 USDC", IdempotencyKey: "buy-over-cap"})
	requireCode(t, err, codeSwapSizeCap)
	require.Empty(t, fake.txs)

	swapMaxUSDC = 2_000_000
	_, preview, err := toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "2 USDC", Preview: true})
	require.NoError(t, err)
	require.Equal(t, "preview", preview.Status)
}

func TestSwap_SlippageLimit(t *testing.T) {
	setupPoolSwap(t)
	_, _, err := toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "1 USDC", MaxSlippageBps: 101, IdempotencyKey: "slip-high"})
	requireCode(t, err, codeSlippageAboveMax)
	_, _, err = toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "1 USDC", SlippagePercent: 1.01, IdempotencyKey: "slip-pct"})
	requireCode(t, err, codeSlippageAboveMax)
	_, _, err = toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "1 USDC", MaxSlippageBps: 50, SlippagePercent: 1, Preview: true})
	requireCode(t, err, codeInvalidArgument)
	_, _, err = toolBuyAeth(context.Background(), nil, poolTradeInput{Amount: "1 USDC", SlippagePercent: 2, IdempotencyKey: "buy-slip"})
	requireCode(t, err, codeSlippageAboveMax)

	_, preview, err := toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "1 USDC", MaxSlippageBps: 50, Preview: true})
	require.NoError(t, err)
	require.Equal(t, "987040", preview.MinOutput.Base, "0.5% under the 0.992 estimate")
}

func TestSwap_FreshQuoteRefusesAMovedPrice(t *testing.T) {
	fake, _ := setupPoolSwap(t)
	fake.worseAfter = 1
	fake.worseBps = 900
	_, out, err := toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "1 USDC", MinOutput: "982080", IdempotencyKey: "moved", WaitSeconds: 5})
	require.NoError(t, err)
	require.Equal(t, poolStatusFailed, out.Status, "%+v", out)
	require.Contains(t, out.Error, "fresh quote")
	require.Empty(t, fake.txs, "a moved price was signed")
}

func TestSwap_InvalidInputs(t *testing.T) {
	setupPoolSwap(t)
	cases := []swapInput{
		{From: "USDC", To: "USDC", Amount: "1 USDC", Preview: true},
		{From: "OSMO", To: "AETH", Amount: "1 USDC", Preview: true},
		{From: "", To: "AETH", Amount: "1 USDC", Preview: true},
		{From: "USDC", To: "AETH", Amount: "1 AETH", Preview: true},
		{From: "AETH", To: "USDC", Amount: "1 USDC", Preview: true},
		{From: "USDC", To: "AETH", Amount: "0 USDC", Preview: true},
		{From: "USDC", To: "AETH", Amount: "1", Preview: true},
		{From: "USDC", To: "AETH", Amount: "1 USDC", MaxSlippageBps: -1, Preview: true},
		{From: "USDC", To: "AETH", Amount: "1 USDC"}, // no key, not preview
	}
	for _, in := range cases {
		_, _, err := toolSwap(context.Background(), nil, in)
		require.Error(t, err, "%+v", in)
	}

	usdcPoolOn = false
	_, _, err := toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "1 USDC", Preview: true})
	requireCode(t, err, codeSwapNotConfigured)
}

func TestSwap_BuyOffWithoutUSDCLimits(t *testing.T) {
	setupPoolSwap(t)
	osmoUSDCPerTx, osmoUSDCDaily = 0, 0
	_, _, err := toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "1 USDC", IdempotencyKey: "off"})
	requireCode(t, err, codeAssetNotEnabled)
}

func TestSwap_RespectsPerTxAndDailyLimits(t *testing.T) {
	setupPoolSwap(t)
	osmoUSDCPerTx, osmoUSDCDaily = 500_000, 500_000
	_, _, err := toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "1 USDC", IdempotencyKey: "over-owner"})
	requireCode(t, err, codePerTxLimit)
}

func TestSwap_GrantModeRefused(t *testing.T) {
	setupPoolSwap(t)
	granter = "aether1notagrant"
	t.Cleanup(func() { granter = "" })
	_, _, err := toolSwap(context.Background(), nil, swapInput{From: "USDC", To: "AETH", Amount: "1 USDC", IdempotencyKey: "grant"})
	requireCode(t, err, codeInvalidArgument)
}

func TestSwap_ReadOnlyPublicServerOmitsSwap(t *testing.T) {
	public := listTools(t, newPublicServer())
	for _, tool := range public {
		require.NotEqual(t, "swap", tool.Name)
		require.NotEqual(t, "buy_aeth", tool.Name)
		require.NotEqual(t, "sell_aeth", tool.Name)
		require.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
	}
	require.NotContains(t, publicToolNames, "swap")
}

func TestSwap_ConfigureCaps(t *testing.T) {
	origSlip, origUSDC, origAETH := swapMaxSlippageBps, swapMaxUSDC, swapMaxAETH
	t.Cleanup(func() {
		swapMaxSlippageBps, swapMaxUSDC, swapMaxAETH = origSlip, origUSDC, origAETH
	})
	require.NoError(t, configureSwapCaps(100, "", ""))
	require.Equal(t, 100, swapMaxSlippageBps)
	require.Equal(t, int64(1_000_000), swapMaxUSDC)
	require.Equal(t, int64(1_000_000), swapMaxAETH)
	require.NoError(t, configureSwapCaps(50, "2 USDC", "3 AETH"))
	require.Equal(t, 50, swapMaxSlippageBps)
	require.Equal(t, int64(2_000_000), swapMaxUSDC)
	require.Equal(t, int64(3_000_000), swapMaxAETH)
	require.Error(t, configureSwapCaps(0, "", ""))
	require.Error(t, configureSwapCaps(5001, "", ""))
	require.Error(t, configureSwapCaps(100, "2 AETH", ""))
	require.Error(t, configureSwapCaps(100, "", "3 USDC"))
}

func TestSwap_SellHonoursAETHPerTxLimit(t *testing.T) {
	setupPoolSwap(t)
	perTxLimit = 500_000
	_, _, err := toolSwap(context.Background(), nil, swapInput{From: "AETH", To: "USDC", Amount: "1 AETH", IdempotencyKey: "sell-limit"})
	requireCode(t, err, codePerTxLimit)
}

func TestPoolFake_WorseQuoteAfter(t *testing.T) {
	fake, _ := setupPoolSwap(t)
	fake.worseAfter = 1
	fake.worseBps = 900
	c := newOsmoClient()
	first, err := c.Quote(context.Background(), sdk.NewCoin(fake.cfg.USDC, math.NewInt(1_000_000)), fake.cfg.AETHDenom())
	require.NoError(t, err)
	require.Equal(t, "992000", first.String())
	second, err := c.Quote(context.Background(), sdk.NewCoin(fake.cfg.USDC, math.NewInt(1_000_000)), fake.cfg.AETHDenom())
	require.NoError(t, err)
	require.Equal(t, "900000", second.String())
}
