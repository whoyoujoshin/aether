package main

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// --- GET /api/services ---
//
// Paid services listed in the on-chain directory (package directory),
// each verified against its own manifest. Manifests are fetched from
// URLs anyone can announce, so the fetcher refuses internal addresses:
// this server must not be usable to probe its own network.

var (
	chainID               string
	directoryAllowPrivate bool

	servicesOnce sync.Once
	services     *directory.Directory
)

type serviceDTO struct {
	Name        string       `json:"name"`
	Description string       `json:"description"`
	URL         string       `json:"url"`
	Price       string       `json:"price"` // per request, in the asset's base unit
	PriceAeth   string       `json:"priceAeth,omitempty"`
	Asset       string       `json:"asset"` // denom the price is in
	Symbol      string       `json:"symbol,omitempty"`
	PriceAmount string       `json:"priceAmount,omitempty"`
	Schemes     []string     `json:"schemes"`
	MinDeposit  string       `json:"minDeposit,omitempty"`
	PayTo       string       `json:"payTo"`
	Height      int64        `json:"listedAtHeight"`
	TxHash      string       `json:"txHash"`
	Activity    *activityDTO `json:"activity,omitempty"`
	// Offers are other ways to pay, such as USDC on Base, as the
	// service's manifest states them (not verified).
	Offers []paywall.ManifestOffer `json:"offers,omitempty"`
	// Bond is the payee's bonds and the takes against them, read from the
	// chain (docs/JOBS.md, "Bonds"). Always present: its status is
	// "bonded", "no bond" or "unknown".
	Bond jobs.SellerBonds `json:"bond"`
	// EscrowedCalls is set for a service that sells escrowed calls
	// (docs/ESCROWED-CALLS.md): its arbiters, its dispute window and the
	// seller's call-dispute record, read from the chain.
	EscrowedCalls *directory.EscrowedCalls `json:"escrowedCalls,omitempty"`
}

// activityDTO is what the chain shows of a service's use. A seller can
// pay itself from other accounts for free, so it's a hint, not proof;
// agents weigh ratings by accounts they trust.
type activityDTO struct {
	WindowBlocks int64 `json:"windowBlocks"`
	Payments     int   `json:"payments"`
	Payers       int   `json:"payers"`
	// Volume is what was paid, in the service's asset (as a decimal of
	// its symbol); VolumeAeth is the same, set only for an AETH service.
	Volume       string  `json:"volume"`
	VolumeAeth   string  `json:"volumeAeth,omitempty"`
	Ratings      int     `json:"ratings"`
	AverageScore float64 `json:"averageScore,omitempty"`
	// SharedPayee is set when other listed services use the same payee.
	// Invoice memos are hashes, so counts are attributed by price; two
	// services at the same price still share them.
	SharedPayee bool `json:"sharedPayee,omitempty"`
	// Base is the service's USDC payments on Base, set when it has a Base
	// offer and --erc8004-rpc isn't off. Everything above is Aether only.
	Base *baseActivityDTO `json:"base,omitempty"`
}

// baseActivityDTO counts USDC transfers on Base of exactly one of the
// service's Base prices to the address its manifest names. That address
// is the service's claim, not verified; and a transfer doesn't say what
// it bought, so services sharing an address and a price each show all of
// those payments (SharedPrice).
type baseActivityDTO struct {
	// Status is ok, partial (only FromBlock..ToBlock read so far) or
	// unavailable (Base couldn't be read: the counts are unknown and
	// absent, not zero).
	Status       string   `json:"status"`
	Problem      string   `json:"problem,omitempty"`
	Network      string   `json:"network"`
	PayTo        string   `json:"payTo"`
	Prices       []string `json:"prices"` // USDC
	WindowBlocks uint64   `json:"windowBlocks,omitempty"`
	FromBlock    uint64   `json:"fromBlock,omitempty"`
	ToBlock      uint64   `json:"toBlock,omitempty"`
	Payments     *int     `json:"payments,omitempty"`
	Payers       *int     `json:"payers,omitempty"`
	Volume       string   `json:"volume,omitempty"` // USDC
	SharedPayee  bool     `json:"sharedPayee,omitempty"`
	SharedPrice  bool     `json:"sharedPrice,omitempty"`
	// Recent names the newest counted transfers, newest first.
	Recent []directory.BasePayment `json:"recent,omitempty"`
}

func usdcDecimal(units string) string {
	v, ok := math.NewIntFromString(units)
	if !ok {
		return units
	}
	return paywall.FormatUSDC(v)
}

func baseActivity(b *directory.BaseStats) *baseActivityDTO {
	if b == nil {
		return nil
	}
	d := &baseActivityDTO{Status: "ok", Problem: b.Problem, Network: b.Network, PayTo: b.PayTo, Prices: []string{},
		SharedPayee: b.SharedPayee, SharedPrice: b.SharedPrice}
	for _, p := range b.Prices {
		d.Prices = append(d.Prices, usdcDecimal(p))
	}
	if b.Unavailable {
		d.Status = "unavailable"
		return d
	}
	if b.Partial {
		d.Status = "partial"
	}
	payments, payers := b.Payments, b.Payers
	d.Payments, d.Payers = &payments, &payers
	d.WindowBlocks, d.FromBlock, d.ToBlock = b.WindowBlocks, b.FromBlock, b.ToBlock
	d.Volume = usdcDecimal(b.Volume)
	d.Recent = b.Recent // amounts in base units, as on Base
	return d
}

// baseTransfers reads USDC payments on Base over --erc8004-rpc ("off":
// none). Tests replace it.
var baseTransfers = func() func(context.Context, string) (erc8004.Transfers, error) {
	usdc, _ := x402.EVMUSDC(directory.BaseNetwork)
	r := erc8004.NewTransferReader(erc8004RPC, usdc.Address)
	if r == nil {
		return nil
	}
	return r.To
}

