package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// --- GET /discovery/resources and GET /discovery/search ---
//
// The x402 v2 discovery API (spec §8, and the bazaar extension for
// search). Standard clients look here for a catalog; today the SPA
// fallback would answer these paths with index.html. The catalog is the
// same on-chain directory /api/services reads.
//
// lastUpdated is required as an ISO 8601 timestamp. The directory records
// the listing height, not a wall-clock time, so each item's lastUpdated
// is that listing block's time. A height whose block can't be read is
// left without lastUpdated rather than guessed.

const (
	discoveryDefaultLimit = 20
	discoveryMaxLimit     = 100
	discoveryTypeHTTP     = "http"
	aetherExactTimeout    = 60
	evmExactTimeout       = 120
)

// discoveryListings is the directory's listings (a variable for tests).
var discoveryListings = func(ctx context.Context) ([]directory.Listing, error) {
	return serviceDirectory().Listings(ctx)
}

// discoveryBlockTimes is the listing block's time at each height (a
// variable for tests). A missing height is omitted from the map.
var discoveryBlockTimes = listingBlockTimes

type discoveryAccept struct {
	Scheme            string         `json:"scheme"`
	Network           string         `json:"network"`
	Amount            string         `json:"amount"`
	Asset             string         `json:"asset"`
	PayTo             string         `json:"payTo"`
	MaxTimeoutSeconds int            `json:"maxTimeoutSeconds"`
	Extra             map[string]any `json:"extra,omitempty"`
}

type discoveryItem struct {
	Resource    string                     `json:"resource"`
	Type        string                     `json:"type"`
	X402Version int                        `json:"x402Version"`
	Accepts     []discoveryAccept          `json:"accepts"`
	LastUpdated string                     `json:"lastUpdated,omitempty"`
	Description string                     `json:"description,omitempty"`
	ServiceName string                     `json:"serviceName,omitempty"`
	Extensions  map[string]any             `json:"extensions,omitempty"`
	Metadata    map[string]json.RawMessage `json:"metadata,omitempty"`
}

type discoveryPagination struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
	Total  int `json:"total"`
}

type discoveryListResponse struct {
	X402Version int                 `json:"x402Version"`
	Items       []discoveryItem     `json:"items"`
	Pagination  discoveryPagination `json:"pagination"`
}

type discoverySearchPagination struct {
	Limit  int     `json:"limit"`
	Cursor *string `json:"cursor"`
}

type discoverySearchResponse struct {
	X402Version    int                        `json:"x402Version"`
	Resources      []discoveryItem            `json:"resources"`
	PartialResults bool                       `json:"partialResults,omitempty"`
	Pagination     *discoverySearchPagination `json:"pagination,omitempty"`
}

type discoveryFilter struct {
	Type       string
	PayTo      string
	Scheme     string
	Network    string
	Extensions string
	Query      string
	Limit      int
	Offset     int
}

type aetherDiscoveryMeta struct {
	ListedAtHeight int64        `json:"listedAtHeight"`
	ListingTx      string       `json:"listingTx,omitempty"`
	LegacySchemes  []string     `json:"legacySchemes,omitempty"`
	Activity       *activityDTO `json:"activity,omitempty"`
}

func registerDiscovery(mux *http.ServeMux) {
	mux.HandleFunc("/discovery/resources", withCORS(withNodeLimit(handleDiscoveryResources)))
	mux.HandleFunc("/discovery/search", withCORS(withNodeLimit(handleDiscoverySearch)))
	// Unknown /discovery/ paths are a 404, not the SPA's index.html:
	// a client probing the catalog must not read HTML as a broken list.
	mux.HandleFunc("/discovery/", http.NotFound)
}

func handleDiscoveryResources(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("use GET"))
		return
	}
	f, err := parseDiscoveryFilter(r, false)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	items, err := discoveryCatalog(r.Context(), f)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	page, pag := paginateDiscovery(items, f.Limit, f.Offset)
	writeJSON(w, http.StatusOK, discoveryListResponse{X402Version: x402.Version, Items: page, Pagination: pag})
}

func handleDiscoverySearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("use GET"))
		return
	}
	f, err := parseDiscoveryFilter(r, true)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	items, err := discoveryCatalog(r.Context(), f)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	page, pag := paginateDiscovery(items, f.Limit, f.Offset)
	resp := discoverySearchResponse{X402Version: x402.Version, Resources: page}
	next := pag.Offset + len(page)
	p := discoverySearchPagination{Limit: pag.Limit}
	if next < pag.Total {
		c := encodeDiscoveryCursor(next)
		p.Cursor = &c
		resp.PartialResults = true
	}
	resp.Pagination = &p
	writeJSON(w, http.StatusOK, resp)
}

