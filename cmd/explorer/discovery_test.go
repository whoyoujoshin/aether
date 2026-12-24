package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/x402"
)

func discoveryListing(url, name, price string, height int64, bazaar *x402.BazaarSpec) directory.Listing {
	l := paidListing(url, name, bazaar)
	l.Manifest.Price = price
	l.Manifest.Description = name + " description"
	l.Height = height
	l.TxHash = "ABCD"
	l.Announcer = l.Manifest.PayTo
	return l
}

func stubDiscovery(t *testing.T, listings []directory.Listing, times map[int64]time.Time) {
	t.Helper()
	oldList, oldTimes, oldChain := discoveryListings, discoveryBlockTimes, chainID
	chainID = "aether-1"
	discoveryListings = func(context.Context) ([]directory.Listing, error) { return listings, nil }
	discoveryBlockTimes = func(context.Context, []int64) map[int64]time.Time { return times }
	t.Cleanup(func() {
		discoveryListings, discoveryBlockTimes, chainID = oldList, oldTimes, oldChain
	})
}

func getDiscovery(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	handleDiscoveryResources(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestDiscoveryResources_Shape(t *testing.T) {
	listed := time.Date(2026, 12, 20, 15, 4, 5, 0, time.UTC)
	hello := discoveryListing("https://explorer.example/svc/hello", "Aether hello", "1", 23634, nil)
	stubDiscovery(t, []directory.Listing{hello}, map[int64]time.Time{23634: listed})

	rec := getDiscovery(t, "/discovery/resources")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var body discoveryListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, 2, body.X402Version)
	require.Equal(t, discoveryPagination{Limit: 20, Offset: 0, Total: 1}, body.Pagination)
	require.Len(t, body.Items, 1)

	item := body.Items[0]
	require.Equal(t, "https://explorer.example/svc/hello", item.Resource)
	require.Equal(t, "http", item.Type)
	require.Equal(t, 2, item.X402Version)
	require.Equal(t, "Aether hello", item.ServiceName)
	require.Equal(t, listed.Format(time.RFC3339), item.LastUpdated)
	require.Len(t, item.Accepts, 2)

	base := item.Accepts[0]
	require.Equal(t, "exact", base.Scheme)
	require.Equal(t, "eip155:8453", base.Network)
	require.Equal(t, "1000", base.Amount)
	require.Equal(t, "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", base.Asset)
	require.Equal(t, 120, base.MaxTimeoutSeconds)

	aeth := item.Accepts[1]
	require.Equal(t, "exact", aeth.Scheme)
	require.Equal(t, "cosmos:aether-1", aeth.Network)
	require.Equal(t, "1", aeth.Amount)
	require.Equal(t, "uaeth", aeth.Asset)
	require.Equal(t, "aether1payee", aeth.PayTo)
	require.Equal(t, 60, aeth.MaxTimeoutSeconds)
	require.Equal(t, "AETH", aeth.Extra["symbol"])
}

func TestDiscoveryResources_FiltersAndPagination(t *testing.T) {
	listings := []directory.Listing{
		discoveryListing("https://explorer.example/svc/hello", "Aether hello", "1", 3, nil),
		discoveryListing("https://explorer.example/svc/pulse", "Aether chain pulse", "500", 2, nil),
		discoveryListing("https://explorer.example/svc/verify", "ML-DSA-44 signature check", "500", 1, nil),
	}
	stubDiscovery(t, listings, nil)

	rec := getDiscovery(t, "/discovery/resources?type=http&limit=2&offset=1")
	require.Equal(t, http.StatusOK, rec.Code)
	var page discoveryListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Equal(t, 3, page.Pagination.Total)
	require.Equal(t, 2, page.Pagination.Limit)
	require.Equal(t, 1, page.Pagination.Offset)
	require.Len(t, page.Items, 2)
	require.Equal(t, "https://explorer.example/svc/pulse", page.Items[0].Resource)

	rec = getDiscovery(t, "/discovery/resources?type=mcp")
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Equal(t, 0, page.Pagination.Total)
	require.Empty(t, page.Items)

	rec = getDiscovery(t, "/discovery/resources?network=cosmos:aether-1")
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Equal(t, 3, page.Pagination.Total)
	for _, item := range page.Items {
		require.Len(t, item.Accepts, 1)
		require.Equal(t, "cosmos:aether-1", item.Accepts[0].Network)
	}

	rec = getDiscovery(t, "/discovery/resources?network=eip155:8453&payTo=0x224f319286af68cb958918ca423f6a7a76c77302")
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Equal(t, 3, page.Pagination.Total)
	require.Equal(t, "eip155:8453", page.Items[0].Accepts[0].Network)

	rec = getDiscovery(t, "/discovery/resources?payTo=aether1nobody")
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Equal(t, 0, page.Pagination.Total)

	rec = getDiscovery(t, "/discovery/resources?scheme=exact&limit=1")
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Len(t, page.Items, 1)
	require.Equal(t, 3, page.Pagination.Total)

	rec = getDiscovery(t, "/discovery/resources?limit=0")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	rec = getDiscovery(t, "/discovery/resources?offset=-1")
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestDiscoveryResources_BazaarExtensionFilter(t *testing.T) {
	spec := &x402.BazaarSpec{Method: "GET", QueryParams: map[string]string{"addr": "aether1xyz"}, Required: []string{"addr"}}
	listings := []directory.Listing{
		discoveryListing("https://explorer.example/svc/hello", "Aether hello", "1", 2, nil),
		discoveryListing("https://explorer.example/svc/address", "Aether address report", "1000", 1, spec),
	}
	stubDiscovery(t, listings, nil)

	rec := getDiscovery(t, "/discovery/resources?extensions=bazaar")
	var page discoveryListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Equal(t, 1, page.Pagination.Total)
	require.Equal(t, "https://explorer.example/svc/address", page.Items[0].Resource)
	require.Contains(t, page.Items[0].Extensions, "bazaar")
}

func TestDiscoverySearch(t *testing.T) {
	listings := []directory.Listing{
		discoveryListing("https://explorer.example/svc/hello", "Aether hello", "1", 2, nil),
		discoveryListing("https://explorer.example/svc/pulse", "Aether chain pulse", "500", 1, nil),
	}
	stubDiscovery(t, listings, nil)

	rec := httptest.NewRecorder()
	handleDiscoverySearch(rec, httptest.NewRequest(http.MethodGet, "/discovery/search", nil))
	require.Equal(t, http.StatusBadRequest, rec.Code)

	rec = httptest.NewRecorder()
	handleDiscoverySearch(rec, httptest.NewRequest(http.MethodGet, "/discovery/search?query=pulse&limit=1", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var body discoverySearchResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Resources, 1)
	require.Equal(t, "https://explorer.example/svc/pulse", body.Resources[0].Resource)
	require.NotNil(t, body.Pagination)
	require.Nil(t, body.Pagination.Cursor)

	rec = httptest.NewRecorder()
	handleDiscoverySearch(rec, httptest.NewRequest(http.MethodGet, "/discovery/search?query=aether&limit=1", nil))
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Resources, 1)
	require.True(t, body.PartialResults)
	require.NotNil(t, body.Pagination.Cursor)

	rec = httptest.NewRecorder()
	handleDiscoverySearch(rec, httptest.NewRequest(http.MethodGet, "/discovery/search?query=aether&limit=1&cursor="+*body.Pagination.Cursor, nil))
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Resources, 1)
	require.Equal(t, "https://explorer.example/svc/pulse", body.Resources[0].Resource)
}

func TestDiscovery_SPAFallbackLeavesCatalogAndAppRoutes(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><div id=root></div>"), 0o644))

	hello := discoveryListing("https://explorer.example/svc/hello", "Aether hello", "1", 1, nil)
	stubDiscovery(t, []directory.Listing{hello}, map[int64]time.Time{1: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)})

	mux := http.NewServeMux()
	registerDiscovery(mux)
	mux.HandleFunc("/api/services", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, servicesResponse{DirectoryAddress: "aether1dir", Services: []serviceDTO{{Name: "Aether hello"}}})
	})
	mux.Handle("/", spaFallback(dir, http.FileServer(http.Dir(dir))))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/discovery/resources")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	var body discoveryListResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.Equal(t, 1, body.Pagination.Total)

	resp, err = http.Get(srv.URL + "/discovery/search?query=hello")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "application/json", resp.Header.Get("Content-Type"))

	resp, err = http.Get(srv.URL + "/discovery/unknown")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)

	for _, path := range []string{"/", "/about", "/mine", "/services"} {
		resp, err := http.Get(srv.URL + path)
		require.NoError(t, err)
		resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, path)
		require.Equal(t, "text/html; charset=utf-8", resp.Header.Get("Content-Type"), path)
	}

	resp, err = http.Get(srv.URL + "/api/services")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
}

func TestDiscoveryResources_OmitsLastUpdatedWhenBlockTimeMissing(t *testing.T) {
	hello := discoveryListing("https://explorer.example/svc/hello", "Aether hello", "1", 23634, nil)
	stubDiscovery(t, []directory.Listing{hello}, map[int64]time.Time{})

	rec := getDiscovery(t, "/discovery/resources")
	var raw map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
	item := raw["items"].([]any)[0].(map[string]any)
	_, has := item["lastUpdated"]
	require.False(t, has)
}

func TestDiscoveryResources_DirectoryError(t *testing.T) {
	old := discoveryListings
	discoveryListings = func(context.Context) ([]directory.Listing, error) {
		return nil, os.ErrDeadlineExceeded
	}
	t.Cleanup(func() { discoveryListings = old })

	rec := getDiscovery(t, "/discovery/resources")
	require.Equal(t, http.StatusBadGateway, rec.Code)
}
