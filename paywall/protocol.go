// Package paywall charges AETH per HTTP request, using the x402 wire
// format (HTTP 402 + X-PAYMENT / X-PAYMENT-RESPONSE headers) with an
// Aether-specific payment scheme, "aether-memo":
//
//  1. A request without payment gets 402 and a PaymentRequired body
//     naming the price, the address to pay and a one-time invoice ID.
//  2. The client sends that amount to that address with the invoice's
//     SHA-256 (MemoFor, given as extra.memo) as the transaction memo --
//     from any wallet, so humans can pay too -- and waits for it to be
//     in a block.
//  3. It repeats the request with an X-PAYMENT header carrying the
//     invoice ID and transaction hash. The server looks the
//     transaction up on chain and, if it paid this invoice, serves
//     the request exactly once.
//
// The invoice itself never goes on chain, only its hash, so whoever sees
// the payment there can't present it: the invoice reached only the
// client that asked (GHSA-pvjr-prhw-f4xf, where the memo was the invoice
// and anyone watching the chain could redeem it first).
//
// Unlike x402's "exact" scheme on EVM chains, the client broadcasts the
// payment itself and nothing is signed for the server to settle, so no
// facilitator is involved. The cost is latency: with ~6s blocks, a
// paid request waits about a block for confirmation.
//
// For agents making many small requests, a server can also offer the
// "aether-prepaid" scheme (see prepaid.go): deposit once on chain, then
// pay per request instantly by signing each request with the account's
// ML-DSA key. Or "aether-pull" (pull.go): grant the seller a capped,
// expiring allowance on chain and sign each request the same way; the
// seller collects what's owed in batches, and nothing sits with it.
//
// Operational notes: issuing invoices stores nothing (they are
// HMAC-signed), but each X-PAYMENT carrying a genuine invoice costs one
// transaction lookup on the node, so put a rate limit in front of a
// public deployment. A payment confirmed after its invoice expired is
// kept by the payee and not served; there are no automatic refunds.
package paywall

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
)

const (
	X402Version = 1
	// Scheme is the per-request payment scheme.
	Scheme = "aether-memo"
	// SchemePrepaid draws requests from a deposited balance.
	SchemePrepaid = "aether-prepaid"
	// SchemePull charges requests to an allowance the buyer granted.
	SchemePull = "aether-pull"
	// DepositMemoPrefix starts a deposit's memo: DepositMemo.
	DepositMemoPrefix = "prepaid:"
	// Asset is the denom prices are stated in unless Config.Asset says
	// otherwise: AETH's.
	Asset = "uaeth"

	HeaderPayment         = "X-PAYMENT"
	HeaderPaymentResponse = "X-PAYMENT-RESPONSE"
)

// Error values in a 402 body's "error" field.
const (
	ErrPaymentRequired   = "payment_required"
	ErrInvalidPayment    = "invalid_payment"    // X-PAYMENT unreadable
	ErrUnsupportedScheme = "unsupported_scheme" // wrong scheme or network
	ErrInvalidInvoice    = "invalid_invoice"    // not issued by this server
	ErrResourceMismatch  = "invoice_for_other_resource"
	ErrInvoiceExpired    = "invoice_expired"
	ErrNotConfirmed      = "payment_not_confirmed" // not in a block (yet): retry
	ErrPaymentFailed     = "payment_failed"        // in a block, but failed
	ErrMemoMismatch      = "memo_mismatch"
	ErrInsufficient      = "insufficient_payment"
	ErrAlreadyRedeemed   = "invoice_already_redeemed"

	// aether-prepaid
	ErrInvalidSignature    = "invalid_signature"
	ErrStaleRequest        = "stale_request" // timestamp outside the allowed window
	ErrPriceAboveMax       = "price_above_signed_max"
	ErrInsufficientBalance = "insufficient_balance"
	ErrInvalidDeposit      = "invalid_deposit"
	ErrRequestTooLarge     = "request_too_large"

	// aether-pull
	ErrNoGrant     = "no_grant"           // no usable allowance for this seller: grant one
	ErrGrantTooLow = "grant_too_low"      // the allowance doesn't cover what's owed plus this request
	ErrPullUnpaid  = "pull_unpaid"        // collecting an earlier balance failed: grant enough to cover it
	ErrSettling    = "settlement_pending" // credit used up while it's being collected: retry shortly
)

