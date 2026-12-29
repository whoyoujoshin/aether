package paywall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// The aether-escrow scheme, an escrowed call (docs/ESCROWED-CALLS.md): the
// buyer's payment for one request goes into an x/escrow escrow instead of
// straight to the seller, so for a window an arbiter the seller named can
// send it back.
//
//  1. The 402's aether-escrow offer names the price, the payee, the
//     arbiters the seller accepts, the dispute window and an invoice (the
//     same one the aether-memo offer carries).
//  2. The buyer broadcasts MsgCreateEscrow: payee payTo, amount the price,
//     arbiter one of the offer's, on_expiry release, expiring between the
//     window and the window plus the slack from when it presents, with
//     terms CallTerms(invoice, method, request body hash).
//  3. It repeats the request with X-PAYMENT naming the invoice, the escrow
//     id and the creating transaction. The paywall reads the open escrow
//     from the node, serves only if it is exactly that, and claims the
//     escrow id so one escrow buys one response.
//  4. The paywall signs a receipt whose payment is the escrow id, keeps the
//     response until the escrow settles (CallStore), hands the receipt's
//     hash to a notary, and serves both at CallPathPrefix<escrow id>.
//
// The chain knows nothing of this: call: terms mean nothing to x/escrow,
// and an arbiter's refund takes nothing from a bond.

const (
	// SchemeEscrow pays one request into an escrow the seller's arbiter
	// can refund.
	SchemeEscrow = "aether-escrow"

	// CallTermsPrefix starts the terms of an escrowed call's escrow.
	CallTermsPrefix = "call:v1:"
	callTermsDomain = "aether-x402-call/v1\n"

	// CallPathPrefix is where a paywall serves an escrowed call's record:
	// CallPathPrefix + the escrow id.
	CallPathPrefix = "/x402/call/"
	// HeaderCallAuth carries a signed request to read a call's stored
	// response (CallAuth), from its buyer or its arbiter.
	HeaderCallAuth = "X-AETHER-CALL-AUTH"
	callReadDomain = "aether-x402-call-read/v1\n"

	// DefaultEscrowWindow is how long a buyer has to dispute a call;
	// MinEscrowWindow the shortest a seller may offer.
	DefaultEscrowWindow = time.Hour
	MinEscrowWindow     = 10 * time.Minute
	// DefaultEscrowSlack is how much longer than the window an escrow may
	// run: room for the escrow's block and the buyer's clock. A buyer
	// aims for the middle (EscrowMargin).
	DefaultEscrowSlack = 10 * time.Minute
	// MaxEscrowArbiters is how many arbiters an offer may name.
	MaxEscrowArbiters = 2

	// OnExpiryRelease and OnExpiryAny are an offer's onExpiry: the escrow
	// must release to the seller at its deadline, or may do either.
	OnExpiryRelease = "release"
	OnExpiryAny     = "any"
)

// aether-escrow errors in a 402 body's "error" field.
const (
	ErrEscrowNotOpen  = "escrow_not_open" // no open escrow has that id: settled, or never made
	ErrEscrowMismatch = "escrow_mismatch" // open, but not the escrow this offer asked for
)

// CallTerms is the terms of the escrow paying for one call:
// "call:v1:" and the hex SHA-256 of the invoice, the method and the
// request body's hex SHA-256, a line each under a domain line. The
// invoice already names the path it was issued for (and only its paywall
// can read that), so the path isn't hashed again: a proxy in front of a
// paywall may strip a prefix, and buyer and seller would then hash
// different paths.
func CallTerms(invoice, method, requestHash string) string {
	sum := sha256.Sum256(lines(callTermsDomain, invoice, strings.ToUpper(method), requestHash))
	return CallTermsPrefix + hex.EncodeToString(sum[:])
}

// IsCallTerms reports terms shaped like CallTerms' result.
func IsCallTerms(terms string) bool {
	h, ok := strings.CutPrefix(terms, CallTermsPrefix)
	return ok && isHexHash(h)
}