func parseDiscoveryFilter(r *http.Request, search bool) (discoveryFilter, error) {
	q := r.URL.Query()
	f := discoveryFilter{
		Type:       strings.TrimSpace(q.Get("type")),
		PayTo:      strings.TrimSpace(q.Get("payTo")),
		Scheme:     strings.TrimSpace(q.Get("scheme")),
		Network:    strings.TrimSpace(q.Get("network")),
		Extensions: strings.TrimSpace(q.Get("extensions")),
		Query:      strings.TrimSpace(q.Get("query")),
		Limit:      discoveryDefaultLimit,
	}
	if search && f.Query == "" {
		return f, fmt.Errorf("query is required")
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > discoveryMaxLimit {
			return f, fmt.Errorf("limit must be 1 to %d", discoveryMaxLimit)
		}
		f.Limit = n
	}
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return f, fmt.Errorf("offset must be a non-negative integer")
		}
		f.Offset = n
	}
	if search {
		if raw := q.Get("cursor"); raw != "" {
			off, err := decodeDiscoveryCursor(raw)
			if err != nil {
				return f, err
			}
			f.Offset = off
		}
	}
	return f, nil
}

func discoveryCatalog(ctx context.Context, f discoveryFilter) ([]discoveryItem, error) {
	listings, err := discoveryListings(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]discoveryItem, 0, len(listings))
	matched := make([]directory.Listing, 0, len(listings))
	heights := make([]int64, 0, len(listings))
	for _, l := range listings {
		item, ok := listingToDiscovery(l, f)
		if !ok {
			continue
		}
		items = append(items, item)
		matched = append(matched, l)
		heights = append(heights, l.Height)
	}
	times := discoveryBlockTimes(ctx, heights)
	for i, l := range matched {
		if t, ok := times[l.Height]; ok && !t.IsZero() {
			items[i].LastUpdated = t.UTC().Format(time.RFC3339)
		}
	}
	return items, nil
}

func listingToDiscovery(l directory.Listing, f discoveryFilter) (discoveryItem, bool) {
	if f.Type != "" && f.Type != discoveryTypeHTTP {
		return discoveryItem{}, false
	}
	accepts := listingAccepts(l)
	accepts = filterAccepts(accepts, f)
	if len(accepts) == 0 {
		return discoveryItem{}, false
	}
	item := discoveryItem{
		Resource:    l.URL,
		Type:        discoveryTypeHTTP,
		X402Version: x402.Version,
		Accepts:     accepts,
		Description: l.Manifest.Description,
		ServiceName: l.Manifest.Name,
	}
	if l.Manifest.Bazaar != nil {
		if ext, err := l.Manifest.Bazaar.Extension(); err == nil {
			item.Extensions = map[string]any{x402.BazaarExtension: ext}
		}
		if name := l.Manifest.Bazaar.ServiceName; name != "" {
			item.ServiceName = name
		}
	}
	if f.Extensions != "" {
		if _, ok := item.Extensions[f.Extensions]; !ok {
			return discoveryItem{}, false
		}
	}
	if f.Query != "" && !discoveryMatches(item, f.Query) {
		return discoveryItem{}, false
	}
	meta := aetherDiscoveryMeta{
		ListedAtHeight: l.Height,
		ListingTx:      l.TxHash,
		LegacySchemes:  legacySchemes(l.Manifest.Schemes),
		Activity:       listingActivity(l),
	}
	if bz, err := json.Marshal(meta); err == nil {
		item.Metadata = map[string]json.RawMessage{"aether": bz}
	}
	return item, true
}

func listingAccepts(l directory.Listing) []discoveryAccept {
	var out []discoveryAccept
	// EVM offers first, matching the paywall's 402: catalogs that judge
	// the first offer refuse one on a network they don't know.
	for _, o := range l.Manifest.Offers {
		if a, ok := offerAccept(o); ok {
			out = append(out, a)
		}
	}
	if a, ok := aetherAccept(l); ok {
		out = append(out, a)
	}
	return out
}

func aetherAccept(l directory.Listing) (discoveryAccept, bool) {
	if !hasScheme(l.Manifest.Schemes, x402.SchemeExact) {
		return discoveryAccept{}, false
	}
	if l.Manifest.Price == "" || l.Manifest.PayTo == "" {
		return discoveryAccept{}, false
	}
	denom := l.Manifest.Denom()
	extra := map[string]any{}
	if a, ok := assets.ByDenom(denom); ok {
		extra["symbol"] = a.Symbol
		extra["decimals"] = a.Decimals
	} else if l.Manifest.Symbol != "" {
		extra["symbol"] = l.Manifest.Symbol
		if denom == wallet.BaseDenom {
			extra["decimals"] = wallet.AethDecimals
		}
	}
	network := chainID
	if network == "" {
		network = l.Manifest.Network
	}
	return discoveryAccept{
		Scheme:            x402.SchemeExact,
		Network:           x402.Network(network),
		Amount:            l.Manifest.Price,
		Asset:             denom,
		PayTo:             l.Manifest.PayTo,
		MaxTimeoutSeconds: aetherExactTimeout,
		Extra:             extra,
	}, true
}