// PaymentRequired is the body of a 402 response.
type PaymentRequired struct {
	X402Version int                   `json:"x402Version"`
	Error       string                `json:"error"`
	Message     string                `json:"message,omitempty"`
	Accepts     []PaymentRequirements `json:"accepts"`
	Extensions  map[string]any        `json:"extensions,omitempty"`
}

// PaymentRequirements is one way to pay; this package offers one.
type PaymentRequirements struct {
	Scheme            string `json:"scheme"`
	Network           string `json:"network"` // chain ID
	MaxAmountRequired string `json:"maxAmountRequired"`
	Asset             string `json:"asset"`
	PayTo             string `json:"payTo"`
	Resource          string `json:"resource"`
	Description       string `json:"description"`
	MimeType          string `json:"mimeType"`
	MaxTimeoutSeconds int64  `json:"maxTimeoutSeconds"`
	Extra             Extra  `json:"extra"`
}

// Extra carries the schemes' own fields.
type Extra struct {
	// aether-memo: Invoice is what X-PAYMENT must name. Keep it to
	// yourself until then: the payment's memo carries Memo, its SHA-256
	// (MemoFor), never the invoice.
	Invoice string `json:"invoice,omitempty"`
	Memo    string `json:"memo,omitempty"`
	// Symbol and Amount state the price in the asset's own unit ("USDC",
	// "0.05"). AmountAeth is the same for an AETH price, and absent for
	// any other asset.
	Symbol     string `json:"symbol,omitempty"`
	Amount     string `json:"amount,omitempty"`
	AmountAeth string `json:"amountAeth,omitempty"`
	ExpiresAt  string `json:"expiresAt,omitempty"` // present the payment by then

	// aether-prepaid
	DepositMemo string `json:"depositMemo,omitempty"` // with the account to credit in place of <address>
	MinDeposit  string `json:"minDeposit,omitempty"`  // uaeth
	Balance     string `json:"balance,omitempty"`     // uaeth, when the request named an account
	// WithdrawPath, if set, is where unspent balance can be withdrawn.
	WithdrawPath string `json:"withdrawPath,omitempty"`

	// aether-pull: grant Grantee a send allowance limited to payTo.
	Grantee string `json:"grantee,omitempty"`
	// Credit is the most (uaeth) a buyer may owe before it's collected.
	Credit string `json:"credit,omitempty"`
	// Owed is uaeth charged but not yet collected, when the request
	// named an account.
	Owed string `json:"owed,omitempty"`

	// aether-escrow (escrow.go): the arbiters the seller accepts, how
	// long the escrow must still run when presented (at least
	// DisputeWindowSeconds, at most MaxEscrowSeconds), what it must do at
	// its deadline ("release", or "any"), and where the call's record is
	// served (CallPath + the escrow id).
	Arbiters             []string `json:"arbiters,omitempty"`
	DisputeWindowSeconds int64    `json:"disputeWindowSeconds,omitempty"`
	MaxEscrowSeconds     int64    `json:"maxEscrowSeconds,omitempty"`
	OnExpiry             string   `json:"onExpiry,omitempty"`
	CallPath             string   `json:"callPath,omitempty"`
	CallURL              string   `json:"callUrl,omitempty"`
	SignedOffer          string   `json:"signedOffer,omitempty"`

	// Answer is what the seller promises about the paid answer
	// (promise.go). The same promise is in the offers it signs: check it
	// there before relying on it.
	Answer *AnswerPromise `json:"answer,omitempty"`
	// RetrievePath and RetrieveURL: where a paid response can be read
	// again by its buyer for 24 hours (retrieve.go), less the purchase
	// ID. RetrieveURL is set only with Config.PublicURL.
	RetrievePath string `json:"retrievePath,omitempty"`
	RetrieveURL  string `json:"retrieveUrl,omitempty"`

	Instructions string `json:"instructions"`

	// Aether, if set, states the payee's bonds (bondinfo.go). No scheme
	// reads it.
	Aether *AetherExtra `json:"aether,omitempty"`
}

