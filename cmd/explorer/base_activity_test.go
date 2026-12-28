package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/directory"
)

func TestBaseActivity(t *testing.T) {
	require.Nil(t, baseActivity(nil), "no Base offer: no base object")

	ok := baseActivity(&directory.BaseStats{Network: "eip155:8453", PayTo: "0xabc", Prices: []string{"1000"},
		FromBlock: 1, ToBlock: 302_400, WindowBlocks: 302_400, Payments: 4, Payers: 3, Volume: "4000", SharedPrice: true,
		Recent: []directory.BasePayment{{TxHash: "0x01", Block: 9, Payer: "0x02", Amount: "1000"}}})
	require.Equal(t, "ok", ok.Status)
	require.Equal(t, 4, *ok.Payments)
	require.Equal(t, 3, *ok.Payers)
	require.Equal(t, "0.004", ok.Volume)
	require.Equal(t, []string{"0.001"}, ok.Prices)
	require.True(t, ok.SharedPrice)
	require.Len(t, ok.Recent, 1)

	// Zero payments read from Base is a real zero and is shown.
	zero, _ := json.Marshal(baseActivity(&directory.BaseStats{Prices: []string{"1000"}, Volume: "0", ToBlock: 5}))
	require.Contains(t, string(zero), `"payments":0`)

	require.Equal(t, "partial", baseActivity(&directory.BaseStats{Partial: true, Volume: "0"}).Status)

	// Unavailable carries no counts: unknown, not zero.
	bz, _ := json.Marshal(baseActivity(&directory.BaseStats{Unavailable: true, Problem: "Base could not be read", Prices: []string{"1000"}}))
	require.Contains(t, string(bz), `"status":"unavailable"`)
	require.NotContains(t, string(bz), `"payments"`)
	require.NotContains(t, string(bz), `"payers"`)
	require.NotContains(t, string(bz), `"volume"`)
}
