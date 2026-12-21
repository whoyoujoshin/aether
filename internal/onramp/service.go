package onramp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Service is the quote, order and fulfillment engine.
type Service struct {
	mu      sync.Mutex
	store   *Store
	chain   Chain
	prices  *PriceFeed
	base    BaseVerifier
	rails   *Rails
	quote   QuoteConfig
	caps    Caps
	payTo   string
	sandbox bool
	now     func() time.Time
	dust    int64
}

func NewService(store *Store, chain Chain, prices *PriceFeed, base BaseVerifier, rails *Rails, quote QuoteConfig, caps Caps, payTo string, sandbox bool) *Service {
	return &Service{
		store: store, chain: chain, prices: prices, base: base, rails: rails,
		quote: quote.withDefaults(), caps: caps.withDefaults(), payTo: payTo, sandbox: sandbox, now: time.Now,
	}
}

func (s *Service) QuoteUSD(ctx context.Context, address, label string, usd float64) (Quote, error) {
	if err := CheckAddress(address); err != nil {
		return Quote{}, err
	}
	cfg := s.quote
	if usd < cfg.MinUSD || usd > cfg.MaxUSD {
		return Quote{}, fmt.Errorf("%w: usd must be between %.2f and %.2f", ErrInvalidAmount, cfg.MinUSD, cfg.MaxUSD)
	}
	price, err := s.prices.Current(ctx)
	if err != nil {
		return Quote{}, err
	}
	if price.Stale && price.Source != "static" && time.Since(price.UpdatedAt) > 10*time.Minute {
		return Quote{}, ErrStalePrice
	}
	rat, err := parsePrice(price.USDCPerAETH)
	if err != nil {
		return Quote{}, err
	}
	s.mu.Lock()
	s.dust++
	dust := (s.dust % 999) + 1
	s.mu.Unlock()
	usdCents, pay, aeth, feeUSD, err := ComputeQuote(usd, rat, cfg.FeeBps, dust)
	if err != nil {
		return Quote{}, err
	}
	if aeth > cfg.PerOrderUAETH {
		return Quote{}, fmt.Errorf("%w: order exceeds the per-order cap", ErrCap)
	}
	treasury, err := s.chain.TreasuryUAETH(ctx)
	if err != nil {
		return Quote{}, err
	}
	if err := CheckCaps(s.caps, s.store, address, aeth, treasury, s.now()); err != nil {
		return Quote{}, err
	}
	exists, err := s.chain.AccountExists(ctx, address)
	if err != nil {
		return Quote{}, err
	}
	q := Quote{
		ID: newID("q"), Address: address, Label: strings.TrimSpace(label),
		USD: formatUSD(usdCents), USDCents: usdCents,
		USDC: formatUSDC(usdCents * (usdcMicros / 100)), USDCMicros: usdCents * (usdcMicros / 100),
		PayUSDCMicros: pay, AETH: formatAETH(aeth), AETHUaeth: aeth,
		Price: price.USDCPerAETH, FeeBps: cfg.FeeBps, FeeUSD: feeUSD, PriceSource: price.Source,
		ExpiresAt: s.now().Add(cfg.TTL).UTC(), AccountExists: exists, WillOpen: !exists,
	}
	if err := s.store.InsertQuote(q); err != nil {
		return Quote{}, err
	}
	return q, nil
}

