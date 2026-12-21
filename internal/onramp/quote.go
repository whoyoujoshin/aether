package onramp

import (
	"fmt"
	"math/big"
	"time"
)

const (
	uaethPerAETH    = 1_000_000
	usdcMicros      = 1_000_000
	defaultFeeBps   = 150
	defaultQuoteTTL = 5 * time.Minute
)

// QuoteConfig is the live quote engine's knobs.
type QuoteConfig struct {
	FeeBps        int
	MinUSD        float64
	MaxUSD        float64
	TTL           time.Duration
	PerOrderUAETH int64
}

func (c QuoteConfig) withDefaults() QuoteConfig {
	if c.FeeBps < 0 {
		c.FeeBps = 0
	}
	if c.FeeBps > 5_000 {
		c.FeeBps = 5_000
	}
	if c.MinUSD <= 0 {
		c.MinUSD = 5
	}
	if c.MaxUSD <= 0 {
		c.MaxUSD = 500
	}
	if c.TTL <= 0 {
		c.TTL = defaultQuoteTTL
	}
	if c.PerOrderUAETH <= 0 {
		c.PerOrderUAETH = 150_000 * uaethPerAETH
	}
	return c
}

// Quote is a locked USDC → AETH conversion.
type Quote struct {
	ID            string    `json:"id"`
	Address       string    `json:"address"`
	Label         string    `json:"label,omitempty"`
	USD           string    `json:"usd"`
	USDCents      int64     `json:"usd_cents"`
	USDC          string    `json:"usdc"`
	USDCMicros    int64     `json:"usdc_micros"`
	PayUSDCMicros int64     `json:"pay_usdc_micros"`
	AETH          string    `json:"aeth"`
	AETHUaeth     int64     `json:"aeth_uaeth"`
	Price         string    `json:"price_usdc_per_aeth"`
	FeeBps        int       `json:"fee_bps"`
	FeeUSD        string    `json:"fee_usd"`
	PriceSource   string    `json:"price_source"`
	ExpiresAt     time.Time `json:"expires_at"`
	AccountExists bool      `json:"account_exists"`
	WillOpen      bool      `json:"will_open_account"`
}

// ComputeQuote converts a USD amount at priceUSDCPerAETH, taking feeBps.
// uniqueDust is added to the USDC the payer must send so two open orders
// never share an amount (automatic Base detection).
func ComputeQuote(usd float64, priceUSDCPerAETH *big.Rat, feeBps int, uniqueDust int64) (usdCents, usdcPay, aethUaeth int64, feeUSD string, err error) {
	if usd <= 0 || priceUSDCPerAETH == nil || priceUSDCPerAETH.Sign() <= 0 {
		return 0, 0, 0, "", ErrInvalidAmount
	}
	if feeBps < 0 || feeBps > 5_000 {
		return 0, 0, 0, "", fmt.Errorf("%w: fee_bps", ErrInvalidAmount)
	}
	usdCents = int64(usd*100 + 0.5)
	if usdCents <= 0 {
		return 0, 0, 0, "", ErrInvalidAmount
	}
	usdRat := new(big.Rat).SetFrac(big.NewInt(usdCents), big.NewInt(100))
	feeRat := new(big.Rat).SetFrac(big.NewInt(int64(feeBps)), big.NewInt(10_000))
	feeAmt := new(big.Rat).Mul(usdRat, feeRat)
	net := new(big.Rat).Sub(usdRat, feeAmt)
	if net.Sign() <= 0 {
		return 0, 0, 0, "", ErrInvalidAmount
	}
	aeth := new(big.Rat).Quo(net, priceUSDCPerAETH)
	aethUaethRat := new(big.Rat).Mul(aeth, big.NewRat(uaethPerAETH, 1))
	aethUaeth = ratFloor(aethUaethRat)
	if aethUaeth <= 0 {
		return 0, 0, 0, "", fmt.Errorf("%w: amount too small at this price", ErrInvalidAmount)
	}
	usdcPay = usdCents * (usdcMicros / 100)
	if uniqueDust < 0 {
		uniqueDust = 0
	}
	if uniqueDust > 999 {
		uniqueDust = uniqueDust % 1000
	}
	usdcPay += uniqueDust
	return usdCents, usdcPay, aethUaeth, feeAmt.FloatString(2), nil
}

func ratFloor(r *big.Rat) int64 {
	n := new(big.Int).Quo(r.Num(), r.Denom())
	if !n.IsInt64() {
		return 0
	}
	return n.Int64()
}

func formatAETH(uaeth int64) string {
	return new(big.Rat).SetFrac(big.NewInt(uaeth), big.NewInt(uaethPerAETH)).FloatString(6)
}

func formatUSDC(micros int64) string {
	return new(big.Rat).SetFrac(big.NewInt(micros), big.NewInt(usdcMicros)).FloatString(6)
}

func parsePrice(s string) (*big.Rat, error) {
	r, ok := new(big.Rat).SetString(s)
	if !ok || r.Sign() <= 0 {
		return nil, fmt.Errorf("%w: unreadable price %q", ErrStalePrice, s)
	}
	return r, nil
}
