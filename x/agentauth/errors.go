package agentauth

import sdkerrors "cosmossdk.io/errors"

const ModuleName = "agentauth"

// ABCI codes for this codespace. agentmcp maps them; they do not move.
const (
	CodeNotActive          uint32 = 1
	CodePerPaymentExceeded uint32 = 2
	CodeDailyLimitExceeded uint32 = 3
	CodeDenomNotAllowed    uint32 = 4
)

var (
	// ErrNotActive is a capped send grant before the chain allows them.
	ErrNotActive = sdkerrors.Register(ModuleName, CodeNotActive, "capped send grants are not active yet")
	// ErrPerPaymentExceeded is one payment over per_payment_limit.
	ErrPerPaymentExceeded = sdkerrors.Register(ModuleName, CodePerPaymentExceeded, "per-payment limit exceeded")
	// ErrDailyLimitExceeded is a payment that would pass daily_limit.
	// The message includes the UTC time the day resets.
	ErrDailyLimitExceeded = sdkerrors.Register(ModuleName, CodeDailyLimitExceeded, "daily limit exceeded")
	// ErrDenomNotAllowed is a denom a non-empty limit does not list.
	ErrDenomNotAllowed = sdkerrors.Register(ModuleName, CodeDenomNotAllowed, "denom is not covered by this allowance")
)