func (s *Service) CreateOrder(ctx context.Context, quoteID, rail string) (Order, error) {
	q, err := s.store.GetQuote(quoteID)
	if err != nil {
		return Order{}, err
	}
	if s.now().After(q.ExpiresAt) {
		return Order{}, ErrQuoteExpired
	}
	if existing, err := s.store.GetOrderByQuote(quoteID); err == nil {
		return existing, nil
	}
	rail = strings.ToLower(strings.TrimSpace(rail))
	switch rail {
	case "base":
		if s.rails != nil && !s.rails.cfg.BaseReady() && !s.sandbox {
			return Order{}, ErrRailInactive
		}
	case "coinbase":
		if s.rails == nil || !s.rails.cfg.CoinbaseReady() {
			return Order{}, ErrRailInactive
		}
	case "stripe":
		if s.rails == nil || !s.rails.cfg.StripeReady() {
			return Order{}, ErrRailInactive
		}
	case "sandbox":
		if !s.sandbox {
			return Order{}, ErrSandboxOnly
		}
	default:
		return Order{}, fmt.Errorf("%w: rail must be base, coinbase, stripe or sandbox", ErrInvalidAmount)
	}
	now := s.now().UTC()
	o := Order{
		ID: newID("o"), QuoteID: q.ID, Address: q.Address, Label: q.Label, Rail: rail, State: StateQuoted,
		USDCents: q.USDCents, USDCMicros: q.USDCMicros, PayUSDCMicros: q.PayUSDCMicros, AETHUaeth: q.AETHUaeth,
		Price: q.Price, FeeBps: q.FeeBps, PriceSource: q.PriceSource, AccountExisted: q.AccountExists,
		PayTo: s.payTo, QuoteExpiresAt: q.ExpiresAt, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.InsertOrder(o); err != nil {
		if existing, gerr := s.store.GetOrderByQuote(quoteID); gerr == nil {
			return existing, nil
		}
		return Order{}, err
	}
	return o, nil
}

func (s *Service) SubmitBaseTx(ctx context.Context, orderID, txHash string) (Order, error) {
	o, err := s.store.GetOrder(orderID)
	if err != nil {
		return Order{}, err
	}
	if o.State != StateQuoted {
		return o, nil
	}
	pay, err := s.base.Verify(ctx, txHash, o.PayTo, o.PayUSDCMicros)
	if err != nil {
		return Order{}, err
	}
	if err := s.store.ClaimPayment(pay.TxHash, o.ID); err != nil {
		return Order{}, err
	}
	return s.fulfill(ctx, o, pay.TxHash, "")
}

func (s *Service) DetectPayment(ctx context.Context, orderID string) (Order, error) {
	o, err := s.store.GetOrder(orderID)
	if err != nil {
		return Order{}, err
	}
	if o.State != StateQuoted {
		return o, nil
	}
	pay, found, err := s.base.FindByAmount(ctx, o.PayTo, o.PayUSDCMicros)
	if err != nil || !found {
		return o, err
	}
	if err := s.store.ClaimPayment(pay.TxHash, o.ID); err != nil {
		return Order{}, err
	}
	return s.fulfill(ctx, o, pay.TxHash, "")
}

func (s *Service) SandboxPay(ctx context.Context, orderID string) (Order, error) {
	if !s.sandbox {
		return Order{}, ErrSandboxOnly
	}
	o, err := s.store.GetOrder(orderID)
	if err != nil {
		return Order{}, err
	}
	if o.State != StateQuoted {
		return o, nil
	}
	tx := "0x" + strings.ToLower(newID("sbx"))
	if sv, ok := s.base.(*SandboxVerifier); ok {
		sv.Record(BasePayment{TxHash: tx, From: "0xsandbox", To: o.PayTo, Amount: o.PayUSDCMicros})
	}
	if err := s.store.ClaimPayment(tx, o.ID); err != nil {
		return Order{}, err
	}
	return s.fulfill(ctx, o, tx, "sandbox")
}

func (s *Service) MarkPaid(ctx context.Context, orderID, providerRef, baseTx string) (Order, error) {
	o, err := s.store.GetOrder(orderID)
	if err != nil {
		return Order{}, err
	}
	if o.State != StateQuoted {
		return o, nil
	}
	if baseTx != "" {
		if pay, err := s.base.Verify(ctx, baseTx, o.PayTo, o.PayUSDCMicros); err == nil {
			if err := s.store.ClaimPayment(pay.TxHash, o.ID); err != nil {
				return Order{}, err
			}
			baseTx = pay.TxHash
		} else if !s.sandbox {
			// Fiat rails can confirm before the Base receipt is visible.
			// Keep the provider ref and wait for chain verification unless
			// this is sandbox, where the webhook is the payment.
			return s.store.Transition(o.ID, StateQuoted, StatePaymentDetected, Order{ProviderRef: providerRef, BaseTx: baseTx})
		}
	}
	return s.fulfill(ctx, o, baseTx, providerRef)
}

func (s *Service) fulfill(ctx context.Context, o Order, baseTx, providerRef string) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.store.GetOrder(o.ID)
	if err != nil {
		return Order{}, err
	}
	if cur.State == StateCompleted || cur.State == StateFailed || cur.State == StateRefundNeeded {
		return cur, nil
	}
	if cur.State == StateQuoted {
		cur, err = s.store.Transition(cur.ID, StateQuoted, StatePaymentDetected, Order{BaseTx: baseTx, ProviderRef: providerRef})
		if err != nil {
			cur, _ = s.store.GetOrder(o.ID)
			if cur.State == StateQuoted {
				return cur, err
			}
		}
	}
	treasury, err := s.chain.TreasuryUAETH(ctx)
	if err != nil {
		return s.fail(cur, err, true)
	}
	if err := CheckCaps(s.caps, s.store, cur.Address, 0, treasury+cur.AETHUaeth, s.now()); err != nil {
		// Caps were checked at quote time; a later trip still delivers
		// this paid order, but a reserve breach after payment needs a refund.
		if treasury < s.caps.ReserveUAETH {
			return s.fail(cur, err, true)
		}
	}
	exists, err := s.chain.AccountExists(ctx, cur.Address)
	if err != nil {
		return s.fail(cur, err, true)
	}
	if !exists {
		cur, err = s.store.Transition(cur.ID, cur.State, StateOpeningAccount, Order{})
		if err != nil && cur.State != StateOpeningAccount && cur.State != StateSendingAETH && cur.State != StateCompleted {
			return cur, err
		}
		openTx, err := s.chain.OpenAccount(ctx, cur.Address)
		if err != nil {
			return s.fail(cur, err, true)
		}
		cur, _ = s.store.Transition(cur.ID, StateOpeningAccount, StateOpeningAccount, Order{OpenTx: openTx, OpenedAccount: true})
		cur.OpenedAccount = true
		cur.OpenTx = openTx
	}
	from := cur.State
	if from != StateSendingAETH && from != StateCompleted {
		if from != StateOpeningAccount && from != StatePaymentDetected {
			from = cur.State
		}
		next, terr := s.store.Transition(cur.ID, from, StateSendingAETH, Order{OpenedAccount: cur.OpenedAccount, OpenTx: cur.OpenTx})
		if terr != nil {
			cur, _ = s.store.GetOrder(cur.ID)
		} else {
			cur = next
		}
	}
	if cur.AetherTx != "" && cur.State == StateCompleted {
		return cur, nil
	}
	tx, err := s.chain.SendAETH(ctx, cur.Address, cur.AETHUaeth, "onramp:"+cur.ID)
	if err != nil {
		return s.fail(cur, err, true)
	}
	done, err := s.store.Transition(cur.ID, StateSendingAETH, StateCompleted, Order{AetherTx: tx, OpenedAccount: cur.OpenedAccount || !cur.AccountExisted, OpenTx: cur.OpenTx, BaseTx: baseTx})
	if err != nil {
		cur, _ = s.store.GetOrder(cur.ID)
		if cur.State == StateCompleted {
			return cur, nil
		}
		return cur, err
	}
	return done, nil
}

