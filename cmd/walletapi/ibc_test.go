package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cosmos/cosmos-sdk/types/bech32"
	"github.com/stretchr/testify/require"
)

func TestValidOsmosisAddress(t *testing.T) {
	osmo20, err := bech32.ConvertAndEncode("osmo", make([]byte, 20))
	require.NoError(t, err)
	osmo32, err := bech32.ConvertAndEncode("osmo", make([]byte, 32))
	require.NoError(t, err)
	require.NoError(t, validOsmosisAddress(osmo20))
	require.NoError(t, validOsmosisAddress(osmo32), "a contract address")
	require.NoError(t, validOsmosisAddress("osmo19kkjgtuqt6uaq0ujr4xy3g9ewheqxufq4j538f"))

	aether, err := bech32.ConvertAndEncode("aether", make([]byte, 20))
	require.NoError(t, err)
	require.ErrorContains(t, validOsmosisAddress(aether), "starts aether1")
	short, err := bech32.ConvertAndEncode("osmo", make([]byte, 8))
	require.NoError(t, err)
	require.ErrorContains(t, validOsmosisAddress(short), "8 bytes")
	require.Error(t, validOsmosisAddress("osmo19kkjgtuqt6uaq0ujr4xy3g9ewheqxufq4j538g"), "a typo fails the checksum")
	require.Error(t, validOsmosisAddress(""))
}

func TestIBCSend_Refusals(t *testing.T) {
	orig := osmosisChannel
	t.Cleanup(func() { osmosisChannel = orig })
	post := func(body string) (int, string) {
		rec := httptest.NewRecorder()
		handleIBCSend(rec, httptest.NewRequest("POST", "/api/ibc/send", strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}

	osmosisChannel = ""
	code, body := post(`{"from":"a","to":"osmo19kkjgtuqt6uaq0ujr4xy3g9ewheqxufq4j538f","amount":"1"}`)
	require.Equal(t, http.StatusConflict, code)
	require.Contains(t, body, "no transfer channel to Osmosis")

	osmosisChannel = "channel-0"
	aether, _ := bech32.ConvertAndEncode("aether", make([]byte, 20))
	for in, want := range map[string]string{
		`{"from":"a","to":"` + aether + `","amount":"1"}`:                                 "isn't an Osmosis address",
		`{"from":"a","to":"osmo19kkjgtuqt6uaq0ujr4xy3g9ewheqxufq4j538f","amount":"0"}`:    "",
		`{"from":"a","to":"osmo19kkjgtuqt6uaq0ujr4xy3g9ewheqxufq4j538f","amount":"0x10"}`: "",
		`nope`: "invalid request body",
	} {
		code, body := post(in)
		require.Equal(t, http.StatusBadRequest, code, in)
		require.Contains(t, body, want, in)
	}

	rec := httptest.NewRecorder()
	handleIBCSend(rec, httptest.NewRequest("GET", "/api/ibc/send", nil))
	require.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}