func offerAccept(o paywall.ManifestOffer) (discoveryAccept, bool) {
	if o.Scheme == "" {
		o.Scheme = x402.SchemeExact
	}
	if o.Network == "" || o.PayTo == "" || o.Price == "" || o.Asset == "" {
		return discoveryAccept{}, false
	}
	timeout := evmExactTimeout
	if req, err := x402.EVMRequirement(o.Network, o.PayTo, o.Price, timeout); err == nil && (o.Asset == req.Asset) {
		if o.ERC8004 != nil {
			req.Extra["erc8004"] = o.ERC8004.Extra()
		}
		return discoveryAccept{
			Scheme: req.Scheme, Network: req.Network, Amount: req.Amount, Asset: req.Asset,
			PayTo: req.PayTo, MaxTimeoutSeconds: req.MaxTimeoutSeconds, Extra: req.Extra,
		}, true
	}
	extra := map[string]any{}
	if o.Symbol != "" {
		extra["symbol"] = o.Symbol
	}
	if o.ERC8004 != nil {
		extra["erc8004"] = o.ERC8004.Extra()
	}
	return discoveryAccept{
		Scheme: o.Scheme, Network: o.Network, Amount: o.Price, Asset: o.Asset,
		PayTo: o.PayTo, MaxTimeoutSeconds: timeout, Extra: extra,
	}, true
}

func filterAccepts(accepts []discoveryAccept, f discoveryFilter) []discoveryAccept {
	if f.PayTo == "" && f.Scheme == "" && f.Network == "" {
		return accepts
	}
	out := make([]discoveryAccept, 0, len(accepts))
	for _, a := range accepts {
		if f.Scheme != "" && a.Scheme != f.Scheme {
			continue
		}
		if f.Network != "" && a.Network != f.Network {
			continue
		}
		if f.PayTo != "" && !samePayTo(a.PayTo, f.PayTo) {
			continue
		}
		out = append(out, a)
	}
	return out
}

func samePayTo(got, want string) bool {
	if strings.HasPrefix(strings.ToLower(got), "0x") && strings.HasPrefix(strings.ToLower(want), "0x") {
		return strings.EqualFold(got, want)
	}
	return got == want
}

func discoveryMatches(item discoveryItem, query string) bool {
	hay := strings.ToLower(item.Resource + " " + item.ServiceName + " " + item.Description)
	for _, tok := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(hay, tok) {
			return false
		}
	}
	return true
}

func paginateDiscovery(items []discoveryItem, limit, offset int) ([]discoveryItem, discoveryPagination) {
	total := len(items)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := items[offset:end]
	if page == nil {
		page = []discoveryItem{}
	}
	return page, discoveryPagination{Limit: limit, Offset: offset, Total: total}
}

func listingActivity(l directory.Listing) *activityDTO {
	if l.Reputation == nil {
		return nil
	}
	sum := directory.Summarize(l.Reputation.Ratings, nil)
	s := serviceDTO{Asset: l.Manifest.Denom()}
	a := &activityDTO{WindowBlocks: directory.DefaultWindow, Payments: l.Reputation.Stats.Payments, Payers: l.Reputation.Stats.Payers,
		Volume: l.Reputation.Stats.Volume.String(), Ratings: sum.Count, AverageScore: sum.Average, Base: baseActivity(l.Reputation.Base)}
	if asset, ok := assets.ByDenom(s.Asset); ok {
		a.Volume = asset.Decimal(l.Reputation.Stats.Volume)
	}
	if s.Asset == wallet.BaseDenom {
		a.VolumeAeth = wallet.FormatAeth(l.Reputation.Stats.Volume)
	}
	return a
}

func legacySchemes(schemes []string) []string {
	var out []string
	for _, s := range schemes {
		if s != x402.SchemeExact {
			out = append(out, s)
		}
	}
	return out
}

func hasScheme(schemes []string, want string) bool {
	for _, s := range schemes {
		if s == want {
			return true
		}
	}
	return false
}

func listingBlockTimes(ctx context.Context, heights []int64) map[int64]time.Time {
	rpc, err := newRPC()
	if err != nil {
		return map[int64]time.Time{}
	}
	out := map[int64]time.Time{}
	// blockTimes fetches at most 30 uncached heights per call.
	for i := 0; i < 16 && ctx.Err() == nil; i++ {
		got := blockTimes(ctx, rpc, heights)
		missing := 0
		for _, h := range heights {
			if t, ok := got[h]; ok {
				out[h] = t
			} else if _, have := out[h]; !have {
				missing++
			}
		}
		if missing == 0 {
			break
		}
		if len(got) == 0 {
			break
		}
	}
	return out
}

func encodeDiscoveryCursor(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset)))
}

func decodeDiscoveryCursor(raw string) (int, error) {
	bz, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, fmt.Errorf("cursor is not valid")
	}
	n, err := strconv.Atoi(string(bz))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("cursor is not valid")
	}
	return n, nil
}
