package paywall

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestJCS_SortsKeysAndOmitsNothingRequired(t *testing.T) {
	got, err := jcs(map[string]any{
		"version": 1, "resourceUrl": "https://api.example.com/premium-data",
		"payer":   "0x857b06519E91e3A54538791bDbb0E22373e36b66",
		"network": "eip155:8453", "issuedAt": int64(1703123456),
	})
	require.NoError(t, err)
	require.Equal(t, `{"issuedAt":1703123456,"network":"eip155:8453","payer":"0x857b06519E91e3A54538791bDbb0E22373e36b66","resourceUrl":"https://api.example.com/premium-data","version":1}`, string(got))
}

func TestJCS_RefusesFloat(t *testing.T) {
	_, err := jcs(map[string]any{"n": 1.5})
	require.Error(t, err)
}