// HashHex is the lowercase hex SHA-256 of b: a request body's hash, as
// receipts and CallTerms state it.
func HashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ReceiptHeaderHash is what a notary is given for a receipt: the hex
// SHA-256 of the X-PAYMENT-RECEIPT header value, byte for byte as the
// buyer received it.
func ReceiptHeaderHash(header string) string { return HashHex([]byte(header)) }

// EscrowPayment is an aether-escrow X-PAYMENT payload.
type EscrowPayment struct {
	Invoice  string `json:"invoice"`
	EscrowID uint64 `json:"escrowId"`
	// TxHash is the transaction that created the escrow. The paywall
	// reads the escrow itself; the hash is for the buyer's and the
	// seller's records.
	TxHash string `json:"txHash,omitempty"`
}

// EncodeEscrowPayment builds an aether-escrow X-PAYMENT header value.
func EncodeEscrowPayment(network, invoice string, escrowID uint64, txHash string) (string, error) {
	return encodePayment(SchemeEscrow, network, EscrowPayment{Invoice: invoice, EscrowID: escrowID, TxHash: txHash})
}

// EscrowConfig enables the aether-escrow scheme. It needs
// Config.Receipts unless Unsigned.
type EscrowConfig struct {
	// Arbiters are the accounts the seller accepts as a call's arbiter:
	// one or two. An escrow naming anyone else isn't served.
	Arbiters []string
	// Window is how long a buyer has to dispute (DefaultEscrowWindow if
	// zero); MinWindow the least it may be (MinEscrowWindow if zero; a
	// devnet may lower it).
	Window, MinWindow time.Duration
	// Slack is how much longer than Window a presented escrow may still
	// run (DefaultEscrowSlack if zero).
	Slack time.Duration
	// Floor, if set, is the lowest price this paywall may offer escrowed
	// calls at: New refuses a Config.Price below it. A dispute costs the
	// arbiter's price, so a call cheaper than that is never worth
	// disputing and the window would only delay the seller.
	Floor math.Int
	// RefundAtExpiry also serves an escrow that refunds the buyer at its
	// deadline. Off (the default), only release at expiry is served: a
	// seller that delivered doesn't depend on the buyer's goodwill.
	RefundAtExpiry bool
	// Unsigned serves escrowed calls with no receipt key. Every dispute is
	// then refunded: nothing shows what the seller answered.
	Unsigned bool
	// Lookup reads an open escrow from the node: wallet.Client.Escrow.
	Lookup func(ctx context.Context, id uint64) (*escrow.Escrow, error)
	// Calls keeps each call's record and response until its escrow
	// settles.
	Calls *CallStore
	// Notary, if set, is given each receipt's hash (RunCalls).
	Notary CallNotary
}

func (c *EscrowConfig) check(cfg *Config) error {
	if n := len(c.Arbiters); n < 1 || n > MaxEscrowArbiters {
		return fmt.Errorf("escrowed calls name one or two arbiters, not %d", n)
	}
	seen := map[string]bool{}
	for _, a := range c.Arbiters {
		if _, err := sdk.AccAddressFromBech32(a); err != nil {
			return fmt.Errorf("escrow arbiter %q: %w", a, err)
		}
		if a == cfg.PayTo {
			return errors.New("an escrow's arbiter must be a third account, not the payee")
		}
		if seen[a] {
			return fmt.Errorf("escrow arbiter %s is named twice", a)
		}
		seen[a] = true
	}
	if c.MinWindow <= 0 {
		c.MinWindow = MinEscrowWindow
	}
	if c.Window <= 0 {
		c.Window = DefaultEscrowWindow
	}
	if c.Slack <= 0 {
		c.Slack = DefaultEscrowSlack
	}
	if c.Window < c.MinWindow {
		return fmt.Errorf("the escrow window is %s; the least is %s", c.Window, c.MinWindow)
	}
	if c.Window < escrow.MinDuration || c.Window+c.Slack > escrow.MaxDuration {
		return fmt.Errorf("the escrow window must fit the chain's limits (%s to %s)", escrow.MinDuration, escrow.MaxDuration)
	}
	if !c.Floor.IsNil() && cfg.Price.LT(c.Floor) {
		return fmt.Errorf("the price is below the escrow floor (%s%s): escrowed calls aren't offered under it", c.Floor, cfg.Asset.BaseUnit)
	}
	if c.Lookup == nil || c.Calls == nil {
		return errors.New("escrowed calls need an escrow lookup and a call store")
	}
	if cfg.Receipts == nil && !c.Unsigned {
		return errors.New("escrowed calls need a receipt key: the signed receipt is what an arbiter rules on (or set Unsigned, and lose every dispute)")
	}
	return nil
}

