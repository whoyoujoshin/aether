package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/whoyoujoshin/aether/osmo"
)

// These tests hold every trade tool to the minimum its caller was shown
// (swap_floor.go). In each, the caller asks for a quote, the quote
// source then answers lower (a pool someone moved, or a source that
// lies), and the caller trades on what it saw. Nothing may be signed
// with a minimum under the one it was shown.
//
// Their inputs are read from JSON, as a caller sends them, so the same
// file also compiles against an agentmcp whose tools don't know
// minOutput: there the field is ignored, the minimum is worked out again
// from the lower quote, and these tests fail.

// codeMinOutputRequired, spelled out so that this file needs nothing an
// older agentmcp lacks.
const minOutputRequiredCode = "MIN_OUTPUT_REQUIRED"

func fromJSON[T any](t *testing.T, s string) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal([]byte(s), &v))
	return v
}

// memoMin is the min_output a swap transfer's memo carries.
func memoMin(t *testing.T, m *transfertypes.MsgTransfer) int64 {
	t.Helper()
	var memo struct {
		Wasm struct {
			Msg struct {
				SwapAndReturn struct {
					MinOutput string `json:"min_output"`
				} `json:"swap_and_return"`
			} `json:"msg"`
		} `json:"wasm"`
	}
	require.NoError(t, json.Unmarshal([]byte(m.Memo), &memo))
	min, err := strconv.ParseInt(memo.Wasm.Msg.SwapAndReturn.MinOutput, 10, 64)
	require.NoError(t, err)
	return min
}

// requireNoneUnder fails if any swap transfer was signed with a
// min_output under shown.
func requireNoneUnder(t *testing.T, s *swapFake, shown int64) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.transfers {
		require.GreaterOrEqual(t, memoMin(t, m), shown,
			"a swap was signed with min_output %d, under the %d the caller was shown", memoMin(t, m), shown)
	}
}

// swap_aeth: the caller saw quote_swap's minOutput, and the quote source
// then answers lower.
func TestSwapAeth_SignsTheMinimumTheCallerWasShown(t *testing.T) {
	s, _ := setupSwap(t)
	ctx := context.Background()

	_, q, err := toolQuoteSwap(ctx, nil, quoteSwapInput{Amount: "1 AETH"})
	require.NoError(t, err)
	require.Equal(t, "390527", q.MinOutput.Uosmo)
	const shown = 390527

	// The quote source now answers 388,000, and the pool pays that.
	o := newFakeOsmosis(t)
	o.estimate = `{"token_out_amount":"388000"}`
	useOsmosis(t, o.URL)
	s.poolOut = 388000

	// Without minOutput there is nothing to hold the swap to: refused,
	// not signed at the lower quote less 1% (384,120).
	_, _, err = toolSwapAeth(ctx, nil, fromJSON[swapAethInput](t, `{"amount":"1 AETH","idempotencyKey":"floor-none","waitSeconds":5}`))
	requireNoneUnder(t, s, shown)
	requireCode(t, err, minOutputRequiredCode)
	require.Empty(t, s.transfers, "nothing is signed without a minimum")

	// With the minimum it was shown, the lower quote refuses the swap
	// before anything is signed.
	in := fromJSON[swapAethInput](t, `{"amount":"1 AETH","minOutput":"390527","idempotencyKey":"floor-1","waitSeconds":5}`)
	_, _, err = toolSwapAeth(ctx, nil, in)
	requireCode(t, err, codeSlippageExceeded)
	require.Contains(t, err.Error(), "388000")
	require.Empty(t, s.transfers, "a swap whose fresh quote is under the minimum was signed")
	require.Zero(t, spent(t), "nothing counted against the limits")

	// The quote comes back: the same call signs exactly that minimum.
	o.estimate = `{"token_out_amount":"400000"}`
	useOsmosis(t, o.URL)
	s.poolOut = 400000
	_, out, err := toolSwapAeth(ctx, nil, in)
	require.NoError(t, err)
	require.Equal(t, statusSwapped, out.Status, out.Message)
	require.Len(t, s.transfers, 1)
	require.EqualValues(t, shown, memoMin(t, s.transfers[0]), "the memo carries exactly the caller's minimum, not the better quote's")
	require.Equal(t, "390527", out.MinOutput.Uosmo)

	// The same key can't take a lower minimum afterwards.
	lower := in
	lower.MinOutput = "300000"
	_, _, err = toolSwapAeth(ctx, nil, lower)
	requireCode(t, err, codeIdempotencyConflict)
	require.Len(t, s.transfers, 1)
}

