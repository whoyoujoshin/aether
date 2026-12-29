package paywall

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	txtypes "github.com/cosmos/cosmos-sdk/types/tx"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// The standard x402 v2 headers, for the exact scheme. The aether-*
// schemes keep x402 v1's X-PAYMENT and X-PAYMENT-RESPONSE.
const (
	HeaderPaymentRequired   = "PAYMENT-REQUIRED"
	HeaderPaymentSignature  = "PAYMENT-SIGNATURE"
	HeaderPaymentResponseV2 = "PAYMENT-RESPONSE"
)

// Settler verifies and settles exact payments: an *x402.Facilitator on
// the paywall's node.
type Settler interface {
	Settle(ctx context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) x402.SettleResponse
}

// ExactConfig offers the standard x402 v2 exact scheme (package x402): a
// buyer with any x402 v2 client, such as Coinbase's @x402/fetch with
// aether-chain-client's ExactAetherScheme, pays each request with a
// signed send of the price, which is settled before the request is
// served. Every 402 then also carries a PAYMENT-REQUIRED header.
type ExactConfig struct {
	Settler Settler
	// MaxTimeoutSeconds is what the requirement states (default 60).
	MaxTimeoutSeconds int
	// Service names this paywall in its settlement ids (ExactSettlementID):
	// a buyer's retry here settles under the same id and gets its claim's
	// outcome, while another paywall paid to the same address, under its
	// own Service, is refused the same payment. Paywalls sharing a payee
	// must share the Settler's claim store and have distinct Services.
	Service string
	// Redeemed, if set, records which exact payments have been served
	// instead of the paywall's Store: with durable settlements it must be
	// durable too (FileRedeemed), or a retry after a restart is served
	// again.
	Redeemed RedeemedStore
	// Sponsor, when Granter is set, advertises fee sponsorship on the
	// exact offer (extra.feeGranter and the caps). The Settler must be
	// configured with the same granter, or sponsored payments are refused.
	Sponsor x402.FeeSponsorship
}

// ExactSettlementID is the settlement id a paywall settles a payment
// under: one per (service, transaction), at most 64 bytes, so every retry
// of a request with that payment reuses it.
func ExactSettlementID(service, txHash string) string {
	sum := sha256.Sum256([]byte("aether-paywall-exact\x00" + service + "\x00" + txHash))
	return hex.EncodeToString(sum[:])
}

// exactState is the exact payments this paywall broadcast: only those may
// be served on a retry, once (one whose response failed, or whose block
// came after the request gave up). A transfer to payTo it didn't
// broadcast -- another scheme's payment, say -- is never accepted here.
type exactState struct {
	mu   sync.Mutex
	sent map[string]time.Time // tx hash → until when it may be redeemed
}

func (p *Paywall) exactNetwork() string { return x402.Network(p.cfg.Network) }

func (p *Paywall) exactRequirement() x402.PaymentRequirements {
	timeout := p.cfg.Exact.MaxTimeoutSeconds
	if timeout <= 0 {
		timeout = 60
	}
	extra := map[string]any{"symbol": p.cfg.Asset.Symbol, "decimals": p.cfg.Asset.Decimals}
	if p.cfg.Exact.Sponsor.Granter != "" {
		extra = p.cfg.Exact.Sponsor.ApplyExtra(extra)
	}
	return x402.PaymentRequirements{
		Scheme: x402.SchemeExact, Network: p.exactNetwork(),
		Amount: p.cfg.Price.String(), Asset: p.cfg.Asset.Denom, PayTo: p.cfg.PayTo,
		MaxTimeoutSeconds: timeout,
		Extra:             extra,
	}
}

