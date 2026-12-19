package main

import (
	"testing"

	sdkmath "cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/gates"
)

func TestCapOrder(t *testing.T) {
	n := func(v int64) sdkmath.Int { return sdkmath.NewInt(v) }
	require.NoError(t, capOrder(n(5), sdkmath.Int{}, sdkmath.Int{}))
	require.NoError(t, capOrder(n(5), n(1), n(2)))
	require.NoError(t, capOrder(n(2), n(2), n(2)))
	require.ErrorContains(t, capOrder(n(5), n(3), n(2)), "perPayment")
	require.ErrorContains(t, capOrder(n(2), n(1), n(3)), "daily")
	require.ErrorContains(t, capOrder(n(1), n(2), sdkmath.Int{}), "perPayment")

	got, err := optionalUaeth("daily", "")
	require.NoError(t, err)
	require.True(t, got.IsNil())
	got, err = optionalUaeth("daily", "1500000")
	require.NoError(t, err)
	require.Equal(t, "1500000", got.String())
	_, err = optionalUaeth("perPayment", "0")
	require.Error(t, err)
}

func TestCappedGrantsActiveMatchesTheGate(t *testing.T) {
	// aether-1 from the shipped height (331,200), a rehearsal chain from
	// block 1. Other chain IDs never turn it on.
	h := app.CappedSendAuthzHeight
	require.False(t, gates.AfterLaunchAt(gates.MainnetChainID, 331_199, h))
	require.True(t, gates.AfterLaunchAt(gates.MainnetChainID, 331_200, h))
	require.True(t, gates.AfterLaunchAt(gates.RehearsalPrefix+"dev", 1, h))
	require.False(t, gates.AfterLaunchAt("aether-testnet-1", 1_000_000, h))
	require.False(t, gates.AfterLaunchAt("", 1, h))
}
