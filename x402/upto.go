package x402

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
)

// The Cosmos `upto` scheme: a buyer grants a capped send allowance once,
// then signs a metering voucher per request. The seller verifies the
// voucher off chain and collects accrued amounts in batches.
// docs/x402/scheme_upto_cosmos.md.

const (
	uptoSigningDomain = "aether-x402-upto/v1\n"
	// UptoClockSkew is how far a voucher's timestamps may sit from the
	// verifier's clock beyond the signed window.
	UptoClockSkew = 5 * time.Minute
	// UptoDefaultTimeout is maxTimeoutSeconds when the offer omits it.
	UptoDefaultTimeout = 60
	// UptoDefaultSettleEvery is settlementWindowSeconds when unset.
	UptoDefaultSettleEvery = 60
	uptoMemoPrefix         = "x402-upto:"
)

// UptoPayload is the `upto` scheme's payload on Cosmos: a signed
// metering voucher.
type UptoPayload struct {
	Account    string `json:"account"`
	PubKey     string `json:"pubKey"`
	Amount     string `json:"amount"`
	MaxAmount  string `json:"maxAmount"`
	Nonce      uint64 `json:"nonce"`
	ValidAfter int64  `json:"validAfter"`
	Deadline   int64  `json:"deadline"`
	RequestID  string `json:"requestId"`
	Signature  string `json:"signature"`
}

// UptoRequest is the HTTP request a voucher pays for.
type UptoRequest struct {
	Host, Method, Path string
	Body               []byte
}

// UptoFields are what an upto voucher's signature covers.
type UptoFields struct {
	Network, PayTo, Asset         string
	Amount, MaxAmount             string
	Nonce                         uint64
	ValidAfter, Deadline          int64
	RequestID, Host, Method, Path string
	Body                          []byte
}

