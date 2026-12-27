package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/whoyoujoshin/aether/wallet"
)

// swap: one call that turns AETH into USDC, or USDC into AETH, in pool
// 3737. It quotes first, refuses over the size cap or the slippage
// limit, then runs the same buy or sell path as buy_aeth / sell_aeth
// (idempotency, spending caps, approval). preview returns the quote
// and the checks without signing; its minOutput is what the caller then
// passes back as the trade's floor (swap_floor.go).

type swapInput struct {
	From            string  `json:"from" jsonschema:"what to spend: USDC or AETH"`
	To              string  `json:"to" jsonschema:"what to receive: AETH when spending USDC, USDC when spending AETH"`
	Amount          string  `json:"amount" jsonschema:"what to spend, WITH its unit: \"1 USDC\" or \"1 AETH\""`
	MinOutput       string  `json:"minOutput,omitempty" jsonschema:"required unless preview is true: the least to accept, in the output's smallest unit (uaeth when buying AETH, millionths of a USDC when selling), as this tool's preview or quote_aeth_usdc showed it to you (minOutput.base). The swap is never signed under it, and nothing is signed if a fresh quote is already under it"`
	MaxSlippageBps  int     `json:"maxSlippageBps,omitempty" jsonschema:"most the fill may slip below a fresh quote, in basis points (default and max: this server's --swap-max-slippage-bps, 100 unless the owner raised it). In a preview it sets the minOutput shown; in a trade it can only raise the signed minimum above minOutput, never lower it"`
	SlippagePercent float64 `json:"slippagePercent,omitempty" jsonschema:"same limit as a percent (1 = 100 bps); don't give both this and maxSlippageBps with different values"`
	MaxCostPercent  float64 `json:"maxCostPercent,omitempty" jsonschema:"refuse if fees and price impact together would take more than this (default 5). The pool is small: a trade of a few USDC moves its price"`
	Preview         bool    `json:"preview,omitempty" jsonschema:"quote and check the caps without signing or broadcasting"`
	IdempotencyKey  string  `json:"idempotencyKey,omitempty" jsonschema:"unique ID for this swap. Required unless preview is true. Calling again with the same key never swaps twice: it follows the same trade"`
	WaitSeconds     int     `json:"waitSeconds,omitempty" jsonschema:"how long to follow it before answering (default 90, max 300); a swap takes a minute or two"`
}

type swapOutput struct {
	Status     string               `json:"status" jsonschema:"preview (nothing signed), or the trade's status: swapping, sending, in_flight, arrived, sold, held, refunded, failed, uncertain, pending_approval"`
	Kind       string               `json:"kind" jsonschema:"buy (USDC to AETH) or sell (AETH to USDC)"`
	From       string               `json:"from"`
	To         string               `json:"to"`
	Spent      amountDTO            `json:"spent"`
	MinOutput  *amountDTO           `json:"minOutput,omitempty"`
	Got        *amountDTO           `json:"got,omitempty"`
	Quote      *quoteAethUSDCOutput `json:"quote,omitempty"`
	SwapTx     string               `json:"swapTx,omitempty"`
	SendTx     string               `json:"sendTx,omitempty"`
	OsmoAddr   string               `json:"osmosisAccount,omitempty"`
	Error      string               `json:"error,omitempty"`
	ApprovalID string               `json:"approvalId,omitempty"`
	Message    string               `json:"message,omitempty"`
	Replayed   bool                 `json:"replayed,omitempty"`
	Preview    bool                 `json:"preview,omitempty"`
}

func toolSwap(ctx context.Context, _ *mcp.CallToolRequest, in swapInput) (*mcp.CallToolResult, swapOutput, error) {
	out, err := swapTool(ctx, in)
	return nil, out, err
}

func swapTool(ctx context.Context, in swapInput) (swapOutput, error) {
	var out swapOutput
	if !usdcPoolOn {
		return out, poolOff()
	}
	kind, from, to, err := swapSide(in.From, in.To)
	if err != nil {
		return out, err
	}
	out.Kind, out.From, out.To = kind, from, to
	slip, err := swapSlippagePercent(in.MaxSlippageBps, in.SlippagePercent)
	if err != nil {
		return out, err
	}
	if in.Preview {
		return previewSwap(ctx, kind, in, slip)
	}
	if in.IdempotencyKey == "" {
		return out, newError(codeInvalidArgument, "idempotencyKey is required")
	}
	if err := checkIdempotencyKey(in.IdempotencyKey); err != nil {
		return out, err
	}
	trade, err := poolTradeTool(ctx, kind, poolTradeInput{
		Amount:          in.Amount,
		MinOutput:       in.MinOutput,
		SlippagePercent: slip,
		MaxCostPercent:  in.MaxCostPercent,
		IdempotencyKey:  in.IdempotencyKey,
		WaitSeconds:     in.WaitSeconds,
	})
	return swapFromTrade(out, trade), err
}

