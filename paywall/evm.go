package paywall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/x402"
)

// EVMFacilitator verifies and settles EVM exact payments: an
// *x402.RemoteFacilitator (Coinbase's on Base, or the x402 project's
// free one on Base Sepolia).
type EVMFacilitator interface {
	Verify(ctx context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) (x402.VerifyResponse, error)
	Settle(ctx context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) (x402.SettleResponse, error)
}

// EVMConfig also offers the standard x402 v2 exact scheme in USDC on an
// EVM network (Base), beside the paywall's own asset: an agent with USDC
// on Base buys with any x402 client and holds no AETH. The payment is an
// EIP-3009 authorization the facilitator submits; as the spec's default
// payment flow has it, the paywall verifies it, serves the request, and
// settles only if the response succeeded (a failed request costs the
// buyer nothing).
type EVMConfig struct {
	Network     string   // x402.NetworkBase or x402.NetworkBaseSepolia
	PayTo       string   // 0x address that receives the USDC
	Price       math.Int // per request, in USDC's base unit (6 decimals)
	Facilitator EVMFacilitator
	// MaxTimeoutSeconds is how long a payer's authorization must stay
	// valid, as the requirement states (default 120: the request is
	// served before it is settled).
	MaxTimeoutSeconds int
	// ERC8004, if set, names the seller's ERC-8004 agent in the offer's
	// extra.erc8004, for payee checks (ERC-8478): payTo should be that
	// agent's agentWallet.
	ERC8004 *x402.ERC8004Agent
	// Redeemed records which authorizations were used for a response.
	// Paywalls paid to the same PayTo should share a durable one
	// (FileRedeemed), so one authorization buys one response among them;
	// nil uses the paywall's Store.
	Redeemed RedeemedStore
	// SettleFirst settles the authorization before the upstream is called,
	// for an upstream whose work is the product whether or not the buyer
	// ever reads the response (a notarization, a ruling, a model call).
	// Served first, such an upstream has done its work by the time
	// settlement fails, and a buyer can make it fail at will after the
	// verify passed: move the USDC away, cancel the authorization, or use
	// its nonce elsewhere. The cost: a request the upstream then refuses
	// or fails has been paid for, so offer a free check of the request
	// (as the arbiter's /check) beside it.
	SettleFirst bool
}

// evmMinValidity is how long an authorization must still be valid when it
// arrives: the request is served and then settled within it.
const evmMinValidity = 30 * time.Second

// maxEVMResponse bounds a response held back until its payment settles.
const maxEVMResponse = 32 << 20

func (c *EVMConfig) check() error {
	if _, ok := x402.EVMUSDC(c.Network); !ok {
		return fmt.Errorf("no USDC known on network %q (want %s or %s)", c.Network, x402.NetworkBase, x402.NetworkBaseSepolia)
	}
	if !x402.ValidEVMAddress(c.PayTo) {
		return fmt.Errorf("invalid EVM payTo %q: want 0x and 40 hex digits", c.PayTo)
	}
	if c.Price.IsNil() || !c.Price.IsPositive() || !c.Price.IsUint64() {
		return errors.New("the EVM price must be a positive amount")
	}
	if c.Facilitator == nil {
		return errors.New("EVM payments need a facilitator")
	}
	return nil
}

func (p *Paywall) evmRequirement() x402.PaymentRequirements {
	timeout := p.cfg.EVM.MaxTimeoutSeconds
	if timeout <= 0 {
		timeout = 120
	}
	req, _ := x402.EVMRequirement(p.cfg.EVM.Network, p.cfg.EVM.PayTo, p.cfg.EVM.Price.String(), timeout)
	if a := p.cfg.EVM.ERC8004; a != nil {
		req.Extra["erc8004"] = a.Extra()
	}
	return req
}

// FormatUSDC renders USDC base units (6 decimals) as a decimal without
// trailing zeros: 1000 -> "0.001".
func FormatUSDC(units math.Int) string {
	million := math.NewInt(1_000_000)
	q, r := units.Quo(million), units.Mod(million)
	if r.IsZero() {
		return q.String()
	}
	frac := r.String()
	frac = strings.Repeat("0", 6-len(frac)) + frac
	return q.String() + "." + strings.TrimRight(frac, "0")
}