func (s *Service) fail(o Order, cause error, refund bool) (Order, error) {
	state := StateFailed
	if refund {
		state = StateRefundNeeded
	}
	from := o.State
	out, err := s.store.Transition(o.ID, from, state, Order{FailReason: cause.Error()})
	if err != nil {
		return o, cause
	}
	return out, cause
}

func (s *Service) GetOrder(id string) (Order, error) { return s.store.GetOrder(id) }

func (s *Service) Status(ctx context.Context) (map[string]any, error) {
	price, perr := s.prices.Current(ctx)
	treasury, terr := s.chain.TreasuryUAETH(ctx)
	left, lerr := RemainingDay(s.caps, s.store, s.now())
	paused := false
	reason := ""
	if terr == nil && treasury < s.caps.ReserveUAETH {
		paused = true
		reason = "treasury below reserve"
	}
	if lerr == nil && left <= 0 {
		paused = true
		reason = "daily outflow cap reached"
	}
	rails := map[string]bool{
		"base":     s.sandbox || (s.rails != nil && s.rails.cfg.BaseReady()),
		"coinbase": s.rails != nil && s.rails.cfg.CoinbaseReady(),
		"stripe":   s.rails != nil && s.rails.cfg.StripeReady(),
		"sandbox":  s.sandbox,
	}
	out := map[string]any{
		"ok":                     terr == nil && perr == nil,
		"sandbox":                s.sandbox,
		"paused":                 paused,
		"pause_reason":           reason,
		"treasury_address":       s.chain.TreasuryAddress(),
		"treasury_aeth":          formatAETH(treasury),
		"treasury_uaeth":         treasury,
		"reserve_aeth":           formatAETH(s.caps.ReserveUAETH),
		"remaining_daily_aeth":   formatAETH(left),
		"remaining_daily_uaeth":  left,
		"per_order_cap_aeth":     formatAETH(s.caps.PerOrderUAETH),
		"quote_ttl_seconds":      int(s.quote.TTL.Seconds()),
		"fee_bps":                s.quote.FeeBps,
		"min_usd":                s.quote.MinUSD,
		"max_usd":                s.quote.MaxUSD,
		"rails":                  rails,
		"base_pay_to":            s.payTo,
		"price":                  price,
		"explorer":               "https://explorer.aethchain.org",
		"stripe_publishable_key": "",
	}
	if s.rails != nil {
		out["stripe_publishable_key"] = s.rails.cfg.StripePublishable
		out["base_network"] = s.rails.cfg.BaseNetwork
	}
	if perr != nil {
		out["price_error"] = perr.Error()
	}
	if terr != nil {
		out["treasury_error"] = terr.Error()
	}
	return out, nil
}

func newID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}
