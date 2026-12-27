package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// audit3 WAL-1: the arithmetic of the floor (the end-to-end tests are in
// audit3_osmosis_minout_test.go).
func TestAudit3_SwapMinimum(t *testing.T) {
	min, err := swapMinimum(sdkInt(1000), sdkInt(980), 1, "u")
	require.NoError(t, err)
	require.Equal(t, "990", min.String())
	min, err = swapMinimum(sdkInt(1000), sdkInt(995), 1, "u")
	require.NoError(t, err)
	require.Equal(t, "995", min.String(), "the floor, not 1% under the estimate")
	min, err = swapMinimum(sdkInt(1000), sdkInt(1000), 50, "u")
	require.NoError(t, err)
	require.Equal(t, "1000", min.String())
	_, err = swapMinimum(sdkInt(999), sdkInt(1000), 1, "u")
	require.ErrorIs(t, err, errUnderFloor)
	_, err = swapMinimum(sdkInt(1000), sdkInt(0), 1, "u")
	require.Error(t, err, "no floor")
	_, err = swapMinimum(sdkInt(1000), sdkInt(-5), 1, "u")
	require.Error(t, err)
}
