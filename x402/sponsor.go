package x402

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
)

// Optional fee sponsorship for the exact scheme (x/feegrant). A
// facilitator or paywall that sponsors fees names the granter in
// extra.feeGranter, with the per-transaction caps extra.maxFee (uaeth)
// and extra.maxGas. A client that understands those fields sets
// fee.granter; one that does not still pays its own fee, and a
// facilitator with sponsorship off still refuses any granter.
const (
	FeeGranterKey = "feeGranter"
	MaxFeeKey     = "maxFee"
	MaxGasKey     = "maxGas"

	DefaultSponsorMaxFeeUaeth    int64  = 1000
	DefaultSponsorMaxGas         uint64 = 400_000
	DefaultSponsorPerPayerPerMin        = 10
	DefaultSponsorBurst                 = 5
)

// FeeSponsorship is how a facilitator pays exact-scheme fees through
// x/feegrant. The zero value is off: the payer pays, and a transaction
// that names a granter is refused. The facilitator still holds no key:
// the granter is an address whose allowances an operator grants.
type FeeSponsorship struct {
	// Granter is the bech32 account that pays sponsored fees. Empty
	// turns sponsorship off.
	Granter string
	// MaxFeeUaeth is the largest fee a sponsored transaction may name.
	// Zero uses DefaultSponsorMaxFeeUaeth.
	MaxFeeUaeth int64
	// MaxGas is the largest gas limit a sponsored transaction may name.
	// Zero uses DefaultSponsorMaxGas.
	MaxGas uint64
	// PerPayerPerMin is how many distinct sponsored payments one payer
	// may make a minute. Zero uses DefaultSponsorPerPayerPerMin. A
	// negative value turns the per-payer limit off.
	PerPayerPerMin int
	// Burst is how many sponsored payments a payer may make at once
	// before PerPayerPerMin applies. Zero uses DefaultSponsorBurst.
	Burst int
}

// FeeGrantChain is a Chain that can say whether granter currently pays
// grantee's fees. A sponsoring facilitator that has one refuses a
// sponsored payment with no allowance, rather than broadcasting a
// transaction the chain will refuse.
type FeeGrantChain interface {
	HasFeeAllowance(ctx context.Context, granter, grantee string) (bool, error)
}

func (s FeeSponsorship) enabled() bool { return s.Granter != "" }

func (s FeeSponsorship) maxFee() int64 {
	if s.MaxFeeUaeth > 0 {
		return s.MaxFeeUaeth
	}
	return DefaultSponsorMaxFeeUaeth
}

func (s FeeSponsorship) maxGas() uint64 {
	if s.MaxGas > 0 {
		return s.MaxGas
	}
	return DefaultSponsorMaxGas
}

func (s FeeSponsorship) perMin() int {
	if s.PerPayerPerMin < 0 {
		return 0
	}
	if s.PerPayerPerMin > 0 {
		return s.PerPayerPerMin
	}
	return DefaultSponsorPerPayerPerMin
}

func (s FeeSponsorship) burst() int {
	if s.Burst > 0 {
		return s.Burst
	}
	return DefaultSponsorBurst
}

// Extra is the fee-sponsorship fields a sponsoring offer (or /supported
// kind) carries. Empty when sponsorship is off.
func (s FeeSponsorship) Extra() map[string]any {
	if !s.enabled() {
		return nil
	}
	return map[string]any{
		FeeGranterKey: s.Granter,
		MaxFeeKey:     strconv.FormatInt(s.maxFee(), 10),
		MaxGasKey:     strconv.FormatUint(s.maxGas(), 10),
	}
}

// ApplyExtra copies sponsorship fields into extra, leaving other keys.
func (s FeeSponsorship) ApplyExtra(extra map[string]any) map[string]any {
	if extra == nil {
		extra = map[string]any{}
	}
	for k, v := range s.Extra() {
		extra[k] = v
	}
	return extra
}

// FeeGranterOf is extra.feeGranter when it is a non-empty string.
func FeeGranterOf(req PaymentRequirements) string {
	return extraString(req.Extra, FeeGranterKey)
}

func extraString(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	s, _ := extra[key].(string)
	return s
}

func extraUint(extra map[string]any, key string) (uint64, bool) {
	if extra == nil {
		return 0, false
	}
	switch v := extra[key].(type) {
	case string:
		n, err := strconv.ParseUint(v, 10, 64)
		return n, err == nil
	case float64:
		if v < 0 || v != float64(uint64(v)) {
			return 0, false
		}
		return uint64(v), true
	case int:
		if v < 0 {
			return 0, false
		}
		return uint64(v), true
	case int64:
		if v < 0 {
			return 0, false
		}
		return uint64(v), true
	default:
		return 0, false
	}
}

