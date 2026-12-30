// Package directory lists paid services (package paywall) from
// announcements on chain, so agents can find them without a central
// registry.
//
// A seller announces a service by sending AnnounceAmount uaeth to
// Address() with memo AnnouncePrefix + its base URL (DelistPrefix to
// withdraw it). The cost deters spam, and Address() is derived from a
// name, so nobody holds its key. A listing is shown only if the
// manifest at that URL (paywall.ManifestPath) names the announcer as its
// payee: nobody can list someone else's service under their own address.
//
// Everything a listing says besides the payee, network and price comes
// from the service itself and is untrusted.
package directory

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"

	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

const (
	AnnouncePrefix = "x402-service:"
	DelistPrefix   = "x402-delist:"
	// AnnounceAmount (uaeth) must be sent with an announcement.
	AnnounceAmount = 1
	maxURLLength   = 200
)

// Address is where announcements are sent. It's derived from a fixed
// name, so no key for it exists: what's sent there stays there.
func Address() string {
	return sdk.AccAddress(address.Module("aether-x402-directory")).String()
}

// NormalizeURL validates a service's base URL and puts it in the form
// announcements are compared in.
func NormalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("service URL %q must be an absolute http(s) URL", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("service URL %q must not have credentials, a query or a fragment", raw)
	}
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	s := strings.TrimRight(u.String(), "/")
	if len(s) > maxURLLength {
		return "", fmt.Errorf("service URL is longer than %d characters", maxURLLength)
	}
	return s, nil
}

// Announcement is a service listed on chain and not since delisted.
type Announcement struct {
	URL       string
	Announcer string // who sent it: the service's payee must be this account
	TxHash    string
	Height    int64
}

// Announcements folds payments to Address() (oldest first) into the
// current announcements, newest first.
func Announcements(payments []wallet.IncomingPayment) []Announcement {
	type key struct{ announcer, url string }
	current := map[key]Announcement{}
	for _, p := range payments {
		if p.Code != 0 || p.From == "" || p.Amount.AmountOf(wallet.BaseDenom).LT(sdkInt(AnnounceAmount)) {
			continue
		}
		var raw string
		delist := false
		switch {
		case strings.HasPrefix(p.Memo, AnnouncePrefix):
			raw = strings.TrimPrefix(p.Memo, AnnouncePrefix)
		case strings.HasPrefix(p.Memo, DelistPrefix):
			raw, delist = strings.TrimPrefix(p.Memo, DelistPrefix), true
		default:
			continue
		}
		u, err := NormalizeURL(raw)
		if err != nil {
			continue
		}
		k := key{p.From, u}
		if delist {
			delete(current, k)
		} else {
			current[k] = Announcement{URL: u, Announcer: p.From, TxHash: p.Hash, Height: p.Height}
		}
	}
	out := make([]Announcement, 0, len(current))
	for _, a := range current {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Height != out[j].Height {
			return out[i].Height > out[j].Height
		}
		return out[i].URL < out[j].URL
	})
	return out
}

// Listing is a verified service.
type Listing struct {
	Announcement
	Manifest paywall.Manifest
	// Reputation is set when the Directory can scan payees (ScanPayee).
	Reputation *Reputation
	// Bond is the payee's bonds and the takes against them (bonds.go),
	// set when the Directory can read them (SellerBonds): the payee is
	// the seller. Nil means they weren't read, not that there are none.
	Bond *jobs.SellerBonds
	// Calls is the payee's call-dispute record (paywall.CallDisputes),
	// set for a listing that sells escrowed calls when the Directory can
	// read it (SellerCalls). Nil means it wasn't read.
	Calls *paywall.CallDisputes
}

// Verify checks a manifest against its announcement.
func Verify(a Announcement, m *paywall.Manifest, network string) error {
	switch {
	case m.X402Version != paywall.X402Version:
		return fmt.Errorf("unsupported x402Version %d", m.X402Version)
	case m.Network != network:
		return fmt.Errorf("manifest is for network %q, not %q", m.Network, network)
	case m.PayTo != a.Announcer:
		return errors.New("the manifest's payee is not the account that announced it")
	}
	if _, err := wallet.ParseUaeth(m.Price); err != nil {
		return fmt.Errorf("manifest price: %w", err)
	}
	return nil
}

// Fetcher fetches a service's manifest from its base URL.
type Fetcher func(ctx context.Context, baseURL string) (*paywall.Manifest, error)

// Directory keeps a cached, verified list of services.
type Directory struct {
	// Scan returns payments to Address(), oldest first.
	Scan    func() ([]wallet.IncomingPayment, error)
	Fetch   Fetcher
	Network string
	TTL     time.Duration // default 2m

	// ScanPayee, with LatestHeight, adds each listing's Reputation: it
	// returns payments to address at or above sinceHeight, oldest first.
	ScanPayee    func(address string, sinceHeight int64) ([]wallet.IncomingPayment, error)
	LatestHeight func() (int64, error)
	Window       int64 // blocks reputation looks back; default DefaultWindow

	// SellerBonds, if set, adds each listing's Bond: the bonds of each of
	// sellers and the takes against them, read from the chain (bonds.go).
	SellerBonds func(sellers []string) (map[string]jobs.SellerBonds, error)
	// SellerCalls, if set, adds the call-dispute record of each seller
	// that offers escrowed calls, read from the chain.
	SellerCalls func(sellers []string) (map[string]paywall.CallDisputes, error)
	// ScanBase, when set, adds Reputation.Base to listings with a USDC
	// offer on Base: it returns the USDC transfers to a 0x payee in the
	// last week of Base blocks (an erc8004.TransferReader's To).
	ScanBase func(ctx context.Context, payee string) (erc8004.Transfers, error)

	mu      sync.Mutex
	at      time.Time
	cached  []Listing
	refresh sync.Mutex
}

