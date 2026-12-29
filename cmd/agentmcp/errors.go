package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/agentauth"
)

// Every tool failure is a JSON object with a stable code, so an agent
// can decide what to do next without parsing English:
//
//	{"error":{"code":"DAILY_LIMIT_EXCEEDED","retryable":false,"retryAfterSeconds":5400,"message":"..."}}
//
// retryable means "the identical call may succeed if repeated"; codes
// are part of this server's interface and are never renamed.
const (
	codeInvalidAmount        = "INVALID_AMOUNT"
	codeInvalidAddress       = "INVALID_ADDRESS"
	codeInvalidArgument      = "INVALID_ARGUMENT"
	codePerTxLimit           = "PER_TX_LIMIT_EXCEEDED"
	codeDailyLimit           = "DAILY_LIMIT_EXCEEDED"
	codeIdempotencyConflict  = "IDEMPOTENCY_CONFLICT"
	codeAccountNotFound      = "ACCOUNT_NOT_FOUND"
	codeInsufficientFunds    = "INSUFFICIENT_FUNDS"
	codeInsufficientFee      = "INSUFFICIENT_FEE"
	codeGrantNotActive       = "GRANT_NOT_ACTIVE"
	codeAccountAuthNotActive = "ACCOUNT_AUTH_NOT_ACTIVE"
	codeGrantNotFound        = "GRANT_NOT_FOUND"
	codeGrantExpired         = "GRANT_EXPIRED"
	codeGrantLimit           = "GRANT_LIMIT_EXCEEDED"
	codeGrantPerPayment      = "GRANT_PER_PAYMENT_EXCEEDED"
	codeGrantDaily           = "GRANT_DAILY_LIMIT_EXCEEDED"
	codeGrantDenom           = "GRANT_DENOM_NOT_ALLOWED"
	codeGrantRecipient       = "GRANT_RECIPIENT_NOT_ALLOWED"
	codeFeeGrantRejected     = "FEE_GRANT_REJECTED"
	codeNodeUnreachable      = "NODE_UNREACHABLE"
	codeBroadcastUncertain   = "BROADCAST_UNCERTAIN"
	codeTxRejected           = "TX_REJECTED" // refused before entering a block
	codeTxFailed             = "TX_FAILED"   // in a block, but failed
	codeScanLimit            = "SCAN_LIMIT"
	// The node asked a gas price above the wallet's ceiling for an
	// automatic price (wallet.MaxAutoGasPrice): nothing was signed.
	codeGasPriceAboveCeiling = wallet.GasPriceAboveCeilingCode
	// fetch_paid
	codeHTTPError = "HTTP_ERROR" // couldn't reach the server
	// fetch_paid, withdraw_prepaid: the URL is, or resolved only to, a
	// private, loopback, link-local or other internal address (as the
	// TS and Python clients' PaymentError PRIVATE_ADDRESS)
	codePrivateAddress         = "PRIVATE_ADDRESS"
	codePaymentUnsupported     = "PAYMENT_UNSUPPORTED"
	codePriceExceedsMax        = "PRICE_EXCEEDS_MAX"
	codePayeeMismatch          = "PAYEE_MISMATCH"
	codePaymentPending         = "PAYMENT_PENDING"
	codePaymentRejected        = "PAYMENT_REJECTED"
	codePaymentAlreadyRedeemed = "PAYMENT_ALREADY_REDEEMED"
	// announce_service
	codeServiceUnverifiable = "SERVICE_UNVERIFIABLE"
	codeApprovalRejected    = "APPROVAL_REJECTED"
	codeFaucetUnavailable   = "FAUCET_UNAVAILABLE"
	codeFaucetRateLimited   = "FAUCET_RATE_LIMITED"
	// withdraw_prepaid
	codeWithdrawalsUnavailable = "WITHDRAWALS_UNAVAILABLE"
	codeInsufficientPrepaid    = "INSUFFICIENT_PREPAID_BALANCE"
	codeWithdrawalFailed       = "WITHDRAWAL_FAILED" // not paid out; the balance is intact
	codeWithdrawalRejected     = "WITHDRAWAL_REJECTED"
	codeInternal               = "INTERNAL"
	// escrow
	codeEscrowNotActive = "ESCROW_NOT_ACTIVE"
	codeEscrowGrantMode = "ESCROW_NOT_IN_GRANT_MODE"
	codeArbiterNotKnown = "ARBITER_NOT_KNOWN"
	// codeEscrowOfferUnsigned: an escrow offer without the seller's
	// signature, refused unless allowUnsignedEscrow.
	codeEscrowOfferUnsigned = "ESCROW_OFFER_UNSIGNED"
	codeEscrowNotFound      = "ESCROW_NOT_FOUND"
	codeEscrowNotAllowed    = "ESCROW_NOT_ALLOWED"
	codeEscrowTooManyOpen   = "ESCROW_TOO_MANY_OPEN"
	codeEscrowInvalid       = "ESCROW_INVALID"
	// an asset the owner hasn't enabled spending of (USDC without its limits)
	codeAssetNotEnabled = "ASSET_NOT_ENABLED"
	// fetch_paid: the service charges one asset and maxAmount is in another
	codeAssetMismatch = "ASSET_MISMATCH"
	// quote_swap
	codeQuoteUnavailable  = "QUOTE_UNAVAILABLE"   // Osmosis didn't answer, or this server is pacing its calls
	codeSwapNotConfigured = "SWAP_NOT_CONFIGURED" // no Osmosis pool set for this chain
	// swap_aeth: the quote's fees and price impact exceed maxCostPercent
	codeSwapCostTooHigh = "SWAP_COST_TOO_HIGH"
	// fetch_paid: the seller refused this agent's spending mandate (or
	// wants one), before payment
	codeMandateRefused = "MANDATE_REFUSED"
	// swap_aeth, swap_from_test_wallet: Aether's inflow cap wouldn't let
	// the swapped OSMO back (get_inflow_caps); nothing was sent
	codeInflowCapped = "INFLOW_CAPPED"
	// swap, buy_aeth, sell_aeth: over the pool's size cap; and, for
	// every trade tool, a fresh estimate under the caller's minOutput.
	// Nothing more was signed
	codeSwapSizeCap      = "SWAP_SIZE_CAP_EXCEEDED"
	codeSlippageExceeded = "SLIPPAGE_EXCEEDED"
	codeSlippageAboveMax = "SLIPPAGE_ABOVE_MAX"
	// swap_aeth, swap_from_test_wallet, swap, buy_aeth, sell_aeth: a new
	// trade named no minOutput (swap_floor.go); nothing was signed
	codeMinOutputRequired = "MIN_OUTPUT_REQUIRED"
)

