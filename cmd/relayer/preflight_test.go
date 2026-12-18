package main

import (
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
