package directory

import (
	"context"
	"encoding/hex"
	"errors"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

// Payments on Base. A service may also take USDC on Base (x402 exact,
// EIP-3009): its manifest's offers name a 0x payee and a price. Those
// payments never touch Aether, so Stats can't see them; BaseStats counts
// them from USDC Transfer logs on Base.
//
// What is counted: a transfer of Base USDC to the offer's payee, in the
// window, whose amount is exactly one of the listing's Base prices. That
// is weaker than Stats in three ways, and callers should say so:
//
//   - The Base payee is the manifest's claim. The Aether payee is proven
//     (it announced the listing); nothing proves the 0x address is the
//     seller's, so a listing can name somebody else's busy address and
//     price and show their sales.
//   - Nothing in a transfer names the service. Two listings with the same
//     Base payee and the same price each get every such transfer
//     (SharedPrice): the counts are attributed to all of them, not split,
//     because any split would be invented.
//   - Like Stats, it can be manufactured: a seller can pay itself, here
//     for Base's gas and nothing more.

// BaseNetwork is Base mainnet, the only EVM network counted.
const BaseNetwork = x402.NetworkBase

// BaseRecent is how many of a listing's newest Base payments are named.
const BaseRecent = 10

// BaseReadBudget bounds how long one directory refresh waits for Base. A
// read that takes longer goes on in the background (the reader's own
// budget bounds it) and the listing says Base is unavailable until then.
const BaseReadBudget = 8 * time.Second

// MaxBasePayees is how many distinct Base payees one refresh reads.
// Listing costs only a fee, so without a cap anyone could have the
// directory follow any number of addresses. The oldest listings go first.
const MaxBasePayees = 32

// BasePayment is one counted transfer.
type BasePayment struct {
	TxHash string `json:"txHash"`
	Block  uint64 `json:"block"`
	Payer  string `json:"payer"`
	Amount string `json:"amount"` // USDC base units (6 decimals)
}

// BaseStats summarizes USDC payments on Base attributed to a service.
type BaseStats struct {
	Network string   `json:"network"` // CAIP-2: eip155:8453
	Asset   string   `json:"asset"`   // the USDC contract
	PayTo   string   `json:"payTo"`   // the manifest's claim, not verified
	Prices  []string `json:"prices"`  // the listing's Base prices, in base units

	// Unavailable is set when Base couldn't be read: the counts below are
	// then unknown, not zero. Problem says why.
	Unavailable bool   `json:"unavailable,omitempty"`
	Problem     string `json:"problem,omitempty"`

	// The Base blocks the counts cover. Partial is set when that is less
	// than the whole window (WindowBlocks under erc8004.BaseWindow).
	FromBlock    uint64 `json:"fromBlock,omitempty"`
	ToBlock      uint64 `json:"toBlock,omitempty"`
	WindowBlocks uint64 `json:"windowBlocks,omitempty"`
	Partial      bool   `json:"partial,omitempty"`

	Payments int    `json:"payments"`
	Payers   int    `json:"payers"` // distinct paying addresses
	Volume   string `json:"volume"` // USDC base units

	// SharedPayee: another listing names the same Base payee.
	// SharedPrice: one does at one of the same prices, so the transfers
	// at that price are counted for each of them.
	SharedPayee bool `json:"sharedPayee,omitempty"`
	SharedPrice bool `json:"sharedPrice,omitempty"`

	// Recent names the newest counted transfers, newest first.
	Recent []BasePayment `json:"recent,omitempty"`
}

// BaseOffer is a listing's Base USDC offer, as counted.
type BaseOffer struct {
	PayTo  string     // lower-case 0x address
	Prices []*big.Int // USDC base units, ascending, distinct
}

// BaseOfferOf returns the Base USDC exact offers of a manifest that pay
// its first Base payee, or false if it has none. An offer on another
// network, in another token, with a malformed payee or a price that isn't
// a positive whole number of base units is not counted.
func BaseOfferOf(m paywall.Manifest) (BaseOffer, bool) {
	usdc, _ := x402.EVMUSDC(BaseNetwork)
	var o BaseOffer
	for _, mo := range m.Offers {
		if mo.Scheme != x402.SchemeExact || mo.Network != BaseNetwork || !strings.EqualFold(mo.Asset, usdc.Address) {
			continue
		}
		payee, ok := evmAddress(mo.PayTo)
		if !ok {
			continue
		}
		price, ok := new(big.Int).SetString(mo.Price, 10)
		if !ok || price.Sign() <= 0 || price.BitLen() > 128 {
			continue
		}
		if o.PayTo == "" {
			o.PayTo = payee
		}
		if payee != o.PayTo {
			continue
		}
		dup := false
		for _, p := range o.Prices {
			dup = dup || p.Cmp(price) == 0
		}
		if !dup {
			o.Prices = append(o.Prices, price)
		}
	}
	sort.Slice(o.Prices, func(i, j int) bool { return o.Prices[i].Cmp(o.Prices[j]) < 0 })
	return o, o.PayTo != ""
}

func evmAddress(s string) (string, bool) {
	if len(s) != 42 || !strings.HasPrefix(s, "0x") {
		return "", false
	}
	if _, err := hex.DecodeString(s[2:]); err != nil {
		return "", false
	}
	return strings.ToLower(s), true
}

func newBaseStats(o BaseOffer) BaseStats {
	usdc, _ := x402.EVMUSDC(BaseNetwork)
	s := BaseStats{Network: BaseNetwork, Asset: usdc.Address, PayTo: o.PayTo, Prices: []string{}, Volume: "0"}
	for _, p := range o.Prices {
		s.Prices = append(s.Prices, p.String())
	}
	return s
}

// AssessBase counts the transfers to o's payee that are payments at one
// of o's prices. A transfer from the payee itself isn't counted.
func AssessBase(o BaseOffer, t erc8004.Transfers) BaseStats {
	s := newBaseStats(o)
	s.FromBlock, s.ToBlock, s.Partial = t.FromBlock, t.ToBlock, t.Partial
	if t.ToBlock >= t.FromBlock {
		s.WindowBlocks = t.ToBlock - t.FromBlock + 1
	}
	payers := map[string]bool{}
	volume := new(big.Int)
	var counted []BasePayment
	for _, tr := range t.Transfers {
		if tr.Amount == nil || tr.From == o.PayTo {
			continue
		}
		fits := false
		for _, p := range o.Prices {
			fits = fits || p.Cmp(tr.Amount) == 0
		}
		if !fits {
			continue
		}
		s.Payments++
		payers[tr.From] = true
		volume.Add(volume, tr.Amount)
		counted = append(counted, BasePayment{TxHash: tr.TxHash, Block: tr.Block, Payer: tr.From, Amount: tr.Amount.String()})
	}
	s.Payers, s.Volume = len(payers), volume.String()
	for i := len(counted) - 1; i >= 0 && len(s.Recent) < BaseRecent; i-- {
		s.Recent = append(s.Recent, counted[i])
	}
	return s
}

// unavailableBase is the stats of an offer Base couldn't be read for.
func unavailableBase(o BaseOffer, problem string) BaseStats {
	s := newBaseStats(o)
	s.Unavailable, s.Problem, s.Volume = true, problem, ""
	return s
}

// assessBase adds Base stats to every listing that has a reputation and a
// Base offer. It never fails a refresh: what can't be read is marked
// unavailable.
func (d *Directory) assessBase(ctx context.Context, listings []Listing) {
	type item struct {
		idx   int
		offer BaseOffer
	}
	groups := map[string][]item{}
	var order []string // payees, oldest listing first
	for i := len(listings) - 1; i >= 0; i-- {
		if listings[i].Reputation == nil {
			continue
		}
		o, ok := BaseOfferOf(listings[i].Manifest)
		if !ok {
			continue
		}
		if _, seen := groups[o.PayTo]; !seen {
			order = append(order, o.PayTo)
		}
		groups[o.PayTo] = append(groups[o.PayTo], item{i, o})
	}
	if len(order) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, BaseReadBudget)
	defer cancel()
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for n, payee := range order {
		items := groups[payee]
		if n >= MaxBasePayees {
			for _, it := range items {
				s := unavailableBase(it.offer, "too many Base payees listed: this one isn't read")
				listings[it.idx].Reputation.Base = &s
			}
			continue
		}
		wg.Add(1)
		go func(payee string, items []item) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			t, err := d.ScanBase(ctx, payee)
			for _, it := range items {
				var s BaseStats
				if err != nil {
					s = unavailableBase(it.offer, baseProblem(err))
				} else {
					s = AssessBase(it.offer, t)
				}
				for _, other := range items {
					if other.idx == it.idx {
						continue
					}
					s.SharedPayee = true
					for _, p := range it.offer.Prices {
						for _, q := range other.offer.Prices {
							s.SharedPrice = s.SharedPrice || p.Cmp(q) == 0
						}
					}
				}
				listings[it.idx].Reputation.Base = &s
			}
		}(payee, items)
	}
	wg.Wait()
}

// baseProblem words a read failure without the endpoint's URL, which may
// carry an API key.
func baseProblem(err error) string {
	switch {
	case errors.Is(err, erc8004.ErrStillReading), errors.Is(err, context.DeadlineExceeded):
		return "Base is still being read: try again in a minute"
	case erc8004.IsRateLimited(err):
		return "Base's node is limiting how often it is asked: try again in a few minutes"
	default:
		return "Base could not be read"
	}
}