func previewSwap(ctx context.Context, kind string, in swapInput, slip float64) (swapOutput, error) {
	out := swapOutput{Kind: kind, Preview: true, Status: "preview"}
	if kind == "buy" {
		out.From, out.To = "USDC", "AETH"
	} else {
		out.From, out.To = "AETH", "USDC"
	}
	if in.MaxCostPercent < 0 || in.MaxCostPercent > 100 {
		return out, newError(codeInvalidArgument, "maxCostPercent is between 0 and 100")
	}
	maxCost := in.MaxCostPercent
	if maxCost == 0 {
		maxCost = poolDefaultMaxCost
	}
	var amountErr error
	if kind == "buy" {
		amt, err := parseUSDC(in.Amount)
		amountErr = err
		if err == nil {
			if err := checkSwapSizeCap(kind, amt); err != nil {
				return out, err
			}
			out.Spent = usdcDTO(amt)
		}
	} else {
		amt, err := wallet.ParseAmount(in.Amount)
		if err != nil || !amt.IsPositive() {
			amountErr = newError(codeInvalidAmount, fmt.Sprintf("%q: an amount of AETH WITH its unit, e.g. \"1 AETH\"", in.Amount))
		} else if err := checkSwapSizeCap(kind, amt); err != nil {
			return out, err
		} else {
			out.Spent = newAmountDTO(amt)
		}
	}
	if amountErr != nil {
		return out, amountErr
	}
	q, err := quotePool(ctx, newOsmoClient(), quoteAethUSDCInput{Side: kind, Amount: in.Amount, SlippagePercent: slip})
	if err != nil {
		return out, err
	}
	out.Quote = &q
	min := q.MinOutput
	out.MinOutput = &min
	if q.CostPercent > maxCost {
		return out, newError(codePoolCost, fmt.Sprintf("fees and price impact would take %.2f%%, over maxCostPercent %.2f%%: trade less, or raise maxCostPercent if that's acceptable", q.CostPercent, maxCost))
	}
	out.Message = "preview: nothing was signed. To swap, call again with preview false, an idempotencyKey, and minOutput set to this preview's minOutput.base (" + min.Base + "): the swap is never signed under the minOutput you give."
	return out, nil
}

func swapSide(from, to string) (kind, fromNorm, toNorm string, err error) {
	fromNorm = strings.ToUpper(strings.TrimSpace(from))
	toNorm = strings.ToUpper(strings.TrimSpace(to))
	switch {
	case fromNorm == "USDC" && toNorm == "AETH":
		return "buy", fromNorm, toNorm, nil
	case fromNorm == "AETH" && toNorm == "USDC":
		return "sell", fromNorm, toNorm, nil
	case fromNorm == "" || toNorm == "":
		return "", "", "", newError(codeInvalidArgument, `from and to are required: "USDC" to "AETH", or "AETH" to "USDC"`)
	case fromNorm == toNorm:
		return "", "", "", newError(codeInvalidArgument, "from and to must be different: USDC to AETH, or AETH to USDC")
	default:
		return "", "", "", newError(codeInvalidArgument, `swap trades USDC and AETH in pool 3737: from/to must be "USDC" and "AETH"`)
	}
}

func swapSlippagePercent(bps int, percent float64) (float64, error) {
	if bps < 0 {
		return 0, newError(codeInvalidArgument, "maxSlippageBps is 0 or more")
	}
	if percent < 0 || percent > 50 {
		return 0, newError(codeInvalidArgument, "slippagePercent is between 0 and 50")
	}
	if bps > 0 && percent > 0 && slippageBps(percent) != bps {
		return 0, newError(codeInvalidArgument, "maxSlippageBps and slippagePercent name different limits; give one")
	}
	slip := defaultTradeSlippagePercent()
	switch {
	case bps > 0:
		slip = float64(bps) / 100
	case percent > 0:
		slip = percent
	}
	if err := checkSlippageLimit(slip); err != nil {
		return 0, err
	}
	return slip, nil
}

func swapFromTrade(base swapOutput, t poolTradeOutput) swapOutput {
	base.Status = t.Status
	base.Kind = t.Kind
	base.Spent = t.Spent
	base.MinOutput = t.MinOutput
	base.Got = t.Got
	base.Quote = t.Quote
	base.SwapTx = t.SwapTx
	base.SendTx = t.SendTx
	base.OsmoAddr = t.OsmoAddr
	base.Error = t.Error
	base.ApprovalID = t.ApprovalID
	base.Message = t.Message
	base.Replayed = t.Replayed
	return base
}