// PaymentPayload is the decoded X-PAYMENT header. Payload's shape
// depends on Scheme: MemoPayment, PrepaidPayment or EscrowPayment.
type PaymentPayload struct {
	X402Version int             `json:"x402Version"`
	Scheme      string          `json:"scheme"`
	Network     string          `json:"network"`
	Payload     json.RawMessage `json:"payload"`
}

// MemoPayment proves payment of an invoice.
type MemoPayment struct {
	Invoice string `json:"invoice"`
	TxHash  string `json:"txHash"`
}

// SettlementResponse is the decoded X-PAYMENT-RESPONSE header.
type SettlementResponse struct {
	Success     bool   `json:"success"`
	Transaction string `json:"transaction,omitempty"` // aether-memo
	Network     string `json:"network"`
	Payer       string `json:"payer"`
	Balance     string `json:"balance,omitempty"` // aether-prepaid: uaeth left
	// aether-pull: uaeth charged but not yet collected, and what the
	// allowance still covers beyond that ("" if unlimited).
	Owed      string `json:"owed,omitempty"`
	Allowance string `json:"allowance,omitempty"`
	// aether-escrow: the escrow that paid.
	EscrowID uint64 `json:"escrowId,omitempty"`
	// Extensions carries optional x402 extensions, including a signed
	// offer-receipt on success when the seller turned that on.
	Extensions map[string]any `json:"extensions,omitempty"`
}

// DepositMemo is the memo of an aether-prepaid deposit crediting account at
// service: "prepaid:<service>:<account>". It names the service because
// several paywalls, each with its own ledger, may share a payee: a deposit
// naming only the account was credited at every one of them
// (GHSA-xm9h-23fw-7c6c).
func DepositMemo(service, account string) string {
	return DepositMemoPrefix + service + ":" + account
}

// ServiceSlug turns a service's display name into a prepaid service name:
// lower case, with each run of anything but letters, digits, '.' and '_'
// made one '-', at most 64 long ("Aether block clock" → "aether-block-clock").
// It is "" for a name with nothing usable in it.
func ServiceSlug(name string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(name) {
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_'
		if !ok {
			dash = b.Len() > 0
			continue
		}
		if dash {
			b.WriteByte('-')
			dash = false
		}
		b.WriteRune(c)
	}
	s := b.String()
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "-")
	}
	return s
}

// validService is a prepaid service name: no ':' (it ends the name in a
// deposit's memo), nothing a person can't type.
func validService(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// MemoFor is the memo an aether-memo payment of invoice carries: the
// invoice's SHA-256, lowercase hex.
func MemoFor(invoice string) string {
	h := sha256.Sum256([]byte(invoice))
	return hex.EncodeToString(h[:])
}

// EncodeMemoPayment builds an aether-memo X-PAYMENT header value.
func EncodeMemoPayment(network, invoice, txHash string) (string, error) {
	return encodePayment(Scheme, network, MemoPayment{Invoice: invoice, TxHash: txHash})
}

func encodePayment(scheme, network string, payload any) (string, error) {
	bz, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return EncodeHeader(PaymentPayload{X402Version: X402Version, Scheme: scheme, Network: network, Payload: bz})
}

// EncodeHeader encodes an X-PAYMENT or X-PAYMENT-RESPONSE value.
func EncodeHeader(v any) (string, error) {
	bz, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(bz), nil
}

// DecodeHeader decodes an X-PAYMENT or X-PAYMENT-RESPONSE value.
func DecodeHeader(s string, v any) error {
	bz, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return err
	}
	return json.Unmarshal(bz, v)
}

const instructions = "Send maxAmountRequired uaeth to payTo with memo set to exactly extra.memo (the lowercase hex SHA-256 of the invoice; never put the invoice itself in the memo), wait until the transaction is in a block, " +
	"then repeat this request with header X-PAYMENT: base64 of the JSON " +
	`{"x402Version":1,"scheme":"aether-memo","network":"<network>","payload":{"invoice":"<invoice>","txHash":"<hash>"}}. ` +
	"Each invoice pays for one response, and must be presented by expiresAt."