var retryableCodes = map[string]bool{
	codeNodeUnreachable:    true,
	codeBroadcastUncertain: true,
	codeHTTPError:          true,
	codeQuoteUnavailable:   true,
	codePaymentPending:     true,
	codeWithdrawalFailed:   true,
}

type agentError struct {
	Code              string `json:"code"`
	Retryable         bool   `json:"retryable"`
	RetryAfterSeconds int64  `json:"retryAfterSeconds,omitempty"`
	TxHash            string `json:"txHash,omitempty"`
	Message           string `json:"message"`
}

func newError(code, message string) *agentError {
	return &agentError{Code: code, Retryable: retryableCodes[code], Message: message}
}

func (e *agentError) Error() string {
	bz, _ := json.Marshal(struct {
		Error *agentError `json:"error"`
	}{e})
	return string(bz)
}

// classify gives an error that doesn't already carry a code one.
func classify(err error) *agentError {
	var ae *agentError
	if errors.As(err, &ae) {
		return ae
	}
	switch {
	case errors.Is(err, wallet.ErrAuthzNotActive):
		return newError(codeGrantNotActive, err.Error())
	case errors.Is(err, wallet.ErrAccountAuthNotActive):
		return newError(codeAccountAuthNotActive, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return newError(codeNodeUnreachable, err.Error())
	}
	var ceiling *wallet.GasPriceAboveCeilingError
	if errors.As(err, &ceiling) {
		return newError(codeGasPriceAboveCeiling, err.Error())
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled, codes.ResourceExhausted, codes.Aborted:
		return newError(codeNodeUnreachable, err.Error())
	}
	return newError(codeInternal, err.Error())
}

// coded makes every error a tool returns a structured one.
func coded[In, Out any](h mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		res, out, err := h(ctx, req, in)
		if err != nil {
			return res, out, classify(err)
		}
		return res, out, nil
	}
}

// chainErrorCode maps a transaction's (codespace, code) onto this
// server's codes; fallback is codeTxRejected or codeTxFailed.
func chainErrorCode(codespace string, code uint32, rawLog, fallback string) string {
	switch {
	case codespace == "sdk" && code == 5:
		// x/bank's SendAuthorization reports an over-limit spend as
		// insufficient funds too; its message tells them apart.
		if strings.Contains(rawLog, "spend limit") {
			return codeGrantLimit
		}
		return codeInsufficientFunds
	case codespace == "sdk" && code == 4 && strings.Contains(rawLog, "cannot send to"):
		return codeGrantRecipient
	case codespace == "sdk" && code == 13:
		return codeInsufficientFee
	case codespace == "authz" && code == 2:
		return codeGrantNotFound
	case codespace == "authz" && code == 6:
		return codeGrantExpired
	case codespace == agentauth.ModuleName && code == agentauth.CodePerPaymentExceeded:
		return codeGrantPerPayment
	case codespace == agentauth.ModuleName && code == agentauth.CodeDailyLimitExceeded:
		return codeGrantDaily
	case codespace == agentauth.ModuleName && code == agentauth.CodeDenomNotAllowed:
		return codeGrantDenom
	case codespace == "feegrant":
		return codeFeeGrantRejected
	case codespace == "escrow":
		switch code {
		case 3:
			return codeEscrowTooManyOpen
		case 4:
			return codeEscrowNotFound
		case 5:
			return codeEscrowNotAllowed
		}
		return codeEscrowInvalid
	}
	return fallback
}
