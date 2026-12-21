package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/directory"
)

// fetch_paid and withdrawals refuse private, loopback and link-local
// addresses unless --fetch-allow-private is given, so an agent can't be
// talked into reading a localhost service or cloud metadata.
func TestFetchPaid_RefusesInternalAddresses(t *testing.T) {
	f := setupAgent(t)
	f.autoInclude = true
	srv, served := sellerServer(t, f, 20_000)

	saved := fetchHTTPClient
	fetchHTTPClient = directory.SafeHTTPClient(false, httpTimeout)
	t.Cleanup(func() { fetchHTTPClient = saved })

	for _, url := range []string{
		srv.URL + "/forecast",                     // 127.0.0.1
		srv.URL + "/free",                         // even an unpaid one
		"http://169.254.169.254/latest/meta-data", // cloud metadata
		"http://[::1]:1/",
		"http://10.0.0.1/",
		"http://localhost:1/",
	} {
		_, err := fetch(t, url, "0.05 AETH", "internal-"+url, 5)
		requireCode(t, err, codePrivateAddress)
		require.Contains(t, err.Error(), "private")
	}
	for _, service := range []string{srv.URL, "http://169.254.169.254", "http://localhost:1"} {
		_, err := withdraw(t, service, "all", "internal-"+service)
		requireCode(t, err, codePrivateAddress)
	}
	require.Empty(t, f.broadcasts, "nothing was paid")
	require.Equal(t, int32(0), served.Load())

	// The devnet switch lets it through.
	fetchHTTPClient = directory.SafeHTTPClient(true, httpTimeout)
	out, err := fetch(t, srv.URL+"/forecast", "0.05 AETH", "devnet", 5)
	require.NoError(t, err)
	require.Equal(t, "paid", out.Status)
}

// seedQuote records an invoice for key as a quoted call would, with
// nothing sent for it yet.
func seedQuote(t *testing.T, key, url string, price string) {
	t.Helper()
	sum := sha256.Sum256([]byte(""))
	stateMu.Lock()
	defer stateMu.Unlock()
	st, err := loadState()
	require.NoError(t, err)
	st.Fetches[key] = &fetchRecord{URL: url, Method: http.MethodGet, BodyHash: hex.EncodeToString(sum[:]),
		Invoice: "inv-" + key, PayTo: sellerAddr(), Price: price, CreatedAt: time.Now()}
	require.NoError(t, st.save())
}

// A retry with the same key and a lower maxAmount doesn't pay the
// invoice the earlier call was quoted, while nothing has been sent.
func TestFetchPaid_ReusedKeyHonoursTheNewMaxAmount(t *testing.T) {
	f := setupAgent(t)
	f.autoInclude = true
	srv, _ := sellerServer(t, f, 20_000)
	url := srv.URL + "/forecast"
	seedQuote(t, "lowered", url, "20000")

	_, err := fetch(t, url, "0.01 AETH", "lowered", 5)
	requireCode(t, err, codePriceExceedsMax)
	require.Contains(t, err.Error(), "this key's invoice")
	require.Empty(t, f.broadcasts, "nothing was paid")

	// Once a payment is out, a retry follows it through whatever its
	// limit, so what was paid for is served.
	out, err := fetch(t, url, "0.05 AETH", "paid-then-lowered", 5)
	require.NoError(t, err)
	require.Equal(t, "paid", out.Status)
	require.Len(t, f.broadcasts, 1)
	_, err = fetch(t, url, "0.001 AETH", "paid-then-lowered", 5)
	requireCode(t, err, codePaymentAlreadyRedeemed)
	require.Len(t, f.broadcasts, 1)
}