// MaxResolve is how many announcements, newest first, a refresh fetches
// manifests for. A listing costs only a fee, so without a cap anyone could
// list enough slow URLs to keep every refresh busy for minutes.
const MaxResolve = 256

// RefreshBudget bounds one refresh: the scan, every manifest fetch and
// the reputation reads together.
const RefreshBudget = 20 * time.Second

// Listings returns verified services, newest first, refreshing the
// cache when it's older than TTL. While one caller refreshes, the others
// get the last list rather than wait (callers with no list yet wait). The
// refresh runs under RefreshBudget and not under the caller's context, so
// a caller that hangs up can't leave an empty list cached.
func (d *Directory) Listings(ctx context.Context) ([]Listing, error) {
	ttl := d.TTL
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	d.mu.Lock()
	fresh := !d.at.IsZero() && time.Since(d.at) < ttl
	stale, have := d.cached, !d.at.IsZero()
	d.mu.Unlock()
	if fresh {
		return stale, nil
	}
	if have {
		if !d.refresh.TryLock() {
			return stale, nil // someone is refreshing: serve the last list
		}
	} else {
		d.refresh.Lock() // nothing to serve yet: wait for the first list
	}
	defer d.refresh.Unlock()
	d.mu.Lock()
	if !d.at.IsZero() && time.Since(d.at) < ttl {
		out := d.cached
		d.mu.Unlock()
		return out, nil
	}
	d.mu.Unlock()

	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RefreshBudget)
	defer cancel()
	payments, err := d.Scan()
	if err != nil && !errors.Is(err, wallet.ErrTooMuchHistory) {
		if have {
			return stale, nil // keep serving the last list
		}
		return nil, err
	}
	anns := Announcements(payments)
	if len(anns) > MaxResolve {
		anns = anns[:MaxResolve] // newest first
	}
	listings := Resolve(rctx, anns, d.Network, d.Fetch)
	if d.ScanPayee != nil && d.LatestHeight != nil {
		d.assess(listings, payments)
		if d.ScanBase != nil {
			d.assessBase(rctx, listings)
		}
	}
	d.addBonds(listings)
	d.addCalls(listings)
	d.mu.Lock()
	d.cached, d.at = listings, time.Now()
	d.mu.Unlock()
	return listings, nil
}

// assess adds reputations to listings. A payee that can't be scanned
// just gets none. Listings that share a payee are attributed by price
// (PaymentFits): invoice memos do not name the service.
func (d *Directory) assess(listings []Listing, directoryPayments []wallet.IncomingPayment) {
	height, err := d.LatestHeight()
	if err != nil {
		return
	}
	window := d.Window
	if window <= 0 {
		window = DefaultWindow
	}
	since := height - window
	if since < 1 {
		since = 1
	}
	ratings := Ratings(directoryPayments, since)

	type payeeKey struct{ payTo, denom string }
	groups := map[payeeKey][]int{}
	for i, l := range listings {
		k := payeeKey{l.Manifest.PayTo, l.Manifest.Denom()}
		groups[k] = append(groups[k], i)
	}

	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for key, idxs := range groups {
		wg.Add(1)
		go func(key payeeKey, idxs []int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			paid, err := d.ScanPayee(key.payTo, since)
			if err != nil && !errors.Is(err, wallet.ErrTooMuchHistory) {
				return
			}
			prices := make([]sdkmath.Int, 0, len(idxs))
			parsed := make([]sdkmath.Int, len(idxs))
			okPrice := make([]bool, len(idxs))
			for j, i := range idxs {
				p, ok := ParsePrice(listings[i].Manifest.Price)
				parsed[j], okPrice[j] = p, ok
				if ok {
					prices = append(prices, p)
				}
			}
			unique := len(idxs) == 1
			for j, i := range idxs {
				use := paid
				if !unique && okPrice[j] {
					use = FilterPayments(paid, key.payTo, key.denom, parsed[j], prices, false)
				}
				rep := Assess(listings[i].URL, key.payTo, key.denom, use, ratings, since)
				rep.Stats.SharedPayee = !unique
				listings[i].Reputation = &rep
			}
		}(key, idxs)
	}
	wg.Wait()
}

// Resolve fetches and verifies each announcement's manifest, dropping
// any that fail.
func Resolve(ctx context.Context, anns []Announcement, network string, fetch Fetcher) []Listing {
	results := make([]*Listing, len(anns))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, a := range anns {
		wg.Add(1)
		go func(i int, a Announcement) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			m, err := fetch(ctx, a.URL)
			if err != nil || Verify(a, m, network) != nil {
				return
			}
			results[i] = &Listing{Announcement: a, Manifest: *m}
		}(i, a)
	}
	wg.Wait()
	out := []Listing{}
	for _, l := range results {
		if l != nil {
			out = append(out, *l)
		}
	}
	return out
}

func sdkInt(v int64) sdkmath.Int { return sdkmath.NewInt(v) }
