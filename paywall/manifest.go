package paywall

import (
	"encoding/json"
	"net/http"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// ManifestPath is where a paid service describes itself, so agents
// (and package directory) can learn what it sells without paying.
const ManifestPath = "/.well-known/x402"

// Manifest is a paid service's self-description.
type Manifest struct {
	X402Version int    `json:"x402Version"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Network     string `json:"network"`
	PayTo       string `json:"payTo"`
	Price       string `json:"price"` // per request, in the asset's base unit
	PriceAeth   string `json:"priceAeth,omitempty"`
	// Asset is the denom prices are in; Symbol and PriceAmount state the
	// price in its own unit.
	Asset       string   `json:"asset,omitempty"`
	Symbol      string   `json:"symbol,omitempty"`
	PriceAmount string   `json:"priceAmount,omitempty"`
	Schemes     []string `json:"schemes"`
	MinDeposit  string   `json:"minDeposit,omitempty"` // uaeth, aether-prepaid
	// WithdrawPath is set if unspent prepaid balances can be withdrawn.
	WithdrawPath string `json:"withdrawPath,omitempty"`
	// Mandates is "required" or "checked" when the service checks owners'
	// spending mandates (mandate.go), sent in HeaderMandate.
	Mandates string `json:"mandates,omitempty"`
	// Offers are other ways to pay, on other networks: USDC on Base by the
	// exact scheme (EVMConfig).
	Offers []ManifestOffer `json:"offers,omitempty"`
	// Bazaar describes the request and response (the --bazaar-file the
	// 402s carry), so a directory can document the endpoint without paying
	// (the explorer's /openapi.json does).
	Bazaar *x402.BazaarSpec `json:"bazaar,omitempty"`
	// Bond states the payee's bonds as the service last read them from
	// the chain (bondinfo.go), the same object its 402s carry as
	// extra.aether.bond. The service's own statement: a directory reads
	// the chain itself.
	Bond *BondInfo `json:"bond,omitempty"`
	// Escrow states the aether-escrow offer (escrow.go): the arbiters the
	// seller accepts for a call and the dispute window. An arbiter reads
	// it as the seller's consent to rule on its calls.
	Escrow *ManifestEscrow `json:"escrow,omitempty"`
	// Answer is what the service promises about a paid answer
	// (promise.go), as its signed offers state it.
	Answer *AnswerPromise `json:"answer,omitempty"`
	// RetrievePath and RetrieveURL: where a buyer reads a paid response
	// again (retrieve.go), less the purchase ID.
	RetrievePath string `json:"retrievePath,omitempty"`
	RetrieveURL  string `json:"retrieveUrl,omitempty"`
}

// ManifestOffer is a way to pay on another network.
type ManifestOffer struct {
	Scheme      string `json:"scheme"`
	Network     string `json:"network"` // CAIP-2, e.g. eip155:8453
	Asset       string `json:"asset"`   // token contract
	PayTo       string `json:"payTo"`
	Price       string `json:"price"` // per request, in the asset's base unit
	Symbol      string `json:"symbol"`
	PriceAmount string `json:"priceAmount"`
	// ERC8004 names the seller's ERC-8004 agent, as the offer's
	// extra.erc8004 does.
	ERC8004 *x402.ERC8004Agent `json:"erc8004,omitempty"`
}

// Denom is the denom the manifest's amounts are in: uaeth for a
// manifest from before other assets.
func (m Manifest) Denom() string {
	if m.Asset == "" {
		return Asset
	}
	return m.Asset
}

// Manifest describes this paywall.
func (p *Paywall) Manifest(name, description string) Manifest {
	m := Manifest{
		X402Version: X402Version, Name: name, Description: description, Network: p.cfg.Network,
		PayTo: p.cfg.PayTo, Price: p.cfg.Price.String(), Schemes: p.schemes(),
		Asset: p.cfg.Asset.Denom, Symbol: p.cfg.Asset.Symbol, PriceAmount: p.cfg.Asset.Decimal(p.cfg.Price),
	}
	if p.cfg.Asset.Denom == Asset {
		m.PriceAeth = wallet.FormatAeth(p.cfg.Price)
	}
	if p.cfg.Prepaid != nil {
		m.MinDeposit = p.cfg.Prepaid.MinDeposit.String()
		if p.cfg.Prepaid.Payout != nil {
			m.WithdrawPath = WithdrawPath
		}
	}
	if c := p.cfg.EVM; c != nil {
		asset, _ := x402.EVMUSDC(c.Network)
		m.Offers = append(m.Offers, ManifestOffer{
			Scheme: x402.SchemeExact, Network: c.Network, Asset: asset.Address, PayTo: c.PayTo,
			Price: c.Price.String(), Symbol: asset.Symbol, PriceAmount: FormatUSDC(c.Price), ERC8004: c.ERC8004,
		})
	}
	m.Bazaar = p.cfg.Bazaar
	m.Escrow = p.manifestEscrow()
	m.Answer = p.cfg.Promise
	m.RetrievePath, m.RetrieveURL = p.retrieveWhere()
	if a := p.aetherExtra(); a != nil {
		m.Bond = a.Bond
	}
	if c := p.cfg.Mandates; c != nil {
		m.Mandates = "checked"
		if c.Required {
			m.Mandates = "required"
		}
	}
	return m
}

// ManifestHandler serves the manifest (free) at ManifestPath.
func (p *Paywall) ManifestHandler(name, description string) http.Handler {
	fixed, _ := json.Marshal(p.Manifest(name, description))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "use GET", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "max-age=300")
		bz := fixed
		if p.cfg.BondInfo != nil { // the bond info changes: build it per request
			bz, _ = json.Marshal(p.Manifest(name, description))
		}
		_, _ = w.Write(bz)
	})
}
