package conformance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/x402"
)

// DiscoveryList is GET /discovery/resources.
type DiscoveryList struct {
	X402Version int             `json:"x402Version"`
	Items       []DiscoveryItem `json:"items"`
	Pagination  *DiscoveryPage  `json:"pagination"`
}

// DiscoveryItem is one catalog resource.
type DiscoveryItem struct {
	Resource    string            `json:"resource"`
	Type        string            `json:"type"`
	X402Version int               `json:"x402Version"`
	Accepts     []DiscoveryAccept `json:"accepts"`
	LastUpdated string            `json:"lastUpdated,omitempty"`
	Description string            `json:"description,omitempty"`
	ServiceName string            `json:"serviceName,omitempty"`
}

// DiscoveryAccept is one way to pay a listed resource.
type DiscoveryAccept struct {
	Scheme            string         `json:"scheme"`
	Network           string         `json:"network"`
	Amount            string         `json:"amount"`
	Asset             string         `json:"asset"`
	PayTo             string         `json:"payTo"`
	MaxTimeoutSeconds int            `json:"maxTimeoutSeconds"`
	Extra             map[string]any `json:"extra,omitempty"`
}

// DiscoveryPage is the list pagination object.
type DiscoveryPage struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
	Total  int `json:"total"`
}

// DiscoveryOptions control a catalog probe.
type DiscoveryOptions struct {
	Network string
	PayTo   string
	Live    bool
	Timeout time.Duration
	Client  *http.Client
}

func (o DiscoveryOptions) client() *http.Client {
	if o.Client != nil {
		return o.Client
	}
	return Client(o.Timeout)
}

// Discovery checks GET /discovery/resources and the standard query filters.
func Discovery(baseURL string, opt DiscoveryOptions) Report {
	rep := Report{Command: "discovery", Target: baseURL}
	if err := AllowTarget(baseURL, opt.Live); err != nil {
		rep.fail("target", err.Error())
		rep.Finish()
		return rep
	}
	listURL, err := discoveryURL(baseURL, nil)
	if err != nil {
		rep.fail("url", err.Error())
		rep.Finish()
		return rep
	}

	list, status, err := fetchDiscovery(opt.client(), listURL)
	rep.check("GET /discovery/resources", err == nil && status == http.StatusOK,
		fmt.Sprintf("HTTP %d", status),
		discoveryFetchDetail(status, err))
	if err != nil || status != http.StatusOK {
		rep.Finish()
		return rep
	}
	checkDiscoverySchema(&rep, list, "schema")

	// Pagination: limit=1 must return at most one item and echo limit.
	pageURL, _ := discoveryURL(baseURL, url.Values{"limit": {"1"}})
	page, status, err := fetchDiscovery(opt.client(), pageURL)
	if err != nil || status != http.StatusOK {
		rep.fail("pagination limit=1", discoveryFetchDetail(status, err))
	} else {
		ok := page.Pagination != nil && page.Pagination.Limit == 1 && len(page.Items) <= 1
		rep.check("pagination limit=1", ok,
			fmt.Sprintf("%d item(s), total %d", len(page.Items), pageTotal(page)),
			"limit=1 did not page the catalog")
		if page.Pagination != nil && page.Pagination.Total > 1 {
			offURL, _ := discoveryURL(baseURL, url.Values{"limit": {"1"}, "offset": {"1"}})
			off, status, err := fetchDiscovery(opt.client(), offURL)
			ok := err == nil && status == http.StatusOK && off.Pagination != nil && off.Pagination.Offset == 1
			rep.check("pagination offset=1", ok, "offset honoured", "offset=1 was not applied")
		} else {
			rep.skip("pagination offset=1", "catalog has fewer than 2 items")
		}
	}

	badURL, _ := discoveryURL(baseURL, url.Values{"limit": {"0"}})
	_, status, err = fetchDiscovery(opt.client(), badURL)
	rep.check("pagination limit=0 refused", err == nil && status == http.StatusBadRequest,
		"HTTP 400",
		fmt.Sprintf("limit=0: HTTP %d (%v)", status, err))

	tooBig, _ := discoveryURL(baseURL, url.Values{"limit": {"101"}})
	_, status, err = fetchDiscovery(opt.client(), tooBig)
	rep.check("pagination limit=101 refused", err == nil && status == http.StatusBadRequest,
		"HTTP 400",
		fmt.Sprintf("limit=101: HTTP %d (%v)", status, err))

	network := opt.Network
	if network == "" {
		network = firstNetwork(list)
	}
	if network == "" {
		network = x402.Network("aether-1")
	}
	netURL, _ := discoveryURL(baseURL, url.Values{"network": {network}})
	filtered, status, err := fetchDiscovery(opt.client(), netURL)
	if err != nil || status != http.StatusOK {
		rep.fail("filter network", discoveryFetchDetail(status, err))
	} else {
		rep.pass("filter network", network)
		checkDiscoverySchema(&rep, filtered, "filter network schema")
		for i, item := range filtered.Items {
			for _, a := range item.Accepts {
				if a.Network != network {
					rep.fail("filter network match", fmt.Sprintf("item %d still lists %s", i, a.Network))
					goto payToFilter
				}
			}
			if len(item.Accepts) == 0 {
				rep.fail("filter network match", fmt.Sprintf("item %d has no accepts after the filter", i))
				goto payToFilter
			}
		}
		rep.pass("filter network match", fmt.Sprintf("%d item(s) on %s", len(filtered.Items), network))
	}

payToFilter:
	payTo := opt.PayTo
	if payTo == "" {
		payTo = firstPayTo(list)
	}
	if payTo == "" {
		rep.skip("filter payTo", "catalog named no payTo")
		rep.Finish()
		return rep
	}
	payURL, _ := discoveryURL(baseURL, url.Values{"payTo": {payTo}})
	paid, status, err := fetchDiscovery(opt.client(), payURL)
	if err != nil || status != http.StatusOK {
		rep.fail("filter payTo", discoveryFetchDetail(status, err))
		rep.Finish()
		return rep
	}
	rep.pass("filter payTo", payTo)
	checkDiscoverySchema(&rep, paid, "filter payTo schema")
	for i, item := range paid.Items {
		for _, a := range item.Accepts {
			if !samePayTo(a.PayTo, payTo) {
				rep.fail("filter payTo match", fmt.Sprintf("item %d still lists %s", i, a.PayTo))
				rep.Finish()
				return rep
			}
		}
	}
	rep.pass("filter payTo match", fmt.Sprintf("%d item(s) paid to %s", len(paid.Items), payTo))
	rep.Finish()
	return rep
}