// exactPaymentRequired is the PAYMENT-REQUIRED header for a 402: USDC
// on an EVM network, if offered, then the exact scheme on Aether. The EVM
// offer goes first because catalogs that list from a 402 (Coinbase's
// Bazaar validator) judge the first offer and refuse one on a network
// they don't know; x402 clients, ours included, pick whichever offer
// they can pay, wherever it is in the list.
func (p *Paywall) exactPaymentRequired(r *http.Request, code string) string {
	var accepts []x402.PaymentRequirements
	if p.cfg.EVM != nil {
		accepts = append(accepts, p.evmRequirement())
	}
	// The Aether offers also state the payee's bonds (bondinfo.go), in the
	// advertised copy only: what a payment is settled against is
	// exactRequirement itself. The EVM offer is never touched.
	if p.cfg.Exact != nil {
		accepts = append(accepts, p.withAetherExtra(p.exactRequirement()))
	}
	if p.cfg.Upto != nil {
		accepts = append(accepts, p.withAetherExtra(p.uptoRequirement()))
	}
	ext := p.extensions()
	if p.offerReceiptOn() {
		var offered []offerAccept
		for _, a := range accepts {
			offered = append(offered, offerAccept{scheme: a.Scheme, network: a.Network, asset: a.Asset, payTo: a.PayTo, amount: a.Amount})
		}
		until := p.cfg.Now().Add(p.cfg.InvoiceTTL).Unix()
		ext = mergeExtensions(ext, offerReceiptExtension(p.signedOffers(r, offered, until), nil))
	}
	h, _ := EncodeHeader(x402.PaymentRequired{
		X402Version: x402.Version,
		Error:       code,
		Resource:    p.resourceInfo(r),
		Accepts:     accepts,
		Extensions:  ext,
	})
	return h
}

// withAetherExtra is req with extra.aether stating the payee's bonds, when
// this paywall states them; req's own map is left as it is.
func (p *Paywall) withAetherExtra(req x402.PaymentRequirements) x402.PaymentRequirements {
	a := p.aetherExtra()
	if a == nil {
		return req
	}
	extra := make(map[string]any, len(req.Extra)+1)
	for k, v := range req.Extra {
		extra[k] = v
	}
	extra[AetherExtraKey] = a
	req.Extra = extra
	return req
}

// resourceInfo is the 402's resource: the URL and description, and the
// bazaar spec's service name, tags and icon when there is one.
func (p *Paywall) resourceInfo(r *http.Request) *x402.ResourceInfo {
	ri := &x402.ResourceInfo{URL: p.resourceURL(r), Description: p.cfg.Description, MimeType: p.cfg.MimeType}
	if b := p.cfg.Bazaar; b != nil {
		ri.ServiceName, ri.Tags, ri.IconURL = b.ServiceName, b.Tags, b.IconURL
	}
	return ri
}

// extensions are the 402's extensions: bazaar, if configured.
func (p *Paywall) extensions() map[string]any {
	if p.cfg.Bazaar == nil {
		return nil
	}
	ext, err := p.cfg.Bazaar.Extension()
	if err != nil {
		return nil // checked in New
	}
	return map[string]any{x402.BazaarExtension: ext}
}

func (p *Paywall) serveV2(w http.ResponseWriter, r *http.Request, header string, next http.Handler) {
	var pay x402.PaymentPayload
	if err := DecodeHeader(header, &pay); err != nil {
		p.paymentRequired(w, r, ErrInvalidPayment, "PAYMENT-SIGNATURE must be base64-encoded JSON", "")
		return
	}
	if pay.Accepted.Scheme == x402.SchemeUpto || (pay.Accepted.Scheme == "" && p.cfg.Upto != nil && p.cfg.Exact == nil && p.cfg.EVM == nil) {
		if p.cfg.Upto == nil {
			p.paymentRequired(w, r, x402.ReasonScheme, "this server does not offer upto", "")
			return
		}
		p.serveUpto(w, r, pay, next)
		return
	}
	p.serveExactDecoded(w, r, pay, next)
}

func (p *Paywall) serveExact(w http.ResponseWriter, r *http.Request, header string, next http.Handler) {
	var pay x402.PaymentPayload
	if err := DecodeHeader(header, &pay); err != nil {
		p.paymentRequired(w, r, ErrInvalidPayment, "PAYMENT-SIGNATURE must be base64-encoded JSON", "")
		return
	}
	p.serveExactDecoded(w, r, pay, next)
}