// swap_aeth with an approver: the request the owner sees names the
// caller's minimum, and what is signed after the approval is that.
func TestSwapAeth_ApprovalNamesTheCallersMinimum(t *testing.T) {
	s, _ := setupSwap(t)
	o := setupApprovals(t, 500_000)
	ctx := context.Background()
	in := fromJSON[swapAethInput](t, `{"amount":"1 AETH","minOutput":"390527","idempotencyKey":"floor-appr","waitSeconds":5}`)
	_, out, err := toolSwapAeth(ctx, nil, in)
	require.NoError(t, err)
	require.Equal(t, statusPendingApproval, out.Status)
	require.Empty(t, s.transfers)
	st, err := loadState()
	require.NoError(t, err)
	require.Equal(t, "swap for at least 0.390527 OSMO on Osmosis testnet", st.Approvals["floor-appr"].Memo)

	// The approval is for that minimum: the key takes no other.
	lower := in
	lower.MinOutput = "300000"
	_, _, err = toolSwapAeth(ctx, nil, lower)
	requireCode(t, err, codeIdempotencyConflict)

	o.decide(t, "approve", out.ApprovalID)

	// Approved, but the quote has dropped under it meanwhile: refused.
	low := newFakeOsmosis(t)
	low.estimate = `{"token_out_amount":"388000"}`
	useOsmosis(t, low.URL)
	_, _, err = toolSwapAeth(ctx, nil, in)
	requireCode(t, err, codeSlippageExceeded)
	require.Empty(t, s.transfers)

	// Back again: signed at exactly what the owner approved.
	good := newFakeOsmosis(t)
	useOsmosis(t, good.URL)
	_, out, err = toolSwapAeth(ctx, nil, in)
	require.NoError(t, err)
	require.Equal(t, statusSwapped, out.Status, out.Message)
	require.Len(t, s.transfers, 1)
	require.EqualValues(t, 390527, memoMin(t, s.transfers[0]))
}

// swap_from_test_wallet: the same rule.
func TestSwapFromTestWallet_SignsTheMinimumTheCallerWasShown(t *testing.T) {
	s, token, _ := setupSandboxSwap(t)
	ctx := context.Background()
	const shown = 390527 // quote_swap's minOutput for 1 AETH, as above

	o := newFakeOsmosis(t)
	o.estimate = `{"token_out_amount":"388000"}`
	useOsmosis(t, o.URL)
	s.poolOut = 388000

	_, _, err := toolSwapFromTestWallet(ctx, nil, fromJSON[swapFromTestWalletInput](t, `{"walletToken":"`+token+`","amount":"1 AETH","waitSeconds":5}`))
	requireNoneUnder(t, s, shown)
	requireCode(t, err, minOutputRequiredCode)
	require.Empty(t, s.transfers)

	in := fromJSON[swapFromTestWalletInput](t, `{"walletToken":"`+token+`","amount":"1 AETH","minOutput":"390527uosmo","waitSeconds":5}`)
	_, _, err = toolSwapFromTestWallet(ctx, nil, in)
	requireCode(t, err, codeSlippageExceeded)
	require.Empty(t, s.transfers)

	o.estimate = `{"token_out_amount":"400000"}`
	useOsmosis(t, o.URL)
	s.poolOut = 400000
	_, out, err := toolSwapFromTestWallet(ctx, nil, in)
	require.NoError(t, err)
	require.Equal(t, statusSwapped, out.Status, out.Message)
	require.Len(t, s.transfers, 1)
	require.EqualValues(t, shown, memoMin(t, s.transfers[0]))
}

// signedSwaps stands between the pool tools and poolFake and keeps the
// token_out_min_amount of every MsgSwapExactAmountIn they broadcast.
type signedSwaps struct {
	mu   sync.Mutex
	mins []int64
}

func (r *signedSwaps) all() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.mins...)
}

