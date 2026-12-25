package x402gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"cosmossdk.io/math"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// PayConfig is how the gateway verifies payments.
type PayConfig struct {
	ChainID     string
	DryRun      bool
	Lookup      func(hash string) (*wallet.TransactionDetail, error)
	AETH        paywall.Settler
	EVM         paywall.EVMFacilitator
	BaseNetwork string
	Now         func() time.Time
	// Upto, if set, also offers the opt-in x402 v2 upto scheme.
	Upto *paywall.UptoConfig
}

type paywallCache struct {
	mu    sync.Mutex
	items map[string]cachedPaywall
}

type cachedPaywall struct {
	updated time.Time
	pw      *paywall.Paywall
}

func (s *Server) paywallFor(ep Endpoint) (*paywall.Paywall, error) {
	s.pws.mu.Lock()
	defer s.pws.mu.Unlock()
	if c, ok := s.pws.items[ep.ID]; ok && c.updated.Equal(ep.UpdatedAt) {
		return c.pw, nil
	}
	pw, err := s.buildPaywall(ep)
	if err != nil {
		return nil, err
	}
	s.pws.items[ep.ID] = cachedPaywall{updated: ep.UpdatedAt, pw: pw}
	return pw, nil
}

func (s *Server) buildPaywall(ep Endpoint) (*paywall.Paywall, error) {
	lookup := s.pay.Lookup
	if lookup == nil {
		lookup = sandboxLookup
	}
	cfg := paywall.Config{
		PayTo:       ep.PayToAETH,
		Price:       math.NewInt(ep.PriceUAETH),
		Network:     s.pay.ChainID,
		Description: ep.Description,
		PublicURL:   strings.TrimRight(s.cfg.PublicURL, "/") + "/g/" + ep.Slug,
		Lookup:      lookup,
		Store:       s.store,
		Secret:      ep.InvoiceKey,
		Now:         s.pay.Now,
		AccountKeys: s.cfg.AccountKeys,
	}
	if s.cfg.Receipts != nil && ep.PayToAETH == s.cfg.ReceiptPayTo {
		cfg.Receipts = s.cfg.Receipts
	}
	if s.cfg.Refunds != nil {
		cfg.Refunded = s.cfg.Refunds.PaymentRefunded
	}
	if cfg.PayTo == "" {
		// Base-only endpoints still construct a paywall for the 402
		// envelope; AETH offers are omitted by using a dummy price only
		// when AETH is configured. Callers of buildPaywall require AETH.
		return nil, fmt.Errorf("AETH pay-to is required to build a paywall")
	}
	settler := s.pay.AETH
	if s.pay.DryRun {
		settler = sandboxSettler{}
	}
	if settler != nil {
		cfg.Exact = &paywall.ExactConfig{Settler: settler, Service: ep.Slug, Redeemed: s.store}
	}
	if s.pay.Upto != nil {
		cfg.Upto = s.pay.Upto
		cfg.AccountKeys = s.cfg.AccountKeys
	}
	if ep.PriceUSDC > 0 && ep.PayToBase != "" {
		fac := s.pay.EVM
		if s.pay.DryRun {
			fac = sandboxEVM{}
		}
		if fac == nil {
			return nil, fmt.Errorf("Base USDC payments need a facilitator")
		}
		net := s.pay.BaseNetwork
		if net == "" {
			net = x402.NetworkBase
		}
		cfg.EVM = &paywall.EVMConfig{
			Network:     net,
			PayTo:       ep.PayToBase,
			Price:       math.NewInt(ep.PriceUSDC),
			Facilitator: fac,
			Redeemed:    s.store,
		}
	}
	return paywall.New(cfg)
}

func (s *Server) paidHandler(ep Endpoint, next http.Handler) http.Handler {
	if s.pay.DryRun {
		return s.dryRunGate(ep, next)
	}
	if ep.PriceUAETH > 0 && ep.PayToAETH != "" {
		pw, err := s.paywallFor(ep)
		if err != nil {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "payment verifier unavailable", http.StatusServiceUnavailable)
			})
		}
		held := next
		if ep.PriceUSDC > 0 {
			held = s.budgetHeld(next)
		}
		return s.guardPaid(ep, pw.Middleware(held))
	}
	return s.baseOnlyGate(ep, next)
}

