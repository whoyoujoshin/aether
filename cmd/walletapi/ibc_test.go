package main

import (
	"errors"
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

// Audit pass 3, IBC-1 (the off-chain half): an Osmosis send's gas limit
// follows what the node's simulation used, between the old fixed limit
// and a ceiling, instead of a fixed 400,000 that strangers' channels
// could push out of gas.
func TestAudit3_IBC1_SendGasLimitFollowsSimulation(t *testing.T) {
	for _, c := range []struct {
		name      string
		simulated uint64
		simErr    error
		want      uint64
		refused   bool
	}{
		{"an ordinary transfer keeps the usual limit and fee", 187_000, nil, 400_000, false},
		{"just under where the margin passes the usual limit", 292_000, nil, 400_000, false},
		{"841 strangers' channels: the old limit would run out of gas", 401_000, nil, 541_300, false},
		{"ten thousand channels", 2_600_000, nil, 3_400_000, false},
		{"the margin stops at the ceiling", 45_000_000, nil, 50_000_000, false},
		{"no room left for any margin: refused, not signed", 49_990_000, nil, 0, true},
		{"over the ceiling: refused, not signed", 60_000_000, nil, 0, true},
		{"far over: no overflow", 1 << 63, nil, 0, true},
		{"the probe itself ran out of gas: refused, not signed", 0, errors.New("rpc error: code = Unknown desc = out of gas in location: ReadFlat; gasWanted: 50000000, gasUsed: 50000913: out of gas"), 0, true},
		{"the node can't simulate: the old limit", 0, errors.New("unavailable"), 400_000, false},
		{"a send the chain would refuse anyway: the old limit, and the node's own answer", 0, errors.New("insufficient funds"), 400_000, false},
		{"a simulation that says nothing: the old limit", 0, nil, 400_000, false},
	} {
		got, err := ibcGasLimit(c.simulated, c.simErr)
		if c.refused {
			require.ErrorContains(t, err, "more than the 50000000 this wallet signs for", c.name)
			continue
		}
		require.NoError(t, err, c.name)
		require.Equal(t, c.want, got, c.name)
		require.GreaterOrEqual(t, got, uint64(ibcSendGas), c.name)
		require.LessOrEqual(t, got, uint64(ibcSendGasCeiling), c.name)
		if c.simErr == nil && c.simulated > 0 {
			require.Greater(t, got, c.simulated, "%s: room over what the simulation used", c.name)
		}
	}
}