// watchPoolSwaps puts a recording proxy in front of fake.
func watchPoolSwaps(t *testing.T, fake *poolFake) *signedSwaps {
	t.Helper()
	rec := &signedSwaps{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cosmos/tx/v1beta1/txs" && r.Method == http.MethodPost {
			var req struct {
				TxBytes string `json:"tx_bytes"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &req)
			if b, err := base64.StdEncoding.DecodeString(req.TxBytes); err == nil {
				if min, ok := swapMinOf(b); ok {
					rec.mu.Lock()
					rec.mins = append(rec.mins, min)
					rec.mu.Unlock()
				}
			}
			r2 := r.Clone(r.Context())
			r2.Body = io.NopCloser(bytes.NewReader(raw))
			fake.ServeHTTP(w, r2)
			return
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	cfg := fake.cfg
	cfg.REST = []string{srv.URL}
	usdcPool = cfg // setupPool's cleanup puts both back
	newOsmoClient = func() *osmo.Client { return osmo.NewClient(cfg) }
	return rec
}

// swapMinOf reads token_out_min_amount (field 4) from a signed
// MsgSwapExactAmountIn, if the transaction is one.
func swapMinOf(tx []byte) (int64, bool) {
	var raw txtypes.TxRaw
	var body txtypes.TxBody
	if raw.Unmarshal(tx) != nil || body.Unmarshal(raw.BodyBytes) != nil || len(body.Messages) == 0 {
		return 0, false
	}
	if body.Messages[0].TypeUrl != "/osmosis.poolmanager.v1beta1.MsgSwapExactAmountIn" {
		return 0, false
	}
	b := body.Messages[0].Value
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return 0, false
		}
		b = b[n:]
		if num == 4 && typ == protowire.BytesType {
			s, n := protowire.ConsumeString(b)
			if n < 0 {
				return 0, false
			}
			v, err := strconv.ParseInt(s, 10, 64)
			return v, err == nil
		}
		n = protowire.ConsumeFieldValue(num, typ, b)
		if n < 0 {
			return 0, false
		}
		b = b[n:]
	}
	return 0, false
}

func requireNoSwapUnder(t *testing.T, rec *signedSwaps, shown int64) {
	t.Helper()
	for _, min := range rec.all() {
		require.GreaterOrEqual(t, min, shown,
			"a swap was signed with token_out_min_amount %d, under the %d the caller was shown", min, shown)
	}
}

// buy_aeth: the caller saw quote_aeth_usdc's minOutput, and Osmosis's
// estimate then drops.
func TestBuyAeth_SignsNoLessThanTheMinimumTheCallerWasShown(t *testing.T) {
	fake, kr := setupPool(t)
	_, _, err := osmo.Create(kr, "osmo")
	require.NoError(t, err)
	rec := watchPoolSwaps(t, fake)
	ctx := context.Background()

	_, q, err := toolQuoteAethUSDC(ctx, nil, quoteAethUSDCInput{Side: "buy", Amount: "2.5 USDC"})
	require.NoError(t, err)
	require.Equal(t, "2455200", q.MinOutput.Base) // 2.48 AETH less 1%
	const shown = 2455200

	// From here Osmosis estimates 1.5% under spot, not 0.8%: 2,462,500
	// uaeth, whose own minimum at 1% would be 2,437,875. A source that
	// answers 0.98 puts the estimate itself under what was shown.
	fake.mu.Lock()
	fake.worseAfter, fake.worseBps = fake.estimates, 980
	fake.mu.Unlock()

	_, _, err = toolBuyAeth(ctx, nil, fromJSON[poolTradeInput](t, `{"amount":"2.5 USDC","idempotencyKey":"buy-floor-none","waitSeconds":20}`))
	requireNoSwapUnder(t, rec, shown)
	requireCode(t, err, minOutputRequiredCode)
	require.Empty(t, rec.all(), "nothing is signed without a minimum")

	in := fromJSON[poolTradeInput](t, `{"amount":"2.5 USDC","minOutput":"2455200","idempotencyKey":"buy-floor-1","waitSeconds":20}`)
	_, _, err = toolBuyAeth(ctx, nil, in)
	requireNoSwapUnder(t, rec, shown)
	requireCode(t, err, codeSlippageExceeded)
	require.Empty(t, rec.all(), "a buy whose fresh quote is under the minimum was signed")
	tr, err := loadTrade("buy-floor-1")
	require.NoError(t, err)
	require.Nil(t, tr, "a refused trade is not recorded")

	// A smaller drop leaves the estimate over the minimum (2,462,500),
	// but its own minimum at 1% (2,437,875) under it: the swap is signed
	// at the caller's.
	fake.mu.Lock()
	fake.worseBps = 985
	fake.mu.Unlock()
	_, out, err := toolBuyAeth(ctx, nil, in)
	require.NoError(t, err)
	require.Equal(t, poolStatusArrived, out.Status, "%+v", out)
	require.Equal(t, []int64{shown}, rec.all(), "signed at the caller's minimum, not the lower quote's")

	// The same key can't take another minimum.
	lower := in
	_ = json.Unmarshal([]byte(`{"minOutput":"2000000"}`), &lower)
	_, _, err = toolBuyAeth(ctx, nil, lower)
	requireCode(t, err, codeIdempotencyConflict)
	require.Len(t, rec.all(), 1)
}

// swap: the caller saw the preview's minOutput.
func TestSwap_SignsNoLessThanTheMinimumThePreviewShowed(t *testing.T) {
	fake, _ := setupPoolSwap(t)
	rec := watchPoolSwaps(t, fake)
	ctx := context.Background()

	_, pre, err := toolSwap(ctx, nil, swapInput{From: "USDC", To: "AETH", Amount: "1 USDC", Preview: true})
	require.NoError(t, err)
	require.Equal(t, "982080", pre.MinOutput.Base)
	const shown = 982080

	fake.mu.Lock()
	fake.worseAfter, fake.worseBps = fake.estimates, 985 // 985,000 now: its 1% minimum is 975,150
	fake.mu.Unlock()

	_, _, err = toolSwap(ctx, nil, fromJSON[swapInput](t, `{"from":"USDC","to":"AETH","amount":"1 USDC","idempotencyKey":"swap-floor-none","waitSeconds":20}`))
	requireNoSwapUnder(t, rec, shown)
	requireCode(t, err, minOutputRequiredCode)
	require.Empty(t, rec.all())

	_, out, err := toolSwap(ctx, nil, fromJSON[swapInput](t, `{"from":"USDC","to":"AETH","amount":"1 USDC","minOutput":"982080","idempotencyKey":"swap-floor-1","waitSeconds":20}`))
	require.NoError(t, err)
	require.Equal(t, poolStatusArrived, out.Status, "%+v", out)
	require.Equal(t, []int64{shown}, rec.all())

	fake.mu.Lock()
	fake.worseBps = 970 // 970,000: under the minimum
	fake.mu.Unlock()
	_, _, err = toolSwap(ctx, nil, fromJSON[swapInput](t, `{"from":"USDC","to":"AETH","amount":"1 USDC","minOutput":"982080","idempotencyKey":"swap-floor-2","waitSeconds":20}`))
	requireCode(t, err, codeSlippageExceeded)
	require.Len(t, rec.all(), 1)
	require.Contains(t, pre.Message, "982080", "the preview says what to pass back")
}

// sell_aeth: a sell whose AETH reached Osmosis is never sold under the
// minimum it was approved with, however often it is called again.
func TestSellAeth_HeldSellNeverLowersItsMinimum(t *testing.T) {
	fake, kr := setupPool(t)
	addr, _, err := osmo.Create(kr, "osmo")
	require.NoError(t, err)
	rec := watchPoolSwaps(t, fake)
	fake.mu.Lock()
	fake.balances = fake.balances.Add(sdk.NewInt64Coin(fake.cfg.AETHDenom(), 100_000_000))
	fake.mu.Unlock()
	c := newOsmoClient()
	const shown = 98_208_000 // 100 AETH at 0.992, less 1%: what the owner approved

	trade := fromJSON[poolTrade](t, `{"kind":"sell","status":"`+poolStatusOnOsmosis+`","amount":"100000000","minOut":"98208000","floor":"98208000","slippage":1,"maxCost":5,"osmoAddr":"`+addr+`"}`)
	trade.CreatedAt = time.Now()

	// Osmosis now pays 0.97: 97 USDC, under the minimum.
	fake.mu.Lock()
	fake.worseAfter, fake.worseBps = 1, 970
	fake.estimates = 1
	fake.mu.Unlock()
	for i := 0; i < 2; i++ { // and again under the same key
		advanceTrade(context.Background(), c, kr, "sell-floor", &trade, time.Now().Add(5*time.Second))
		requireNoSwapUnder(t, rec, shown)
		require.Equal(t, poolStatusHeld, trade.Status, "%+v", trade)
		require.Contains(t, trade.Error, "under the minOutput you gave (98.208 USDC)")
		require.Equal(t, "98208000", trade.MinOut, "the recorded minimum was lowered")
		require.Empty(t, rec.all())
		trade.Status = poolStatusOnOsmosis // as a call again with the key retries a held sell
	}

	// The price comes back: sold, at no less than the minimum.
	fake.mu.Lock()
	fake.worseAfter = 0
	fake.mu.Unlock()
	advanceTrade(context.Background(), c, kr, "sell-floor", &trade, time.Now().Add(5*time.Second))
	require.Equal(t, poolStatusSold, trade.Status, "%+v", trade)
	require.Equal(t, []int64{shown}, rec.all())
}