// ParseUSDC reads a decimal USDC amount ("0.001", "1.5", optionally
// followed by "USDC") into base units (6 decimals).
func ParseUSDC(s string) (math.Int, error) {
	t := strings.TrimSpace(s)
	if u := strings.ToUpper(t); strings.HasSuffix(u, "USDC") {
		t = strings.TrimSpace(t[:len(t)-4])
	}
	whole, frac, _ := strings.Cut(t, ".")
	if whole == "" {
		whole = "0"
	}
	if len(frac) > 6 {
		return math.Int{}, fmt.Errorf("USDC amount %q has more than 6 decimal places", s)
	}
	digits := whole + frac + strings.Repeat("0", 6-len(frac))
	for _, c := range digits {
		if c < '0' || c > '9' {
			return math.Int{}, fmt.Errorf("invalid USDC amount %q: write e.g. 0.001", s)
		}
	}
	v, ok := new(big.Int).SetString(digits, 10)
	if !ok || v.Sign() <= 0 || v.BitLen() > 63 {
		return math.Int{}, fmt.Errorf("USDC amount %q must be positive", s)
	}
	return math.NewIntFromBigInt(v), nil
}

// evmPaymentID names a payment in the redeemed store: the
// network, the payer and its authorization's nonce, which the token
// contract lets be used once.
func evmPaymentID(network string, a x402.EVMAuthorization) string {
	return network + ":" + strings.ToLower(a.From) + ":" + strings.ToLower(a.Nonce)
}

func (p *Paywall) serveEVM(w http.ResponseWriter, r *http.Request, pay x402.PaymentPayload, next http.Handler) {
	c := p.cfg.EVM
	req := p.evmRequirement()
	ep, reason := x402.CheckEVMExact(pay, req, p.cfg.Now(), evmMinValidity)
	payer := strings.ToLower(ep.Authorization.From)
	if reason != "" {
		logEVM(req, payer, "refused: "+reason)
		p.paymentRequired(w, r, reason, "payment not accepted: "+reason, "")
		return
	}
	// The whole body, before the facilitator or the upstream is called
	// (held_body.go).
	if !p.holdBody(w, r) {
		return
	}
	// The facilitator catalogs what the payment carries (the bazaar
	// extension), and the buyer only echoes it: send this paywall's own
	// resource and description, never what a buyer wrote.
	pay.Resource = p.resourceInfo(r)
	if ext := p.extensions(); ext != nil {
		pay.Extensions = ext
	} else {
		delete(pay.Extensions, x402.BazaarExtension)
	}
	v, err := c.Facilitator.Verify(r.Context(), pay, req)
	if err != nil {
		logEVM(req, payer, fmt.Sprintf("not verified, facilitator unreachable: %v", err))
		w.Header().Set("Retry-After", "10")
		http.Error(w, "could not reach the payment facilitator; retry with the same PAYMENT-SIGNATURE", http.StatusServiceUnavailable)
		return
	}
	if !v.IsValid {
		logEVM(req, payer, "refused by the facilitator: "+v.InvalidReason)
		p.paymentRequired(w, r, v.InvalidReason, "payment not accepted: "+v.InvalidReason, "")
		return
	}

	// One response per authorization, even while it is being settled.
	id := evmPaymentID(req.Network, ep.Authorization)
	store := p.store
	if c.Redeemed != nil {
		store = c.Redeemed
	}
	before, _ := strconv.ParseInt(ep.Authorization.ValidBefore, 10, 64)
	if !store.Redeem("evm:"+id, x402.EVMRedeemedUntil(before)) {
		logEVM(req, payer, "refused: authorization already used")
		p.paymentRequired(w, r, ErrAlreadyRedeemed, "this payment has already been used for a response", "")
		return
	}
	keep := false
	defer func() {
		if !keep {
			store.Release("evm:" + id) // not settled: the same authorization may be used again
		}
	}()

	// From here the buyer hanging up changes nothing: the upstream's own
	// answer decides, and a served request is settled (paidContext).
	r, done := paidContext(r)
	defer done()

	// settle asks the facilitator once and reports whether the payment
	// counts as made; if not, it has answered the buyer.
	settle := func() (x402.SettleResponse, bool) {
		s, err := c.Facilitator.Settle(r.Context(), pay, req)
		switch {
		case err != nil:
			// The answer was lost, so the authorization may have been used:
			// it is never accepted here again, and the response isn't served.
			keep = true
			logEVM(req, payer, fmt.Sprintf("not served, settle answer lost (authorization retired): %v", err))
			http.Error(w, "the payment facilitator didn't answer; this payment won't be accepted again, so sign a new one if it didn't settle", http.StatusBadGateway)
			return s, false
		case s.Success:
			keep = true
			logEVM(req, payer, "settled in "+s.Transaction)
		case s.ErrorReason == x402.SettlementPending && s.Transaction != "":
			// Broadcast; it may still confirm (the spec's non-terminal case).
			// Served: a buyer who paid isn't left without the response.
			keep = true
			logEVM(req, payer, "settlement pending in "+s.Transaction+"; served")
		default:
			logEVM(req, payer, "not settled: "+s.ErrorReason)
			p.paymentRequired(w, r, s.ErrorReason, "payment not settled: "+s.ErrorReason, "")
			return s, false
		}
		if s.Payer == "" {
			s.Payer = payer
		}
		if s.Network == "" {
			s.Network = req.Network
		}
		s.Amount = req.Amount
		return s, true
	}

	if c.SettleFirst {
		// The upstream's work is the product: paid for before it starts.
		s, ok := settle()
		if !ok {
			return
		}
		settlement, _ := EncodeHeader(s)
		w.Header().Set(HeaderPaymentResponseV2, settlement)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if rec.status >= 400 {
			logEVM(req, payer, fmt.Sprintf("charged (settled first), upstream answered %d", rec.status))
		}
		return
	}

	if p.cfg.Promise != nil {
		// The held answer is checked against the promise below, so it has
		// to arrive as the bytes the promise is about, not compressed.
		r.Header.Del("Accept-Encoding")
	}
	buf := &heldResponse{header: http.Header{}, status: http.StatusOK}
	// Payer(w) names who pays while the upstream runs; the header is
	// replaced by the settlement's, or removed if nothing settles.
	provisional, _ := EncodeHeader(x402.SettleResponse{Payer: payer, Network: req.Network, Amount: req.Amount})
	buf.header.Set(HeaderPaymentResponseV2, provisional)
	// No receipt: receipts state an Aether payment (network, payee and
	// amount in the paywall's asset), which this isn't.
	rec := &statusRecorder{ResponseWriter: buf, status: http.StatusOK}
	next.ServeHTTP(rec, r)
	status := rec.status
	if buf.overflow {
		logEVM(req, payer, "not charged: response too large to hold")
		http.Error(w, "the response is too large to sell this way; nothing was charged", http.StatusBadGateway)
		return
	}
	if status >= 400 {
		logEVM(req, payer, fmt.Sprintf("not charged: upstream answered %d", status))
		buf.header.Del(HeaderPaymentResponseV2)
		buf.writeTo(w) // the request failed: nothing is settled, nothing charged
		return
	}

	if c := p.cfg.Promise; c != nil {
		// The promise is in the Base offer too (signedOffers): an answer
		// that breaks it is answered 502 promise_broken and never settled,
		// so the same authorization buys a good answer later.
		if broken := c.CheckAnswer(status, buf.body.Bytes(), p.cfg.Now()); broken != nil {
			logEVM(req, payer, "not charged: the upstream's answer broke this service's promise ("+broken.Detail+")")
			log.Printf("paywall: the upstream's answer to %s %s paid on %s by %s broke this service's promise (%s): answered 502 in its place, nothing settled", r.Method, r.URL.Path, req.Network, payer, broken.Detail)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write(promiseBrokenBody(broken))
			return
		}
	}

	s, ok := settle()
	if !ok {
		return
	}
	settlement, _ := EncodeHeader(s)
	buf.header.Set(HeaderPaymentResponseV2, settlement)
	p.attachOfferReceipt(buf.header, r, paidRequest{scheme: "exact", network: req.Network, payer: s.Payer, payment: s.Transaction}, status)
	buf.writeTo(w)
}