func (p *Paywall) serveExactDecoded(w http.ResponseWriter, r *http.Request, pay x402.PaymentPayload, next http.Handler) {
	if x402.IsEVMNetwork(pay.Accepted.Network) {
		if p.cfg.EVM == nil || pay.Accepted.Network != p.cfg.EVM.Network {
			p.paymentRequired(w, r, x402.ReasonNetwork, "this server doesn't accept payment on "+pay.Accepted.Network, "")
			return
		}
		p.serveEVM(w, r, pay, next)
		return
	}
	if p.cfg.Exact == nil {
		msg := "this server does not accept exact payments"
		if p.cfg.EVM != nil {
			msg = "this server accepts exact payments only on " + p.cfg.EVM.Network
		}
		p.paymentRequired(w, r, x402.ReasonNetwork, msg, "")
		return
	}
	// An exact payment carries no memo. The exact scheme never reads the
	// memo, and every other scheme here is keyed on it (aether-memo's
	// invoice hash, a prepaid deposit's "prepaid:<service>:<address>"):
	// a send settled here as an exact payment and carrying such a memo
	// would be accepted a second time there, at this paywall or at any
	// other paid to the same address.
	if exactTxMemo(pay) != "" {
		p.paymentRequired(w, r, x402.ReasonTransaction, "an exact payment's transaction must have an empty memo", "")
		return
	}
	// The whole body, before the payment is settled (held_body.go).
	if !p.holdBody(w, r) {
		return
	}
	req := p.exactRequirement()
	if hash := exactTxHash(pay); hash != "" {
		req = x402.WithSettlementID(req, ExactSettlementID(p.cfg.Exact.Service, hash))
	}
	s := p.cfg.Exact.Settler.Settle(r.Context(), pay, req)
	if broadcastHere(s) {
		p.noteExact(s.Transaction) // broadcast: from now on it may be redeemed here
	}
	if s.Success {
		p.serveExactPaid(w, r, next, s.Transaction, s.Payer)
		return
	}

	// Already on chain? Then it's a retry of a payment broadcast here.
	hash := exactTxHash(pay)
	if hash == "" || !p.sentExact(hash) {
		p.paymentRequired(w, r, s.ErrorReason, "payment not accepted: "+s.ErrorReason, "")
		return
	}
	detail, err := p.cfg.Lookup(hash)
	if errors.Is(err, wallet.ErrTransactionNotFound) {
		w.Header().Set("Retry-After", "10")
		p.paymentRequired(w, r, ErrNotConfirmed, "transaction "+hash+" is not in a block yet; retry shortly with the same PAYMENT-SIGNATURE", "")
		return
	}
	if err != nil {
		log.Printf("paywall: looking up %s: %v", hash, err)
		w.Header().Set("Retry-After", "10")
		http.Error(w, "could not reach the chain to verify payment; retry with the same PAYMENT-SIGNATURE", http.StatusServiceUnavailable)
		return
	}
	if detail.Code != 0 {
		p.paymentRequired(w, r, ErrPaymentFailed, "transaction "+hash+" failed on chain", "")
		return
	}
	paid, payer := p.received(detail)
	if paid.LT(p.cfg.Price) {
		p.paymentRequired(w, r, ErrInsufficient, fmt.Sprintf("paid %s to %s; the price is %s", p.both(paid), p.cfg.PayTo, p.both(p.cfg.Price)), "")
		return
	}
	p.serveExactPaid(w, r, next, hash, payer)
}