func (c *EscrowConfig) onExpiry() string {
	if c.RefundAtExpiry {
		return OnExpiryAny
	}
	return OnExpiryRelease
}

// ManifestEscrow is a manifest's statement of the aether-escrow offer:
// what a directory or an arbiter reads without asking for a 402.
type ManifestEscrow struct {
	Arbiters             []string `json:"arbiters"`
	DisputeWindowSeconds int64    `json:"disputeWindowSeconds"`
	MaxEscrowSeconds     int64    `json:"maxEscrowSeconds"`
	OnExpiry             string   `json:"onExpiry"`
	CallPath             string   `json:"callPath"`
	// CallURL is where a call's record is read, less the escrow id: the
	// paywall's public URL plus CallPath. Set only with Config.PublicURL;
	// without it the record is at the service's own origin plus CallPath.
	CallURL string `json:"callUrl,omitempty"`
}

func (p *Paywall) manifestEscrow() *ManifestEscrow {
	c := p.cfg.Escrow
	if c == nil {
		return nil
	}
	var callURL string
	if base := strings.TrimRight(p.cfg.PublicURL, "/"); base != "" {
		callURL = base + CallPathPrefix
	}
	return &ManifestEscrow{
		CallURL:              callURL,
		Arbiters:             append([]string(nil), c.Arbiters...),
		DisputeWindowSeconds: int64(c.Window.Seconds()),
		MaxEscrowSeconds:     int64((c.Window + c.Slack).Seconds()),
		OnExpiry:             c.onExpiry(),
		CallPath:             CallPathPrefix,
	}
}

// escrowAccept is the aether-escrow offer of a 402, made from the memo
// offer for the same invoice.
func (p *Paywall) escrowAccept(memo PaymentRequirements) PaymentRequirements {
	m := p.manifestEscrow()
	a := memo
	a.Scheme = SchemeEscrow
	a.Extra = p.priced(Extra{
		Invoice:              memo.Extra.Invoice,
		ExpiresAt:            memo.Extra.ExpiresAt,
		Arbiters:             m.Arbiters,
		DisputeWindowSeconds: m.DisputeWindowSeconds,
		MaxEscrowSeconds:     m.MaxEscrowSeconds,
		OnExpiry:             m.OnExpiry,
		CallPath:             m.CallPath,
		CallURL:              m.CallURL,
		SignedOffer:          p.signEscrowOffer(memo.Extra.Invoice, m),
		Instructions:         p.text(escrowInstructions),
	})
	return a
}

const escrowInstructions = "Lock maxAmountRequired uaeth in an escrow (MsgCreateEscrow): payee payTo, arbiter one of extra.arbiters, on_expiry release, " +
	"expiring between extra.disputeWindowSeconds and extra.maxEscrowSeconds from when you present it, with terms \"call:v1:\" + hex SHA-256 of the lines " +
	"\"aether-x402-call/v1\", the invoice, the method and the request body's hex SHA-256 (each ending in a newline). Wait until it is in a block, " +
	"then repeat this request with header X-PAYMENT: base64 of the JSON " +
	`{"x402Version":1,"scheme":"aether-escrow","network":"<network>","payload":{"invoice":"<invoice>","escrowId":<id>,"txHash":"<hash>"}}. ` +
	"One escrow pays for one response. The seller is paid at the deadline unless the arbiter refunds it: release it yourself to pay sooner, or ask the arbiter before the deadline. " +
	"The receipt and, for you and the arbiter, the stored response are at extra.callPath + the escrow id."