func serviceDirectory() *directory.Directory {
	servicesOnce.Do(func() {
		services = &directory.Directory{
			ScanBase: baseTransfers(),
			Network:  chainID,
			Fetch:    directory.SafeFetcher(directoryAllowPrivate),
			// Each read has a time limit, so a node that stops answering
			// can't hold the directory's refresh (and every caller waiting
			// on the first list, such as /openapi.json) for good.
			Scan: func() ([]wallet.IncomingPayment, error) {
				return withinTimeout(directoryReadTimeout, func() ([]wallet.IncomingPayment, error) {
					c, err := newWalletClient()
					if err != nil {
						return nil, err
					}
					defer c.Close()
					return c.GetIncomingPayments(directory.Address(), 1, 5000)
				})
			},
			ScanPayee: func(address string, since int64) ([]wallet.IncomingPayment, error) {
				return withinTimeout(directoryReadTimeout, func() ([]wallet.IncomingPayment, error) {
					c, err := newWalletClient()
					if err != nil {
						return nil, err
					}
					defer c.Close()
					return c.GetIncomingPayments(address, since, 5000)
				})
			},
			LatestHeight: func() (int64, error) {
				return withinTimeout(directoryReadTimeout, func() (int64, error) {
					c, err := newWalletClient()
					if err != nil {
						return 0, err
					}
					defer c.Close()
					return c.GetLatestHeight()
				})
			},
			SellerBonds: func(sellers []string) (map[string]jobs.SellerBonds, error) {
				return withinTimeout(directoryReadTimeout, func() (map[string]jobs.SellerBonds, error) {
					return sellerBondsOnChain(sellers)
				})
			},
			SellerCalls: func(sellers []string) (map[string]paywall.CallDisputes, error) {
				return withinTimeout(directoryReadTimeout, func() (map[string]paywall.CallDisputes, error) {
					return sellerCallsOnChain(sellers)
				})
			},
		}
	})
	return services
}

func handleServices(w http.ResponseWriter, r *http.Request) {
	listings, err := serviceDirectory().Listings(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, servicesResponse{DirectoryAddress: directory.Address(), Services: servicesOf(listings)})
}

// servicesOf is listings as /api/services shows them.
func servicesOf(listings []directory.Listing) []serviceDTO {
	out := make([]serviceDTO, 0, len(listings))
	for _, l := range listings {
		s := serviceDTO{
			Name: l.Manifest.Name, Description: l.Manifest.Description, URL: l.URL,
			Price: l.Manifest.Price, PriceAeth: l.Manifest.PriceAeth, Schemes: l.Manifest.Schemes,
			Asset: l.Manifest.Denom(), Symbol: l.Manifest.Symbol, PriceAmount: l.Manifest.PriceAmount,
			MinDeposit: l.Manifest.MinDeposit, PayTo: l.Announcer, Height: l.Height, TxHash: l.TxHash,
			Offers: l.Manifest.Offers, Bond: directory.BondOf(l), EscrowedCalls: directory.EscrowOf(l),
		}
		if r := l.Reputation; r != nil {
			sum := directory.Summarize(r.Ratings, nil)
			s.Activity = &activityDTO{WindowBlocks: directory.DefaultWindow, Payments: r.Stats.Payments, Payers: r.Stats.Payers,
				Volume: r.Stats.Volume.String(), Ratings: sum.Count, AverageScore: sum.Average, SharedPayee: r.Stats.SharedPayee, Base: baseActivity(r.Base)}
			if a, ok := assets.ByDenom(s.Asset); ok {
				s.Activity.Volume = a.Decimal(r.Stats.Volume)
			}
			if s.Asset == wallet.BaseDenom {
				s.Activity.VolumeAeth = wallet.FormatAeth(r.Stats.Volume)
			}
		}
		out = append(out, s)
	}
	return out
}

// sellerBondsOnChain reads each seller's open bonds and the takes
// against them, through the wallet's scan cache as the job board's
// reads are.
func sellerBondsOnChain(sellers []string) (map[string]jobs.SellerBonds, error) {
	c, err := newWalletClient()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), directoryReadTimeout)
	defer cancel()
	escrows, err := c.EscrowsCreatedWithTerms(ctx, jobs.BondTermsPrefix, 1, jobs.ScanLimit)
	if err != nil {
		return nil, err
	}
	takes, err := c.BondTakes(ctx, 1, jobs.ScanLimit)
	if err != nil {
		return nil, err
	}
	return jobs.SellerBondsFor(escrows, takes, sellers, time.Now(), bondHeld(ctx, c))
}

// callOutcomes remembers how settled call escrows ended.
var callOutcomes paywall.CallOutcomes

// sellerCallsOnChain reads each seller's call-dispute record
// (paywall.CallDisputes) through the wallet's scan cache; each settled
// escrow is looked up once.
func sellerCallsOnChain(sellers []string) (map[string]paywall.CallDisputes, error) {
	c, err := newWalletClient()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), directoryReadTimeout)
	defer cancel()
	created, err := c.EscrowsCreatedWithTerms(ctx, paywall.CallTermsPrefix, 1, jobs.ScanLimit)
	if err != nil {
		return nil, err
	}
	return callOutcomes.DisputesFor(created, sellers, func(id uint64) (bool, error) {
		_, err := c.Escrow(ctx, id)
		if errors.Is(err, wallet.ErrEscrowNotFound) {
			return false, nil
		}
		return err == nil, err
	}, func(id uint64) (*wallet.EscrowOutcome, error) { return c.EscrowOutcome(ctx, id) })
}
