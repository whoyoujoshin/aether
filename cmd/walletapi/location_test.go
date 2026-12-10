package main

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/locshare"
)

func TestLocation_SignsAndPosts(t *testing.T) {
	dir := t.TempDir()
	origDir, origBackend, origExplorer := keyringDir, keyringBackend, explorerURL
	keyringDir, keyringBackend = dir, "test"
	t.Cleanup(func() {
		keyringDir, keyringBackend, explorerURL = origDir, origBackend, origExplorer
	})
	wal, err := newWallet()
	require.NoError(t, err)
	acc, _, err := wal.CreateAccount("main")
	require.NoError(t, err)

	var got locshare.Signed
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		require.Empty(t, r.Header.Get("X-Forwarded-For"), "the wallet doesn't forward an address")
		if r.URL.Path == "/api/locations/self" {
			_, _ = w.Write([]byte(`{"address":"` + acc.Address + `","shared":false,"optIn":false,"operatorListed":false}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		require.NotContains(t, string(body), `"ip"`)
		require.NotContains(t, string(body), `"host"`)
		require.NotContains(t, string(body), `"remote_ip"`)
		got = locshare.Signed{}
		require.NoError(t, json.Unmarshal(body, &got))
		_, _ = w.Write([]byte(`{"address":"` + acc.Address + `","shared":true,"optIn":true,"precision":"` + got.Precision + `","country":"US"}`))
	}))
	defer srv.Close()
	explorerURL = srv.URL

	code, out := call(t, handleLocation, http.MethodGet, "/api/location?name=main", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, false, out["shared"])

	code, out = call(t, handleLocation, http.MethodPost, "/api/location", `{"name":"main","enabled":true,"precision":"city","country":"us","city":"  Springfield "}`)
	require.Equal(t, http.StatusOK, code, out)
	require.Equal(t, true, out["shared"])
	require.Equal(t, acc.Address, got.Address)
	require.Equal(t, locshare.ActionSet, got.Action)
	require.Equal(t, locshare.PrecisionCity, got.Precision)
	require.Equal(t, "US", got.Country)
	require.Equal(t, "Springfield", got.City)
	pub, err := base64.StdEncoding.DecodeString(got.PubKey)
	require.NoError(t, err)
	sig, err := base64.StdEncoding.DecodeString(got.Signature)
	require.NoError(t, err)
	require.Equal(t, acc.PubKey, pub)
	require.True(t, (&mldsa.PubKey{Key: pub}).VerifySignature(got.Claim().SigningBytes(), sig))

	code, _ = call(t, handleLocation, http.MethodPost, "/api/location", `{"name":"main","enabled":false}`)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, locshare.ActionClear, got.Action)
	require.Equal(t, locshare.PrecisionCountry, got.Precision, "country is the default")
	require.Empty(t, got.City)

	code, out = call(t, handleLocation, http.MethodPost, "/api/location", `{"name":"main","enabled":true,"city":"1.2.3.4"}`)
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, out["error"].(string), "network address")
	require.Equal(t, 3, calls, "a refused city is not sent")
}

func TestLocation_Locked(t *testing.T) {
	encryptedWallet(t)
	orig := explorerURL
	explorerURL = "http://127.0.0.1:1"
	t.Cleanup(func() { explorerURL = orig })
	code, out := call(t, handleLocation, http.MethodPost, "/api/location", `{"name":"main","enabled":true}`)
	require.Equal(t, http.StatusLocked, code)
	require.Equal(t, true, out["locked"])
}