// guardPaid applies the same facilitator rate limit the Base-only gate
// uses, so a mixed-price endpoint cannot skip it by going through the paywall.
func (s *Server) guardPaid(ep Endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(paywall.HeaderPaymentSignature) != "" || r.Header.Get(paywall.HeaderPayment) != "" {
			if !s.facLimit.Allow("facilitator:"+callerIP(r), facRatePerMin) {
				w.Header().Set("Retry-After", "10")
				http.Error(w, "payment facilitator busy; retry shortly", http.StatusTooManyRequests)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// budgetHeld counts upstream bytes against the global held-response budget
// while the paywall holds a Base response until settlement.
func (s *Server) budgetHeld(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.held.full() {
			http.Error(w, "gateway busy holding paid responses; retry shortly", http.StatusServiceUnavailable)
			return
		}
		rec := &capture{ResponseWriter: w, status: http.StatusOK, header: http.Header{}, budget: &s.held}
		defer rec.release()
		next.ServeHTTP(rec, r)
		if rec.overflow {
			http.Error(w, "the response is too large to sell this way; nothing was charged", http.StatusBadGateway)
			return
		}
		rec.flush()
	})
}

func (s *Server) dryRunGate(ep Endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sig := r.Header.Get(paywall.HeaderPaymentSignature); sig != "" {
			if s.serveSandbox(w, r, ep, sig, next) {
				return
			}
		}
		if ep.PriceUAETH > 0 && ep.PayToAETH != "" {
			pw, err := s.paywallFor(ep)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			pw.Middleware(next).ServeHTTP(w, r)
			return
		}
		s.writeBase402(w, r, ep, paywall.ErrPaymentRequired, "this resource requires payment")
	})
}

func (s *Server) serveSandbox(w http.ResponseWriter, r *http.Request, ep Endpoint, sig string, next http.Handler) bool {
	var pay x402.PaymentPayload
	if err := paywall.DecodeHeader(sig, &pay); err != nil {
		return false
	}
	var sp SandboxPayload
	if err := json.Unmarshal(pay.Payload, &sp); err != nil || !sp.Sandbox || sp.ID == "" {
		return false
	}
	rail := sp.Rail
	if rail == "" {
		rail = RailAETH
		if ep.PriceUAETH == 0 {
			rail = RailBase
		}
	}
	id := "sandbox:" + ep.Slug + ":" + sp.ID
	if !s.store.Redeem(id, time.Now().Add(24*time.Hour)) {
		s.writeChallenge(w, r, ep, paywall.ErrAlreadyRedeemed, "this payment has already been used for a response")
		return true
	}
	payer := sp.Payer
	if payer == "" {
		payer = "sandbox"
	}
	amount := strconv.FormatInt(ep.PriceUAETH, 10)
	network := x402.Network(s.pay.ChainID)
	if rail == RailBase {
		amount = strconv.FormatInt(ep.PriceUSDC, 10)
		network = s.pay.BaseNetwork
		if network == "" {
			network = x402.NetworkBase
		}
	}
	settlement, _ := paywall.EncodeHeader(x402.SettleResponse{
		Success: true, Payer: payer, Transaction: "sandbox-" + sp.ID, Network: network, Amount: amount,
	})
	w.Header().Set(paywall.HeaderPaymentResponseV2, settlement)
	next.ServeHTTP(w, r)
	return true
}

func (s *Server) writeChallenge(w http.ResponseWriter, r *http.Request, ep Endpoint, code, message string) {
	if ep.PriceUAETH > 0 && ep.PayToAETH != "" {
		if pw, err := s.paywallFor(ep); err == nil {
			// Drop the payment headers so the paywall issues a fresh 402
			// instead of treating the replay as a new paid request.
			r2 := r.Clone(r.Context())
			r2.Header.Del(paywall.HeaderPayment)
			r2.Header.Del(paywall.HeaderPaymentSignature)
			pw.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(w, r2)
			return
		}
	}
	s.writeBase402(w, r, ep, code, message)
}

