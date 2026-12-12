package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdkmath "cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/osmo"
)

// The USDC account: made under the wallet's password, locked with it,
// carried over a password change, and read from Osmosis.
func TestOsmosisAccount(t *testing.T) {
	encryptedWallet(t)
	origCfg, origChannel := osmoCfg, osmosisChannel
	t.Cleanup(func() { osmoCfg, osmosisChannel = origCfg, origChannel })
	osmosisChannel = "channel-0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/cosmos/bank/v1beta1/balances/"):
			io.WriteString(w, `{"balances":[{"denom":"`+osmoCfg.USDC+`","amount":"2500000"},{"denom":"uosmo","amount":"90000"}]}`)
		case strings.HasPrefix(r.URL.Path, "/osmosis/poolmanager/v1beta1/pools/"):
			io.WriteString(w, `{"pool":{"pool_params":{"swap_fee":"0.003"},"pool_assets":[`+
				`{"token":{"denom":"`+osmoCfg.AETHDenom()+`","amount":"200000000"}},{"token":{"denom":"`+osmoCfg.USDC+`","amount":"100000000"}}]}}`)
		case strings.Contains(r.URL.Path, "/estimate/single_pool_swap_exact_amount_in") && strings.Contains(r.URL.RawQuery, "token_out_denom=ibc%2F794C"):
			io.WriteString(w, `{"token_out_amount":"31000"}`) // a sell: USDC out
		case strings.Contains(r.URL.Path, "/estimate/single_pool_swap_exact_amount_in"):
			io.WriteString(w, `{"token_out_amount":"4970000"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	osmoCfg = osmo.Mainnet()
	osmoCfg.REST = []string{srv.URL}

	code, out := call(t, handleOsmosis, "GET", "/api/osmosis", "")
	require.Equal(t, http.StatusLocked, code, "locked until the password is given")
	code, _ = call(t, handleUnlock, "POST", "/api/keyring/unlock", `{"password":"correct horse"}`)
	require.Equal(t, http.StatusOK, code)
	code, _ = call(t, handleCreateAccount, "POST", "/api/accounts/create", `{"name":"main"}`)
	require.Equal(t, http.StatusOK, code)

	code, out = call(t, handleOsmosis, "GET", "/api/osmosis", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "", out["address"], "no Osmosis account yet")

	code, out = call(t, handleOsmosisCreate, "POST", "/api/osmosis/create", "")
	require.Equal(t, http.StatusOK, code, out)
	addr := out["address"].(string)
	require.True(t, strings.HasPrefix(addr, "osmo1"))
	require.Len(t, strings.Fields(out["mnemonic"].(string)), 24)
	code, _ = call(t, handleOsmosisCreate, "POST", "/api/osmosis/create", "")
	require.Equal(t, http.StatusBadRequest, code, "only one")

	code, out = call(t, handleOsmosis, "GET", "/api/osmosis", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, addr, out["address"])
	require.Equal(t, map[string]any{"usdc": "2500000", "osmo": "90000", "aeth": "0"}, out["balances"])
	require.Equal(t, "200000000", out["reserves"].(map[string]any)["aeth"])

	code, out = call(t, handleOsmosisQuote, "GET", "/api/osmosis/quote?usdc=2500000", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "4970000", out["aeth"])
	require.Equal(t, "4920300", out["min"], "1% under the estimate")
	code, out = call(t, handleOsmosisQuote, "GET", "/api/osmosis/quote?aeth=5000000", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "31000", out["usdc"], "a sell quotes USDC out")
	require.Equal(t, "30690", out["min"])

	// A new password re-encrypts the Osmosis key too.
	code, out = call(t, handleChangePassword, "POST", "/api/keyring/change-password", `{"current":"correct horse","new":"battery staple"}`)
	require.Equal(t, http.StatusOK, code, out)
	_, err := osmo.Open(osmoDir(), "correct horse")
	require.Error(t, err, "the old password no longer opens it")
	_, out = call(t, handleOsmosis, "GET", "/api/osmosis", "")
	require.Equal(t, addr, out["address"])

	// A wrong current password changes neither.
	code, _ = call(t, handleChangePassword, "POST", "/api/keyring/change-password", `{"current":"wrong horse","new":"other staple"}`)
	require.Equal(t, http.StatusUnauthorized, code)
	_, err = osmo.Open(osmoDir(), "battery staple")
	require.NoError(t, err)

	// Off without a pool.
	osmoCfg.Pool = 0
	code, _ = call(t, handleOsmosis, "GET", "/api/osmosis", "")
	require.Equal(t, http.StatusConflict, code)
}

func TestMinOut(t *testing.T) {
	require.Equal(t, "990", minOut(sdkInt(1000), 1).String())
	require.Equal(t, "500", minOut(sdkInt(1000), 80).String(), "at most half")
	require.Equal(t, "1000", minOut(sdkInt(1000), -3).String())
}

func sdkInt(n int64) sdkmath.Int { return sdkmath.NewInt(n) }
