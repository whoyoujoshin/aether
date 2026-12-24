package main

import (
	"net/http"
	"sync"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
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
}

func serviceDirectory() *directory.Directory {
	servicesOnce.Do(func() {
		services = &directory.Directory{
			Network: chainID,
			Fetch:   directory.SafeFetcher(directoryAllowPrivate),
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
	out := make([]serviceDTO, 0, len(listings))
	for _, l := range listings {
		s := serviceDTO{
			Name: l.Manifest.Name, Description: l.Manifest.Description, URL: l.URL,
			Price: l.Manifest.Price, PriceAeth: l.Manifest.PriceAeth, Schemes: l.Manifest.Schemes,
			Asset: l.Manifest.Denom(), Symbol: l.Manifest.Symbol, PriceAmount: l.Manifest.PriceAmount,
			MinDeposit: l.Manifest.MinDeposit, PayTo: l.Announcer, Height: l.Height, TxHash: l.TxHash,
			Offers: l.Manifest.Offers,
		}
		if r := l.Reputation; r != nil {
			sum := directory.Summarize(r.Ratings, nil)
			s.Activity = &activityDTO{WindowBlocks: directory.DefaultWindow, Payments: r.Stats.Payments, Payers: r.Stats.Payers,
				Volume: r.Stats.Volume.String(), Ratings: sum.Count, AverageScore: sum.Average, SharedPayee: r.Stats.SharedPayee}
			if a, ok := assets.ByDenom(s.Asset); ok {
				s.Activity.Volume = a.Decimal(r.Stats.Volume)
			}
			if s.Asset == wallet.BaseDenom {
				s.Activity.VolumeAeth = wallet.FormatAeth(r.Stats.Volume)
			}
		}
		out = append(out, s)
	}
	writeJSON(w, http.StatusOK, servicesResponse{DirectoryAddress: directory.Address(), Services: out})
}
