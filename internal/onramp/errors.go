package onramp

import "errors"

var (
	ErrInvalidAddress  = errors.New("invalid_address")
	ErrInvalidAmount   = errors.New("invalid_amount")
	ErrQuoteExpired    = errors.New("quote_expired")
	ErrQuoteUnknown    = errors.New("quote_unknown")
	ErrOrderUnknown    = errors.New("order_unknown")
	ErrPaused          = errors.New("quotes_paused")
	ErrCap             = errors.New("treasury_cap")
	ErrReplay          = errors.New("payment_replay")
	ErrPaymentMismatch = errors.New("payment_mismatch")
	ErrRailInactive    = errors.New("rail_inactive")
	ErrStalePrice      = errors.New("stale_price")
	ErrBadSignature    = errors.New("bad_signature")
	ErrSandboxOnly     = errors.New("sandbox_only")
)