// EscrowExpect is what a call's escrow must be: what the paywall holds a
// presented escrow to, and what a buyer checks its own against before
// broadcasting.
type EscrowExpect struct {
	PayTo    string
	Denom    string
	Price    math.Int
	Arbiters []string
	Terms    string
	// Now, Window and Max bound the deadline: at least Window and at most
	// Max from Now. Retry lifts the lower bound: a second try after a
	// response that wasn't served has less of the window left.
	Now         time.Time
	Window, Max time.Duration
	Retry       bool
	// RefundAtExpiry accepts an escrow that refunds at its deadline.
	RefundAtExpiry bool
}

// CheckCallEscrow says why e is not the escrow want describes ("" if it
// is). The paywall refuses what this refuses.
func CheckCallEscrow(e escrow.Escrow, want EscrowExpect) string {
	switch {
	case e.Payee != want.PayTo:
		return fmt.Sprintf("it pays %s, not this service's payTo %s", e.Payee, want.PayTo)
	case len(e.Amount) != 1 || e.Amount[0].Denom != want.Denom:
		return fmt.Sprintf("it holds %s; the price is in %s alone", e.Amount, want.Denom)
	case e.Amount[0].Amount.LT(want.Price):
		return fmt.Sprintf("it holds %s; the price is %s%s", e.Amount, want.Price, want.Denom)
	case e.OnExpiry != escrow.ON_EXPIRY_RELEASE && !want.RefundAtExpiry:
		return "it refunds at its deadline; this service serves only escrows that release at the deadline"
	case e.Arbiter == "" || !contains(want.Arbiters, e.Arbiter):
		return fmt.Sprintf("its arbiter is %q; this service accepts only %s", e.Arbiter, strings.Join(want.Arbiters, " or "))
	case e.Terms != want.Terms:
		return "its terms aren't the ones this invoice and request hash to"
	}
	left := time.Unix(e.ExpiresAt, 0).Sub(want.Now)
	switch {
	case !want.Retry && left < want.Window:
		return fmt.Sprintf("it expires in %s; the dispute window is %s", left.Round(time.Second), want.Window)
	case left > want.Max:
		return fmt.Sprintf("it expires in %s; at most %s is accepted", left.Round(time.Second), want.Max)
	case left <= 0:
		return "it is past its deadline"
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// EscrowOffer is an aether-escrow offer as a buyer reads it.
type EscrowOffer struct {
	PayTo, Denom, Invoice string
	Price                 math.Int
	Arbiters              []string
	Window, Max           time.Duration
	// RefundAtExpiry: the seller also serves an escrow that refunds at
	// its deadline.
	RefundAtExpiry bool
	// CallURL is the offer's callUrl, unchecked: see CallRecordURL.
	CallURL string
	// SignedOffer is the offer signed by the seller's receipt key ("" from
	// a seller that signs nothing), unchecked: DecodeEscrowOffer,
	// VerifyWith and Matches check it.
	SignedOffer string
}

// CallRecordURL is where the call paid by escrow id is read, for a
// service reached at serviceURL whose offer or manifest names callURL
// ("" when it names none: the record is then at the service's origin).
// A callURL on another host than the service's is refused: the record
// is the seller's word, and a signed read request must not be sent to
// wherever an offer points.
func CallRecordURL(serviceURL, callURL string, id uint64) (string, error) {
	su, err := url.Parse(serviceURL)
	if err != nil || su.Host == "" || (su.Scheme != "http" && su.Scheme != "https") {
		return "", fmt.Errorf("%q is not an http(s) URL", serviceURL)
	}
	base := su.Scheme + "://" + su.Host + CallPathPrefix
	if callURL != "" {
		cu, err := url.Parse(callURL)
		if err != nil || cu.Scheme != su.Scheme || cu.Host != su.Host || cu.RawQuery != "" || cu.Fragment != "" || !strings.HasSuffix(cu.Path, CallPathPrefix) {
			return "", fmt.Errorf("the service's callUrl %q is not under %s://%s", callURL, su.Scheme, su.Host)
		}
		base = cu.Scheme + "://" + cu.Host + cu.Path
	}
	return base + strconv.FormatUint(id, 10), nil
}

// ReadEscrowOffer checks an aether-escrow offer from a 402 and returns
// what a buyer needs to lock the escrow. An offer this refuses must not
// be paid.
func ReadEscrowOffer(req PaymentRequirements) (EscrowOffer, error) {
	var o EscrowOffer
	if req.Scheme != SchemeEscrow {
		return o, fmt.Errorf("not an %s offer", SchemeEscrow)
	}
	price, ok := math.NewIntFromString(req.MaxAmountRequired)
	if !ok || !price.IsPositive() || !price.IsUint64() {
		return o, errors.New("the offer's price is invalid")
	}
	if _, err := sdk.AccAddressFromBech32(req.PayTo); err != nil {
		return o, fmt.Errorf("the offer's payTo %q is not a valid address", req.PayTo)
	}
	if err := sdk.ValidateDenom(req.Asset); err != nil {
		return o, fmt.Errorf("the offer's asset %q is not a denom", req.Asset)
	}
	if req.Extra.Invoice == "" || len(req.Extra.Invoice) > 256 || strings.ContainsAny(req.Extra.Invoice, "\r\n") {
		return o, errors.New("the offer's invoice is missing or malformed")
	}
	if n := len(req.Extra.Arbiters); n < 1 || n > MaxEscrowArbiters {
		return o, fmt.Errorf("the offer names %d arbiters; one or two are allowed", n)
	}
	for _, a := range req.Extra.Arbiters {
		if _, err := sdk.AccAddressFromBech32(a); err != nil {
			return o, fmt.Errorf("the offer's arbiter %q is not a valid address", a)
		}
		if a == req.PayTo {
			return o, errors.New("the offer names its own payee as arbiter")
		}
	}
	window := time.Duration(req.Extra.DisputeWindowSeconds) * time.Second
	max := time.Duration(req.Extra.MaxEscrowSeconds) * time.Second
	if window < escrow.MinDuration || max <= window || max > escrow.MaxDuration {
		return o, errors.New("the offer's dispute window is missing or outside what an escrow can hold")
	}
	switch req.Extra.OnExpiry {
	case OnExpiryRelease, "":
	case OnExpiryAny:
		o.RefundAtExpiry = true
	default:
		return o, fmt.Errorf("the offer's onExpiry %q is neither release nor any", req.Extra.OnExpiry)
	}
	o.PayTo, o.Denom, o.Invoice, o.Price = req.PayTo, req.Asset, req.Extra.Invoice, price
	o.CallURL, o.SignedOffer = req.Extra.CallURL, req.Extra.SignedOffer
	o.Arbiters, o.Window, o.Max = append([]string(nil), req.Extra.Arbiters...), window, max
	return o, nil
}

// EscrowMargin is how far past the window a buyer sets its escrow's
// deadline: half the room the offer leaves, so the escrow's block and a
// skewed clock fit on either side.
func (o EscrowOffer) EscrowMargin() time.Duration { return (o.Max - o.Window) / 2 }

// ExpiresAt is the deadline a buyer locking the escrow at now gives it.
func (o EscrowOffer) ExpiresAt(now time.Time) time.Time {
	return now.Add(o.Window + o.EscrowMargin()).Truncate(time.Second)
}

// serveEscrow serves a request paid by an escrowed call.
func (p *Paywall) serveEscrow(w http.ResponseWriter, r *http.Request, payload json.RawMessage, next http.Handler) {
	c := p.cfg.Escrow
	var pay EscrowPayment
	if err := json.Unmarshal(payload, &pay); err != nil || pay.EscrowID == 0 {
		p.paymentRequired(w, r, ErrInvalidPayment, "payload must be {invoice, escrowId, txHash}", "")
		return
	}
	inv, err := p.parseInvoice(pay.Invoice)
	if err != nil {
		p.paymentRequired(w, r, ErrInvalidInvoice, err.Error(), "")
		return
	}
	if inv.resource != resourceKey(r.Method, r.URL.Path) {
		p.paymentRequired(w, r, ErrResourceMismatch, "this invoice was issued for a different request", "")
		return
	}
	now := p.cfg.Now()
	if now.After(inv.expiry) {
		p.paymentRequired(w, r, ErrInvoiceExpired, "this invoice can no longer be redeemed", "")
		return
	}
	body := readForReceipt(r)
	if body == nil {
		http.Error(w, "the request body is too large for an escrowed call: its hash is in the escrow's terms", http.StatusRequestEntityTooLarge)
		return
	}
	id := pay.EscrowID
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	e, err := c.Lookup(ctx, id)
	cancel()
	if errors.Is(err, wallet.ErrEscrowNotFound) {
		// The same invoice stays good: an escrow a node hasn't indexed yet
		// reads the same as one that never was.
		w.Header().Set("Retry-After", "10")
		p.paymentRequired(w, r, ErrEscrowNotOpen, fmt.Sprintf("no open escrow has id %d: it isn't in a block this node has yet, or it is already settled", id), pay.Invoice)
		return
	}
	if err != nil {
		log.Printf("paywall: reading escrow %d: %v", id, err)
		w.Header().Set("Retry-After", "10")
		http.Error(w, "could not reach the chain to read the escrow; retry with the same X-PAYMENT", http.StatusServiceUnavailable)
		return
	}
	// A second try after a response that wasn't served (a 5xx) may come
	// with less than the window left.
	prev, _ := c.Calls.Get(id)
	retry := prev != nil && prev.Invoice == pay.Invoice && paymentUnserved(prev.Status)
	terms := CallTerms(pay.Invoice, r.Method, HashHex(body))
	if why := CheckCallEscrow(*e, EscrowExpect{
		PayTo: p.cfg.PayTo, Denom: p.cfg.Asset.Denom, Price: math.NewIntFromUint64(inv.price), Arbiters: c.Arbiters, Terms: terms,
		Now: now, Window: c.Window, Max: c.Window + c.Slack, Retry: retry, RefundAtExpiry: c.RefundAtExpiry,
	}); why != "" {
		// The buyer's money is locked in an escrow this paywall won't
		// serve. It is the seller's to refund (docs/ESCROWED-CALLS.md).
		if e.Payee == p.cfg.PayTo {
			log.Printf("paywall: escrow %d from %s pays this service but isn't served (%s): refund it", id, e.Payer, why)
		}
		p.paymentRequired(w, r, ErrEscrowMismatch, fmt.Sprintf("escrow %d is not the one this offer asks for: %s", id, why), "")
		return
	}
	if !p.store.Redeem(pay.Invoice, inv.expiry) {
		p.paymentRequired(w, r, ErrAlreadyRedeemed, "this invoice has already been used for a response", "")
		return
	}
	if !p.claimEscrow(id) {
		p.store.Release(pay.Invoice)
		p.paymentRequired(w, r, ErrAlreadyRedeemed, "this escrow has already been used for a response", "")
		return
	}

	// The record goes in before the upstream is asked: while a slow call
	// runs, an arbiter asked about it must find a call being served, not
	// "no such call" (which it would refund, and the buyer would still
	// get the response).
	rec := CallRecord{
		EscrowID: id, Network: p.cfg.Network, PayTo: p.cfg.PayTo, Payer: e.Payer, Arbiter: e.Arbiter,
		Amount: e.Amount.String(), ExpiresAt: e.ExpiresAt, Terms: e.Terms, Invoice: pay.Invoice, TxHash: strings.ToUpper(strings.TrimSpace(pay.TxHash)),
		Method: r.Method, Path: r.URL.Path, RequestHash: HashHex(body),
	}
	if err := c.Calls.begin(rec, now.Unix()); err != nil {
		log.Printf("paywall: recording the call paid by escrow %d: %v", id, err)
		p.releaseEscrow(id)
		p.store.Release(pay.Invoice)
		w.Header().Set("Retry-After", "10")
		http.Error(w, "the call could not be recorded, so it wasn't served; retry with the same X-PAYMENT", http.StatusServiceUnavailable)
		return
	}

	settlement, _ := EncodeHeader(SettlementResponse{Success: true, Transaction: strings.ToUpper(strings.TrimSpace(pay.TxHash)), Network: p.cfg.Network, Payer: e.Payer, EscrowID: id})
	w.Header().Set(HeaderPaymentResponse, settlement)
	cw := &callWriter{ResponseWriter: w}
	status := p.serveReceipted(cw, r, next, paidRequest{scheme: SchemeEscrow, payer: e.Payer, payment: strconv.FormatUint(id, 10), body: body, hold: true})

	rec.Status, rec.ContentType = status, w.Header().Get("Content-Type")
	rec.Receipt, rec.ServedAt = w.Header().Get(HeaderReceipt), p.cfg.Now().Unix()
	var kept []byte
	if cw.overflow {
		// Not reached while the response is held (paidRequest.hold):
		// one too big to keep is answered 502 instead.
		log.Printf("paywall: the response to the call paid by escrow %d was too big to keep; a dispute of it would be refunded", id)
	} else {
		kept = cw.body.Bytes()
		rec.ResponseHash, rec.ResponseStored = HashHex(kept), true
	}
	if rec.Receipt != "" {
		rec.ReceiptHash = ReceiptHeaderHash(rec.Receipt)
	}
	if err := c.Calls.Put(rec, kept); err != nil {
		// The response is out and the receipt signed, but nothing here
		// can show it: a dispute of this call would be refunded.
		log.Printf("paywall: storing the call paid by escrow %d: %v", id, err)
	}
	if paymentUnserved(status) {
		// The server failed, or a mandate refused the payer: the same
		// escrow may be presented again. The record of this failure stays,
		// for an arbiter, until a served response replaces it.
		p.releaseEscrow(id)
		p.store.Release(pay.Invoice)
	}
}

// ServedEscrowKey is the served-payments record of an escrow that bought
// a response: one per escrow id on a network.
func ServedEscrowKey(network string, id uint64) string {
	return "served-escrow:" + network + ":" + strconv.FormatUint(id, 10)
}

func (p *Paywall) claimEscrow(id uint64) bool {
	return p.txs.Redeem(ServedEscrowKey(p.cfg.Network, id), servedTxForever)
}

func (p *Paywall) releaseEscrow(id uint64) { p.txs.Release(ServedEscrowKey(p.cfg.Network, id)) }

// callWriter copies a paid response as it goes out, up to maxReceiptBody.
type callWriter struct {
	http.ResponseWriter
	body     bytes.Buffer
	overflow bool
}

func (c *callWriter) Write(b []byte) (int, error) {
	if !c.overflow {
		if c.body.Len()+len(b) > maxReceiptBody {
			c.overflow = true
			c.body.Reset()
		} else {
			c.body.Write(b)
		}
	}
	return c.ResponseWriter.Write(b)
}

func (c *callWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// CallAuth is a signed request to read a call's stored response: the
// decoded HeaderCallAuth.
type CallAuth struct {
	Account   string `json:"account"`
	PubKey    string `json:"pubKey"` // base64 ML-DSA-44 public key
	Timestamp int64  `json:"timestamp"`
	Signature string `json:"signature"` // base64, over CallReadMessage
}

// CallReadMessage is the exact byte string account signs to read the
// response stored for escrow id at the service paid at payTo.
func CallReadMessage(network, payTo string, id uint64, account string, timestamp int64) []byte {
	return lines(callReadDomain, network, payTo, strconv.FormatUint(id, 10), account, strconv.FormatInt(timestamp, 10))
}

// EncodeCallAuth signs a read of escrow id's call as account and builds
// the HeaderCallAuth value.
func EncodeCallAuth(network, payTo string, id uint64, account string, timestamp int64, sign Signer) (string, error) {
	sig, pub, err := sign(CallReadMessage(network, payTo, id, account, timestamp))
	if err != nil {
		return "", err
	}
	return EncodeHeader(CallAuth{Account: account, PubKey: base64.StdEncoding.EncodeToString(pub), Timestamp: timestamp, Signature: base64.StdEncoding.EncodeToString(sig)})
}

// callReader is who a valid HeaderCallAuth is from ("" if the header is
// absent or doesn't verify).
func (p *Paywall) callReader(r *http.Request, id uint64) string {
	h := r.Header.Get(HeaderCallAuth)
	if h == "" {
		return ""
	}
	var a CallAuth
	if err := DecodeHeader(h, &a); err != nil {
		return ""
	}
	if d := p.cfg.Now().Sub(time.Unix(a.Timestamp, 0)); d > signedRequestWindow || d < -signedRequestWindow {
		return ""
	}
	pub, err := decodePubKey(a.PubKey)
	if err != nil {
		return ""
	}
	sig, err := base64.StdEncoding.DecodeString(a.Signature)
	if err != nil || !pub.VerifySignature(CallReadMessage(p.cfg.Network, p.cfg.PayTo, id, a.Account, a.Timestamp), sig) {
		return ""
	}
	if ok, err := wallet.SignsFor(r.Context(), p.cfg.AccountKeys, a.Account, pub.Key); err != nil || !ok {
		return ""
	}
	return a.Account
}

// CallView is what CallPathPrefix<id> answers: the call's record and, for
// its buyer or arbiter, the response as it was stored.
type CallView struct {
	CallRecord
	// Response is the stored response body, base64: present only for a
	// request its payer or arbiter signed (HeaderCallAuth).
	Response *string `json:"response,omitempty"`
}

// CallHandler serves escrowed calls' records (free) under CallPathPrefix:
// to anyone the receipt and what it was for, to the call's buyer or
// arbiter the stored response too. Nil when the scheme is off.
func (p *Paywall) CallHandler() http.Handler {
	if p.cfg.Escrow == nil {
		return nil
	}
	calls := p.cfg.Escrow.Calls
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		fail := func(status int, code, msg string) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": msg})
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			fail(http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
			return
		}
		id, err := strconv.ParseUint(strings.TrimPrefix(r.URL.Path, CallPathPrefix), 10, 64)
		if err != nil || id == 0 {
			fail(http.StatusBadRequest, "bad_escrow_id", "GET "+CallPathPrefix+"<escrow id>")
			return
		}
		rec, err := calls.Get(id)
		if err != nil {
			log.Printf("paywall: reading the call of escrow %d: %v", id, err)
			fail(http.StatusServiceUnavailable, "store_unavailable", "the call store can't be read right now")
			return
		}
		if rec == nil {
			fail(http.StatusNotFound, "no_call", fmt.Sprintf("this service has no call paid by escrow %d", id))
			return
		}
		view := CallView{CallRecord: *rec}
		if who := p.callReader(r, id); who != "" && (who == rec.Payer || who == rec.Arbiter) && rec.ResponseStored {
			if body, err := calls.Body(id); err == nil {
				s := base64.StdEncoding.EncodeToString(body)
				view.Response = &s
			}
		}
		_ = json.NewEncoder(w).Encode(view)
	})
}

// CheckCallReceipt verifies r as the seller's signed receipt for the
// call paid by e: signed for the escrow's payee, naming this escrow,
// its payer and this network, and (given the invoice the seller's
// record holds) a request the escrow's terms commit to. What it says
// was answered is the caller's to weigh.
func CheckCallReceipt(ctx context.Context, keys wallet.AccountKeys, r *Receipt, network string, e escrow.Escrow, invoice string) error {
	if r == nil {
		return errors.New("receipt: none")
	}
	if err := r.VerifyWith(ctx, keys); err != nil {
		return err
	}
	for _, c := range []struct{ name, got, want string }{
		{"network", r.Network, network}, {"payTo", r.PayTo, e.Payee}, {"payer", r.Payer, e.Payer},
		{"scheme", r.Scheme, SchemeEscrow}, {"payment", r.Payment, strconv.FormatUint(e.Id, 10)},
	} {
		if c.got != c.want {
			return fmt.Errorf("receipt: %s is %q, not %q", c.name, c.got, c.want)
		}
	}
	if invoice != "" && CallTerms(invoice, r.Method, r.RequestHash) != e.Terms {
		return errors.New("receipt: it is for another request than the escrow's terms commit to")
	}
	return nil
}
