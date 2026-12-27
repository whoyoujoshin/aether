package main

import (
	"fmt"
	"strings"

	"cosmossdk.io/math"
)

// The floor of a trade. A caller is shown a quote and its minOutput
// (quote_swap, quote_aeth_usdc, swap's preview) and decides on that. The
// minimum a trade is signed with has to be that number, not one worked
// out again from whatever the quote source answers at send time: a
// source that lies, or a pool someone moved in between, would otherwise
// set the minimum. So every trade tool (swap_aeth, swap_from_test_wallet,
// swap, buy_aeth, sell_aeth) takes minOutput from its caller:
//
//   - a new trade without one is refused (codeMinOutputRequired), with
//     nothing signed. slippagePercent alone no longer makes a minimum;
//   - if the quote source's estimate at send time is under it, the trade
//     is refused (codeSlippageExceeded), with nothing signed;
//   - the owner's approval names it, and what is signed is never under
//     it: exactly it for swap_aeth's memo, and for a pool trade the
//     larger of it and a fresh quote's minimum;
//   - a call again with the same idempotencyKey can't change it.
//
// walletapi's Buy and Sell follow the same rule (cmd/walletapi/osmosis.go).

// parseMinOutput reads a minOutput: a positive whole number of the
// output's base units, strictly in base 10 (math.NewIntFromString guesses
// the base from a prefix, so "0x10" would be 16), with or without one of
// units after it. An empty one is nil with no error: required says so
// where a floor is needed.
func parseMinOutput(s string, units ...string) (math.Int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return math.Int{}, nil
	}
	digits := s
	for _, u := range units {
		if d, ok := strings.CutSuffix(s, u); ok {
			digits = strings.TrimSpace(d)
			break
		}
	}
	bad := newError(codeInvalidAmount, fmt.Sprintf("minOutput must be a positive whole number of %s, e.g. \"382882\"; got %q", units[0], s))
	if digits == "" || len(digits) > 40 {
		return math.Int{}, bad
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return math.Int{}, bad
		}
	}
	digits = strings.TrimLeft(digits, "0")
	v, ok := math.NewIntFromString(digits)
	if digits == "" || !ok || !v.IsPositive() {
		return math.Int{}, bad
	}
	return v, nil
}

// minOutputRequired is the refusal of a new trade that names no floor.
// quote is the tool whose answer shows one.
func minOutputRequired(unit, quote string) error {
	return newError(codeMinOutputRequired, fmt.Sprintf(
		"minOutput is required: the least to accept, in %s, as %s showed it to you (its minOutput). "+
			"The minimum is yours to set, not worked out again at send time; slippagePercent alone no longer sets one. Nothing was signed", unit, quote))
}

// underFloor is the refusal of a trade whose fresh estimate is already
// under the floor its caller gave.
func underFloor(est, floor, unit string) error {
	return newError(codeSlippageExceeded, fmt.Sprintf(
		"Osmosis now estimates %s %s, under the minOutput you gave (%s): the price moved, so nothing was signed. Ask for a new quote", est, unit, floor))
}

// tradeFloor is the least a pool trade may be signed with: the floor its
// caller gave, or, for a trade recorded before floors were kept, the
// minimum it was recorded with. Zero when it has neither.
func tradeFloor(t *poolTrade) math.Int {
	for _, s := range []string{t.Floor, t.MinOut} {
		if v, ok := math.NewIntFromString(s); ok && s != "" && v.IsPositive() {
			return v
		}
	}
	return math.ZeroInt()
}