func (s *Server) baseOnlyGate(ep Endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sig := r.Header.Get(paywall.HeaderPaymentSignature)
		if sig == "" {
			s.writeBase402(w, r, ep, paywall.ErrPaymentRequired, "this resource costs "+paywall.FormatUSDC(math.NewInt(ep.PriceUSDC))+" USDC per request")
			return
		}
		var pay x402.PaymentPayload
		if err := paywall.DecodeHeader(sig, &pay); err != nil {
			s.writeBase402(w, r, ep, paywall.ErrInvalidPayment, "PAYMENT-SIGNATURE must be base64-encoded JSON")
			return
		}
		req := s.evmRequirement(ep)
		if pay.Accepted.Network != "" && pay.Accepted.Network != req.Network {
			s.writeBase402(w, r, ep, x402.ReasonNetwork, "this server accepts payment on "+req.Network)
			return
		}
		checked, reason := x402.CheckEVMExact(pay, req, s.now(), 30*time.Second)
		payer := strings.ToLower(checked.Authorization.From)
		if reason != "" {
			s.writeBase402(w, r, ep, reason, "payment not accepted: "+reason)
			return
		}
		// Catalogs index what the payment carries; send this gateway's
		// own resource, never what a buyer wrote.
		pay.Resource = &x402.ResourceInfo{URL: strings.TrimRight(s.cfg.PublicURL, "/") + "/g/" + ep.Slug, Description: ep.Description, ServiceName: ep.Title}
		delete(pay.Extensions, x402.BazaarExtension)
		fac := s.pay.EVM
		if fac == nil {
			http.Error(w, "payment facilitator unavailable", http.StatusServiceUnavailable)
			return
		}
		if !s.facLimit.Allow("facilitator:"+callerIP(r), facRatePerMin) {
			w.Header().Set("Retry-After", "10")
			http.Error(w, "payment facilitator busy; retry shortly", http.StatusTooManyRequests)
			return
		}
		v, err := fac.Verify(r.Context(), pay, req)
		if err != nil {
			w.Header().Set("Retry-After", "10")
			http.Error(w, "could not reach the payment facilitator; retry with the same PAYMENT-SIGNATURE", http.StatusServiceUnavailable)
			return
		}
		if !v.IsValid {
			s.writeBase402(w, r, ep, v.InvalidReason, "payment not accepted: "+v.InvalidReason)
			return
		}
		id := "evm:" + req.Network + ":" + strings.ToLower(checked.Authorization.From) + ":" + strings.ToLower(checked.Authorization.Nonce)
		before, _ := strconv.ParseInt(checked.Authorization.ValidBefore, 10, 64)
		if !s.store.Redeem(id, time.Unix(before, 0).Add(time.Hour)) {
			s.writeBase402(w, r, ep, paywall.ErrAlreadyRedeemed, "this payment has already been used for a response")
			return
		}
		keep := false
		defer func() {
			if !keep {
				s.store.Release(id)
			}
		}()
		if s.held.full() {
			http.Error(w, "gateway busy holding paid responses; retry shortly", http.StatusServiceUnavailable)
			return
		}
		rec := &capture{ResponseWriter: w, status: http.StatusOK, header: http.Header{}, budget: &s.held}
		defer rec.release()
		next.ServeHTTP(rec, r)
		if rec.overflow {
			http.Error(w, "the response is too large to sell this way; nothing was charged", http.StatusBadGateway)
			return
		}
		if rec.status >= 400 {
			rec.flush()
			return
		}
		if !s.facLimit.Allow("facilitator:"+callerIP(r), facRatePerMin) {
			w.Header().Set("Retry-After", "10")
			http.Error(w, "payment facilitator busy; retry shortly", http.StatusTooManyRequests)
			return
		}
		settled, err := fac.Settle(r.Context(), pay, req)
		if err != nil {
			keep = true
			http.Error(w, "the payment facilitator didn't answer; this payment won't be accepted again", http.StatusBadGateway)
			return
		}
		if settled.Transaction == "" {
			s.writeBase402(w, r, ep, settled.ErrorReason, "payment settled without a transaction hash")
			return
		}
		if !settled.Success && settled.ErrorReason != x402.SettlementPending {
			s.writeBase402(w, r, ep, settled.ErrorReason, "payment not settled: "+settled.ErrorReason)
			return
		}
		keep = true
		if settled.Payer == "" {
			settled.Payer = payer
		}
		if settled.Network == "" {
			settled.Network = req.Network
		}
		settled.Amount = req.Amount
		h, _ := paywall.EncodeHeader(settled)
		rec.header.Set(paywall.HeaderPaymentResponseV2, h)
		rec.flush()
	})
}