// ParseFeeSponsorship validates a granter address and fills defaults.
// An empty granter is sponsorship off.
func ParseFeeSponsorship(granter string, maxFeeUaeth int64, maxGas uint64, perPayerPerMin, burst int) (FeeSponsorship, error) {
	s := FeeSponsorship{
		Granter:        granter,
		MaxFeeUaeth:    maxFeeUaeth,
		MaxGas:         maxGas,
		PerPayerPerMin: perPayerPerMin,
		Burst:          burst,
	}
	if granter == "" {
		if maxFeeUaeth != 0 || maxGas != 0 || perPayerPerMin != 0 || burst != 0 {
			return FeeSponsorship{}, fmt.Errorf("fee sponsorship flags need --fee-granter")
		}
		return FeeSponsorship{}, nil
	}
	if _, err := sdk.AccAddressFromBech32(granter); err != nil {
		return FeeSponsorship{}, fmt.Errorf("fee granter %q: %w", granter, err)
	}
	if maxFeeUaeth < 0 {
		return FeeSponsorship{}, fmt.Errorf("max fee must be positive")
	}
	return s, nil
}

// checkFee is verification step 6, including optional sponsorship.
func (f *Facilitator) checkFee(ctx context.Context, fee *txtypes.Fee, payer string, req, accepted PaymentRequirements) string {
	if fee == nil {
		return ReasonFee
	}
	if fee.Payer != "" && fee.Payer != payer {
		return ReasonFee
	}
	if fee.Granter == "" {
		return ""
	}
	// A granter is accepted only when this facilitator sponsors that
	// address and the offer named it. Anything else fails closed.
	if !f.Sponsor.enabled() || fee.Granter != f.Sponsor.Granter {
		return ReasonFee
	}
	if FeeGranterOf(req) != f.Sponsor.Granter || FeeGranterOf(accepted) != f.Sponsor.Granter {
		return ReasonFee
	}
	if fee.GasLimit == 0 || fee.GasLimit > f.Sponsor.maxGas() {
		return ReasonGas
	}
	if !sponsoredFeeWithin(fee, f.Sponsor.maxFee()) {
		return ReasonFee
	}
	if cap, ok := extraUint(req.Extra, MaxFeeKey); ok && feeAmountUaeth(fee) > cap {
		return ReasonFee
	}
	if cap, ok := extraUint(req.Extra, MaxGasKey); ok && fee.GasLimit > cap {
		return ReasonGas
	}
	if gc, ok := f.Chain.(FeeGrantChain); ok {
		has, err := gc.HasFeeAllowance(ctx, fee.Granter, payer)
		if err != nil {
			return ReasonUnexpectedVerify
		}
		if !has {
			return ReasonFee
		}
	}
	return ""
}

func sponsoredFeeWithin(fee *txtypes.Fee, maxFee int64) bool {
	if fee.Amount.IsZero() {
		return true
	}
	if len(fee.Amount) != 1 || fee.Amount[0].Denom != "uaeth" {
		return false
	}
	return fee.Amount[0].Amount.IsPositive() && fee.Amount[0].Amount.LTE(math.NewInt(maxFee))
}

func feeAmountUaeth(fee *txtypes.Fee) uint64 {
	if fee == nil || len(fee.Amount) != 1 || fee.Amount[0].Denom != "uaeth" {
		return 0
	}
	if !fee.Amount[0].Amount.IsUint64() {
		return ^uint64(0)
	}
	return fee.Amount[0].Amount.Uint64()
}

// sponsorLimiter counts distinct sponsored payments per payer. Verify
// and settle of the same transaction count once.
type sponsorLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	perMin  float64
	burst   float64
	buckets map[string]*sponsorBucket
}

type sponsorBucket struct {
	tokens float64
	last   time.Time
	seen   map[string]time.Time
}

func (f *Facilitator) sponsorAllow(payer, txHash string) bool {
	if !f.Sponsor.enabled() || f.Sponsor.perMin() <= 0 {
		return true
	}
	f.sponsorOnce.Do(func() {
		f.sponsorLim = &sponsorLimiter{
			now:     time.Now,
			perMin:  float64(f.Sponsor.perMin()),
			burst:   float64(f.Sponsor.burst()),
			buckets: map[string]*sponsorBucket{},
		}
	})
	return f.sponsorLim.allow(payer, txHash)
}

func (l *sponsorLimiter) allow(payer, txHash string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[payer]
	if b == nil {
		b = &sponsorBucket{tokens: l.burst, last: now, seen: map[string]time.Time{}}
		l.buckets[payer] = b
	}
	for h, at := range b.seen {
		if now.Sub(at) > 2*time.Minute {
			delete(b.seen, h)
		}
	}
	if _, ok := b.seen[txHash]; ok {
		return true
	}
	b.tokens += now.Sub(b.last).Seconds() * l.perMin / 60
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	b.seen[txHash] = now
	return true
}