// UptoSigningMessage is the exact byte string an upto voucher signs.
func UptoSigningMessage(f UptoFields) []byte {
	body := sha256.Sum256(f.Body)
	var b strings.Builder
	b.WriteString(uptoSigningDomain)
	for _, s := range []string{
		f.Network, f.PayTo, f.Asset, f.Amount, f.MaxAmount,
		strconv.FormatUint(f.Nonce, 10),
		strconv.FormatInt(f.ValidAfter, 10),
		strconv.FormatInt(f.Deadline, 10),
		f.RequestID, f.Host, f.Method, f.Path, hex.EncodeToString(body[:]),
	} {
		b.WriteString(s)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// UptoVoucherID is the commitment identifier of a voucher: uppercase hex
// SHA-256 of the raw signature.
func UptoVoucherID(sig []byte) string {
	sum := sha256.Sum256(sig)
	return fmt.Sprintf("%X", sum[:])
}

// UptoGrant is the on-chain send allowance a voucher is checked against.
type UptoGrant struct {
	Unlimited  bool
	Remaining  math.Int
	AllowList  []string
	Expiration *time.Time
}

// GrantFromSend maps a wallet send grant onto an UptoGrant for denom.
func GrantFromSend(g *wallet.SendGrant, denom string) *UptoGrant {
	if g == nil {
		return nil
	}
	out := &UptoGrant{Unlimited: g.Unlimited, AllowList: append([]string(nil), g.AllowList...), Expiration: g.Expiration, Remaining: math.ZeroInt()}
	if !g.Unlimited {
		out.Remaining = g.SpendLimit.AmountOf(denom)
	}
	return out
}

// UptoEngine verifies vouchers, records them, and batch-settles.
type UptoEngine struct {
	ChainID     string
	Store       UptoStore
	AccountKeys wallet.AccountKeys
	// Grants looks up granter's send allowance to grantee.
	Grants  func(granter, grantee string) (*wallet.SendGrant, error)
	Grantee string
	PayTo   string
	Asset   string
	// MaxAmount is the session cap advertised in extra.maxAmount.
	MaxAmount math.Int
	// Price is this resource's per-call maximum (the offer amount).
	Price math.Int
	Now   func() time.Time
	// Collector, if set, batch-settles accrued amounts on chain.
	Collector   UptoCollector
	SettleEvery time.Duration
}

// UptoCollector moves accrued amounts from buyers to the seller.
type UptoCollector interface {
	SignCollect(from string, amount math.Int, memo string) (txBytes []byte, sequence uint64, err error)
	Submit(txBytes []byte, sequence uint64) (status string, log string, err error)
}

// Collection statuses reported by Submit.
const (
	UptoCollectConfirmed = "confirmed"
	UptoCollectPending   = "pending"
	UptoCollectFailed    = "failed"
)

func (e *UptoEngine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *UptoEngine) network() string { return Network(e.ChainID) }

// Offer is the PaymentRequirements for one request at price.
func (e *UptoEngine) Offer(price math.Int, timeoutSec, settleSec int) PaymentRequirements {
	if timeoutSec <= 0 {
		timeoutSec = UptoDefaultTimeout
	}
	if settleSec <= 0 {
		settleSec = UptoDefaultSettleEvery
	}
	if price.IsNil() || !price.IsPositive() {
		price = e.Price
	}
	return PaymentRequirements{
		Scheme: SchemeUpto, Network: e.network(),
		Amount: price.String(), Asset: e.Asset, PayTo: e.PayTo,
		MaxTimeoutSeconds: timeoutSec,
		Extra: map[string]any{
			"maxAmount":               e.MaxAmount.String(),
			"grantee":                 e.Grantee,
			"settlementWindowSeconds": settleSec,
			"paymentFlow":             "authorization",
		},
	}
}

type checkedUpto struct {
	payload UptoPayload
	amount  math.Int
	max     math.Int
	sig     []byte
	id      string
	payer   string
}

// Verify checks a voucher without recording it.
func (e *UptoEngine) Verify(ctx context.Context, p PaymentPayload, req PaymentRequirements, httpReq UptoRequest) VerifyResponse {
	c, reason := e.check(ctx, p, req, httpReq, false)
	if reason != "" {
		return VerifyResponse{InvalidReason: reason, Payer: c.payer}
	}
	return VerifyResponse{IsValid: true, Payer: c.payer}
}

// Accept verifies a voucher and records it atomically. Success returns
// the voucher id as the settlement "transaction".
func (e *UptoEngine) Accept(ctx context.Context, p PaymentPayload, req PaymentRequirements, httpReq UptoRequest) SettleResponse {
	network := e.network()
	fail := func(payer, reason string) SettleResponse {
		return SettleResponse{ErrorReason: reason, Payer: payer, Network: network}
	}
	c, reason := e.check(ctx, p, req, httpReq, true)
	if reason != "" {
		return fail(c.payer, reason)
	}
	return SettleResponse{Success: true, Payer: c.payer, Transaction: c.id, Network: network, Amount: c.amount.String()}
}

func (e *UptoEngine) check(ctx context.Context, p PaymentPayload, req PaymentRequirements, httpReq UptoRequest, record bool) (checkedUpto, string) {
	var c checkedUpto
	if p.X402Version != Version {
		return c, ReasonVersion
	}
	if req.Scheme != SchemeUpto || p.Accepted.Scheme != SchemeUpto {
		return c, ReasonScheme
	}
	network := e.network()
	if req.Network != network || p.Accepted.Network != network {
		return c, ReasonNetwork
	}
	if p.Accepted.Amount != req.Amount || p.Accepted.Asset != req.Asset || p.Accepted.PayTo != req.PayTo || p.Accepted.Scheme != req.Scheme {
		return c, ReasonUptoAcceptedMismatch
	}
	offerAmt, ok := math.NewIntFromString(req.Amount)
	if !ok || !offerAmt.IsPositive() {
		return c, ReasonRequirements
	}
	cap, ok := extraInt(req.Extra, "maxAmount")
	if !ok || !cap.IsPositive() {
		if e.MaxAmount.IsNil() || !e.MaxAmount.IsPositive() {
			return c, ReasonRequirements
		}
		cap = e.MaxAmount
	}
	if e.MaxAmount.IsPositive() && !cap.Equal(e.MaxAmount) {
		return c, ReasonRequirements
	}

	var pay UptoPayload
	if err := json.Unmarshal(p.Payload, &pay); err != nil {
		return c, ReasonPayload
	}
	c.payload = pay
	c.payer = pay.Account
	if _, err := sdk.AccAddressFromBech32(pay.Account); err != nil {
		return c, ReasonPayload
	}
	if pay.RequestID == "" || len(pay.RequestID) > 128 {
		return c, ReasonPayload
	}
	if pay.Nonce < 1 {
		return c, ReasonUptoNonce
	}
	amount, ok := math.NewIntFromString(pay.Amount)
	if !ok || !amount.IsPositive() {
		return c, ReasonUptoAmount
	}
	maxAmt, ok := math.NewIntFromString(pay.MaxAmount)
	if !ok || !maxAmt.IsPositive() || !maxAmt.Equal(cap) {
		return c, ReasonUptoAmount
	}
	// The offer's amount is the price of this request and the voucher is
	// what pays for it: the buyer writes the voucher, so anything under
	// the price is refused (a voucher for 1 unit would otherwise buy a
	// request at any price), as is anything over it.
	if !amount.Equal(offerAmt) || amount.GT(maxAmt) {
		return c, ReasonUptoAmount
	}
	c.amount, c.max = amount, maxAmt

	now := e.now()
	if pay.ValidAfter > now.Add(UptoClockSkew).Unix() || pay.Deadline < now.Add(-UptoClockSkew).Unix() {
		return c, ReasonUptoExpired
	}
	timeout := req.MaxTimeoutSeconds
	if timeout <= 0 {
		timeout = UptoDefaultTimeout
	}
	if pay.Deadline < pay.ValidAfter || pay.Deadline-pay.ValidAfter > int64(timeout)+int64(UptoClockSkew.Seconds()) {
		return c, ReasonUptoExpired
	}

	pubBytes, err := base64.StdEncoding.DecodeString(pay.PubKey)
	if err != nil || len(pubBytes) != mldsa.PubKeySize {
		return c, ReasonUptoSigner
	}
	okSign, err := wallet.SignsFor(ctx, e.AccountKeys, pay.Account, pubBytes)
	if err != nil {
		return c, ReasonUnexpectedVerify
	}
	if !okSign {
		return c, ReasonUptoSigner
	}
	sig, err := base64.StdEncoding.DecodeString(pay.Signature)
	if err != nil || len(sig) != mldsa.SignatureSize {
		return c, ReasonUptoSignature
	}
	msg := UptoSigningMessage(UptoFields{
		Network: network, PayTo: req.PayTo, Asset: req.Asset,
		Amount: pay.Amount, MaxAmount: pay.MaxAmount, Nonce: pay.Nonce,
		ValidAfter: pay.ValidAfter, Deadline: pay.Deadline, RequestID: pay.RequestID,
		Host: httpReq.Host, Method: httpReq.Method, Path: httpReq.Path, Body: httpReq.Body,
	})
	pub := &mldsa.PubKey{Key: pubBytes}
	if !pub.VerifySignature(msg, sig) {
		return c, ReasonUptoSignature
	}
	c.sig = sig
	c.id = UptoVoucherID(sig)

	if e.Grants == nil || e.Grantee == "" {
		return c, ReasonUptoGrant
	}
	g, err := e.Grants(pay.Account, e.Grantee)
	if err != nil || g == nil {
		return c, ReasonUptoGrant
	}
	ug := GrantFromSend(g, req.Asset)
	if ug.Expiration != nil && !ug.Expiration.After(now) {
		return c, ReasonUptoGrant
	}
	if len(ug.AllowList) > 0 {
		allowed := false
		for _, a := range ug.AllowList {
			if a == req.PayTo {
				allowed = true
				break
			}
		}
		if !allowed {
			return c, ReasonUptoGrant
		}
	}

	if e.Store == nil {
		return c, ReasonUnexpectedVerify
	}
	acct, err := e.Store.Account(pay.Account)
	if err != nil {
		return c, ReasonUnexpectedVerify
	}
	if pay.Nonce <= acct.LastNonce {
		return c, ReasonUptoNonce
	}
	if acct.Spent.Add(amount).GT(maxAmt) {
		return c, ReasonUptoCap
	}
	seen, err := e.Store.SeenRequest(pay.Account, pay.RequestID)
	if err != nil {
		return c, ReasonUnexpectedVerify
	}
	if seen {
		return c, ReasonUptoReplay
	}
	owed := acct.Owed()
	if !ug.Unlimited && ug.Remaining.LT(owed.Add(amount)) {
		return c, ReasonUptoGrant
	}

	if !record {
		return c, ""
	}

	fresh, reason, err := e.Store.Accept(UptoAccept{
		Account: pay.Account, RequestID: pay.RequestID, VoucherID: c.id,
		Nonce: pay.Nonce, Amount: amount, MaxAmount: maxAmt,
		Deadline: time.Unix(pay.Deadline, 0).UTC(),
	})
	if err != nil {
		return c, ReasonUnexpectedSettle
	}
	if !fresh {
		if reason == "" {
			reason = ReasonUptoReplay
		}
		return c, reason
	}
	return c, ""
}

func extraInt(extra map[string]any, key string) (math.Int, bool) {
	if extra == nil {
		return math.Int{}, false
	}
	switch v := extra[key].(type) {
	case string:
		n, ok := math.NewIntFromString(v)
		return n, ok
	case json.Number:
		n, ok := math.NewIntFromString(string(v))
		return n, ok
	case float64:
		if v != float64(int64(v)) {
			return math.Int{}, false
		}
		return math.NewInt(int64(v)), true
	default:
		return math.Int{}, false
	}
}

// Refund reverses an accepted voucher after a failed response.
func (e *UptoEngine) Refund(account, requestID string, amount math.Int) error {
	if e.Store == nil {
		return fmt.Errorf("x402: no upto store")
	}
	return e.Store.Refund(account, requestID, amount)
}