func discoveryURL(base string, q url.Values) (string, error) {
	raw, err := joinURL(strings.TrimRight(base, "/")+"/", "discovery/resources")
	if err != nil {
		return "", err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if q != nil {
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

func fetchDiscovery(client *http.Client, rawURL string) (DiscoveryList, int, error) {
	resp, body, err := get(client, rawURL, nil)
	if err != nil {
		return DiscoveryList{}, 0, err
	}
	var list DiscoveryList
	if resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(body, &list); err != nil {
			return DiscoveryList{}, resp.StatusCode, err
		}
	}
	return list, resp.StatusCode, nil
}

func discoveryFetchDetail(status int, err error) string {
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("HTTP %d", status)
}

func checkDiscoverySchema(rep *Report, list DiscoveryList, prefix string) {
	rep.check(prefix+" x402Version", list.X402Version == x402.Version,
		"2", fmt.Sprintf("x402Version is %d, want 2", list.X402Version))
	rep.check(prefix+" items", list.Items != nil, fmt.Sprintf("%d item(s)", len(list.Items)), "items is missing")
	if list.Pagination == nil {
		rep.fail(prefix+" pagination", "pagination is missing")
	} else {
		p := list.Pagination
		ok := p.Limit >= 1 && p.Limit <= 100 && p.Offset >= 0 && p.Total >= 0 && len(list.Items) <= p.Limit
		rep.check(prefix+" pagination", ok,
			fmt.Sprintf("limit %d offset %d total %d", p.Limit, p.Offset, p.Total),
			fmt.Sprintf("pagination limit=%d offset=%d total=%d items=%d", p.Limit, p.Offset, p.Total, len(list.Items)))
	}
	for i, item := range list.Items {
		name := fmt.Sprintf("%s item[%d]", prefix, i)
		if item.Resource == "" || item.Type != "http" || item.X402Version != x402.Version || len(item.Accepts) == 0 {
			rep.fail(name, "resource, type=http, x402Version=2 and accepts are required")
			continue
		}
		if item.LastUpdated != "" {
			if _, err := time.Parse(time.RFC3339, item.LastUpdated); err != nil {
				rep.fail(name+" lastUpdated", "lastUpdated is not ISO 8601 / RFC 3339")
				continue
			}
		}
		ok := true
		for _, a := range item.Accepts {
			if a.Scheme == "" || a.Network == "" || a.Amount == "" || a.Asset == "" || a.PayTo == "" || a.MaxTimeoutSeconds <= 0 {
				ok = false
				break
			}
			if _, err := strconv.ParseUint(a.Amount, 10, 64); err != nil {
				ok = false
				break
			}
			if strings.HasPrefix(a.Network, "cosmos:") {
				if _, err := sdk.AccAddressFromBech32(a.PayTo); err != nil {
					ok = false
					break
				}
			}
		}
		rep.check(name, ok, item.Resource, "an accepts entry is missing required exact fields")
	}
}

func pageTotal(list DiscoveryList) int {
	if list.Pagination == nil {
		return 0
	}
	return list.Pagination.Total
}

func firstNetwork(list DiscoveryList) string {
	for _, item := range list.Items {
		for _, a := range item.Accepts {
			if a.Network != "" {
				return a.Network
			}
		}
	}
	return ""
}

func firstPayTo(list DiscoveryList) string {
	for _, item := range list.Items {
		for _, a := range item.Accepts {
			if a.PayTo != "" {
				return a.PayTo
			}
		}
	}
	return ""
}

func samePayTo(got, want string) bool {
	if strings.HasPrefix(strings.ToLower(got), "0x") && strings.HasPrefix(strings.ToLower(want), "0x") {
		return strings.EqualFold(got, want)
	}
	return got == want
}
