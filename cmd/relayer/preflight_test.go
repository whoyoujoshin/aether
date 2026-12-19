package main

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPrintPreflight_FailsOnlyOnFAIL(t *testing.T) {
	require.NoError(t, printPreflight([]check{
		{"injective-1", "tip", statusOK, "1, 1s old"},
		{"injective-1", "history", statusWarn, "short"},
	}))
	err := printPreflight([]check{
		{"injective-1", "tip", statusOK, ""},
		{"injective-1", "transfers", statusFail, "send or receive is off"},
		{"aether", "tx index", statusFail, "no index"},
	})
	require.EqualError(t, err, "2 check(s) failed")
}

func TestRoundDuration(t *testing.T) {
	require.Equal(t, "14.0 days", roundDuration(14*24*time.Hour))
	require.Equal(t, "41h36m0s", roundDuration(41*time.Hour+36*time.Minute+10*time.Second))
	require.Equal(t, "3s", roundDuration(2600*time.Millisecond))
}

func TestLowestHeightFromErr(t *testing.T) {
	// Polkachu's Injective RPC on 2026-12-19, asked for block 2's validators.
	h, ok := lowestHeightFromErr(errors.New("error in json rpc client, with http response metadata: (Status: 200 OK, Protocol HTTP/1.1). RPC error -32603 - Internal error: height 2 is not available, lowest height is 192110497"))
	require.True(t, ok)
	require.Equal(t, int64(192110497), h)
	_, ok = lowestHeightFromErr(errors.New("connection refused"))
	require.False(t, ok)
	_, ok = lowestHeightFromErr(nil)
	require.False(t, ok)
}