// logEVM writes one line per EVM payment the paywall was shown: who paid,
// how much, and what became of it (settled with its transaction, not
// charged, refused), so an operator can tell from the log alone that a
// failed request cost the buyer nothing. Nothing secret is in it: the
// payer's address and the transaction are public on chain.
func logEVM(req x402.PaymentRequirements, payer, outcome string) {
	if payer == "" {
		payer = "unknown payer"
	}
	amount := req.Amount
	if a, ok := math.NewIntFromString(req.Amount); ok {
		amount = FormatUSDC(a) + " USDC"
	}
	log.Printf("paywall: %s payment of %s from %s: %s", req.Network, amount, payer, outcome)
}

// heldResponse keeps a response until its payment has settled.
type heldResponse struct {
	header      http.Header
	status      int
	wroteHeader bool
	body        bytes.Buffer
	overflow    bool
}

func (h *heldResponse) Header() http.Header { return h.header }

func (h *heldResponse) WriteHeader(code int) {
	if !h.wroteHeader {
		h.status, h.wroteHeader = code, true
	}
}

func (h *heldResponse) Write(b []byte) (int, error) {
	h.wroteHeader = true
	if h.body.Len()+len(b) > maxEVMResponse {
		h.overflow = true
		return 0, errors.New("paywall: response too large to hold until settlement")
	}
	return h.body.Write(b)
}

func (h *heldResponse) writeTo(w http.ResponseWriter) {
	for k, vs := range h.header {
		w.Header()[k] = vs
	}
	w.WriteHeader(h.status)
	_, _ = w.Write(h.body.Bytes())
}