func (p *Paywall) serveExactPaid(w http.ResponseWriter, r *http.Request, next http.Handler, hash, payer string) {
	key := "exact:" + p.cfg.Exact.Service + ":" + hash
	store := p.store
	if p.cfg.Exact.Redeemed != nil {
		store = p.cfg.Exact.Redeemed
	}
	if p.cfg.Refunded != nil && p.cfg.Refunded(x402.SchemeExact, hash) {
		p.paymentRequired(w, r, ErrAlreadyRedeemed, "this payment has already been refunded", "")
		return
	}
	if !store.Redeem(key, p.cfg.Now().Add(p.cfg.InvoiceTTL)) {
		p.paymentRequired(w, r, ErrAlreadyRedeemed, "this payment has already been used for a response", "")
		return
	}
	// One transaction buys one response, at whichever paywall and under
	// whichever scheme: the memo scheme claims the same record, and so
	// does every other paywall sharing the store (served_tx.go).
	if !p.claimTx(hash) {
		store.Release(key)
		p.paymentRequired(w, r, ErrAlreadyRedeemed, "this transaction has already been used for a response", "")
		return
	}
	settlement, _ := EncodeHeader(x402.SettleResponse{Success: true, Payer: payer, Transaction: hash, Network: p.exactNetwork(), Amount: p.cfg.Price.String()})
	w.Header().Set(HeaderPaymentResponseV2, settlement)
	bought := paidRequest{scheme: x402.SchemeExact, payer: payer, payment: hash}
	if p.cfg.Receipts != nil {
		bought.body = readForReceipt(r)
	}
	if status := p.serveReceipted(w, r, next, bought); paymentUnserved(status) {
		// The server failed, or a mandate refused the payer: both records
		// go, so the same payment can be presented again.
		p.releaseTx(hash)
		store.Release(key)
	}
}

// broadcastHere reports a settlement in which this paywall's own broadcast
// reached the chain: settled, or accepted and not yet in a block when the
// settle gave up. A refusal never is, even if it names a hash: the same
// signed payment, sent to two paywalls with the same payee and price, is
// refused by the second ("already in the mempool", or its sequence used)
// because the first broadcast it, and only the first may serve it
// (GHSA-vwgw-c458-cm74).
func broadcastHere(s x402.SettleResponse) bool {
	if s.Transaction == "" {
		return false
	}
	switch {
	case s.Success:
		return true
	case s.ErrorReason == x402.ReasonTransactionState: // broadcast, no block before the timeout
		return true
	case s.ErrorReason == x402.ReasonUnexpectedSettle: // broadcast (or maybe), then the wait broke off
		return true
	}
	return false
}

func (p *Paywall) noteExact(hash string) {
	now := p.cfg.Now()
	p.exact.mu.Lock()
	defer p.exact.mu.Unlock()
	if p.exact.sent == nil {
		p.exact.sent = map[string]time.Time{}
	}
	for h, until := range p.exact.sent {
		if now.After(until) {
			delete(p.exact.sent, h)
		}
	}
	p.exact.sent[hash] = now.Add(p.cfg.InvoiceTTL)
}

func (p *Paywall) sentExact(hash string) bool {
	p.exact.mu.Lock()
	defer p.exact.mu.Unlock()
	until, ok := p.exact.sent[hash]
	return ok && !p.cfg.Now().After(until)
}

// exactTxHash is the hash of the transaction an exact payload carries, or
// "" if it carries none.
func exactTxHash(pay x402.PaymentPayload) string {
	var ep x402.ExactPayload
	if json.Unmarshal(pay.Payload, &ep) != nil {
		return ""
	}
	bz, err := base64.StdEncoding.DecodeString(ep.Transaction)
	if err != nil || len(bz) == 0 {
		return ""
	}
	return x402.TxHash(bz)
}

// exactTxMemo is the memo of the transaction an exact payload carries
// ("" if it carries none, or doesn't decode: the settler refuses that).
func exactTxMemo(pay x402.PaymentPayload) string {
	var ep x402.ExactPayload
	if json.Unmarshal(pay.Payload, &ep) != nil {
		return ""
	}
	bz, err := base64.StdEncoding.DecodeString(ep.Transaction)
	if err != nil {
		return ""
	}
	var raw txtypes.TxRaw
	var body txtypes.TxBody
	if raw.Unmarshal(bz) != nil || body.Unmarshal(raw.BodyBytes) != nil {
		return ""
	}
	return body.Memo
}

// Settlement is who paid for a request and with which transaction, from
// the settlement header the middleware set on w (any scheme).
func Settlement(h http.Header) (payer, tx string) {
	var s SettlementResponse
	if DecodeHeader(h.Get(HeaderPaymentResponse), &s) == nil {
		return s.Payer, s.Transaction
	}
	var v2 x402.SettleResponse
	if DecodeHeader(h.Get(HeaderPaymentResponseV2), &v2) == nil {
		return v2.Payer, v2.Transaction
	}
	return "", ""
}