func (s *Server) evmRequirement(ep Endpoint) x402.PaymentRequirements {
	net := s.pay.BaseNetwork
	if net == "" {
		net = x402.NetworkBase
	}
	req, _ := x402.EVMRequirement(net, ep.PayToBase, strconv.FormatInt(ep.PriceUSDC, 10), 120)
	return req
}

func (s *Server) writeBase402(w http.ResponseWriter, r *http.Request, ep Endpoint, code, message string) {
	req := s.evmRequirement(ep)
	resource := strings.TrimRight(s.cfg.PublicURL, "/") + "/g/" + ep.Slug + r.URL.Path
	if s.cfg.PublicURL == "" {
		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		resource = scheme + "://" + r.Host + r.URL.Path
	}
	body := x402.PaymentRequired{
		X402Version: x402.Version,
		Error:       code,
		Resource:    &x402.ResourceInfo{URL: resource, Description: ep.Description, ServiceName: ep.Title},
		Accepts:     []x402.PaymentRequirements{req},
	}
	h, _ := paywall.EncodeHeader(body)
	w.Header().Set(paywall.HeaderPaymentRequired, h)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusPaymentRequired)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"x402Version": x402.Version,
		"error":       code,
		"message":     message,
		"accepts":     body.Accepts,
		"resource":    body.Resource,
	})
}

func (s *Server) now() time.Time {
	if s.pay.Now != nil {
		return s.pay.Now()
	}
	return time.Now()
}

// capture holds a Base-paid response until settlement succeeds, matching
// the paywall's EVM flow: a failed upstream costs the buyer nothing.
type heldBudget struct {
	mu   sync.Mutex
	used int64
	max  int64
}

func (b *heldBudget) full() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used >= b.max
}

func (b *heldBudget) acquire(n int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used+n > b.max {
		return false
	}
	b.used += n
	return true
}

func (b *heldBudget) release(n int64) {
	b.mu.Lock()
	b.used -= n
	if b.used < 0 {
		b.used = 0
	}
	b.mu.Unlock()
}

type capture struct {
	http.ResponseWriter
	header   http.Header
	status   int
	body     []byte
	wrote    bool
	held     int64
	budget   *heldBudget
	overflow bool
}

func (c *capture) release() {
	if c.budget != nil && c.held > 0 {
		c.budget.release(c.held)
		c.held = 0
	}
}

func (c *capture) Header() http.Header {
	if c.header == nil {
		c.header = http.Header{}
	}
	return c.header
}

func (c *capture) WriteHeader(status int) {
	if status >= 100 && status < 200 {
		return
	}
	if !c.wrote {
		c.status = status
		c.wrote = true
	}
}

func (c *capture) Write(b []byte) (int, error) {
	c.wrote = true
	if int64(len(c.body)+len(b)) > maxUpstreamResponse {
		c.overflow = true
		return 0, io.ErrUnexpectedEOF
	}
	if c.budget != nil && !c.budget.acquire(int64(len(b))) {
		c.overflow = true
		return 0, io.ErrUnexpectedEOF
	}
	c.held += int64(len(b))
	c.body = append(c.body, b...)
	return len(b), nil
}

func (c *capture) flush() {
	for k, vs := range c.header {
		c.ResponseWriter.Header()[k] = vs
	}
	c.ResponseWriter.WriteHeader(c.status)
	_, _ = c.ResponseWriter.Write(c.body)
}
