package main

import (
	"flag"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
)

func narrowFlags(t *testing.T, args ...string) *narrowFlagSet {
	fs := flag.NewFlagSet("paywall", flag.ContinueOnError)
	f := addNarrowFlags(fs)
	require.NoError(t, fs.Parse(args))
	return f
}

func TestNarrowFlags_Promise(t *testing.T) {
	p, err := narrowFlags(t).promise()
	require.NoError(t, err)
	require.Nil(t, p, "off unless asked for")

	p, err = narrowFlags(t, "--promise-nonempty", "--promise-fields", "price, quote.pair", "--promise-fresh", "asOf=90s").promise()
	require.NoError(t, err)
	require.Equal(t, &paywall.AnswerPromise{NonEmpty: true, Fields: []string{"price", "quote.pair"},
		Freshness: &paywall.AnswerFreshness{Field: "asOf", MaxAgeSeconds: 90}}, p)

	for _, bad := range [][]string{
		{"--promise-fresh", "asOf"},
		{"--promise-fresh", "asOf=soon"},
		{"--promise-fresh", "asOf=500ms"},
		{"--promise-fresh", "=60s"},
		{"--promise-fields", "a,a"},
	} {
		_, err := narrowFlags(t, bad...).promise()
		require.Error(t, err, bad)
	}
}

func TestNarrowFlags_Retrieval(t *testing.T) {
	c, err := narrowFlags(t).retrieval()
	require.NoError(t, err)
	require.Nil(t, c)
	_, err = narrowFlags(t, "--paid-responses", t.TempDir()).retrieval()
	require.Error(t, err, "no key file named")
	_, err = narrowFlags(t, "--paid-responses-key", filepath.Join(t.TempDir(), "k")).retrieval()
	require.Error(t, err)
	c, err = narrowFlags(t, "--paid-responses", t.TempDir(), "--paid-responses-key", filepath.Join(t.TempDir(), "k")).retrieval()
	require.NoError(t, err)
	require.NotNil(t, c.Store)
	_, err = narrowFlags(t, "--paid-responses", t.TempDir(), "--paid-responses-key", filepath.Join(t.TempDir(), "k"), "--paid-responses-max-mb", "-1").retrieval()
	require.Error(t, err)
	c, err = narrowFlags(t, "--paid-responses", t.TempDir(), "--paid-responses-key", filepath.Join(t.TempDir(), "k"), "--paid-responses-max-mb", "1").retrieval()
	require.NoError(t, err)
	require.ErrorIs(t, c.Store.Put(paywall.PaidResponse{PurchaseID: strings.Repeat("ab", 32), Body: make([]byte, 2<<20)}), paywall.ErrPaidStoreFull)
}

// Kept paid responses are served by their own handler, never by the paid
// upstream route; with retrieval off the path is an ordinary paid one.
func TestHandler_RoutesPaidResponses(t *testing.T) {
	mark := func(s string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(s)) })
	}
	get := func(h http.Handler, path string) string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Body.String()
	}
	on := newHandler(mark("upstream"), mark("paid"), []string{"/x402/"}, mark("manifest"), mark("withdraw"), nil, nil, nil, mark("kept"))
	require.Equal(t, "kept", get(on, paywall.PaidPathPrefix+"abc"), "ahead of a --free prefix too")
	require.Equal(t, "paid", get(on, "/quote"))
	off := newHandler(mark("upstream"), mark("paid"), nil, mark("manifest"), mark("withdraw"), nil, nil, nil, nil)
	require.Equal(t, "paid", get(off, paywall.PaidPathPrefix+"abc"))
}
