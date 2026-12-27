package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMinOutputRequiredCode(t *testing.T) {
	require.Equal(t, codeMinOutputRequired, minOutputRequiredCode)
}

func TestParseMinOutput(t *testing.T) {
	for in, want := range map[string]string{"382882": "382882", " 382882uosmo ": "382882", "382882 uosmo": "382882", "007": "7"} {
		v, err := parseMinOutput(in, "uosmo")
		require.NoError(t, err, in)
		require.Equal(t, want, v.String(), in)
	}
	v, err := parseMinOutput("", "uosmo")
	require.NoError(t, err)
	require.True(t, v.IsNil(), "an empty one is no floor, not zero")
	for _, in := range []string{"0", "000", "-5", "+5", "0x10", "1e6", "1.5", "382882uaeth", "uosmo", "12 34", "1_000", strings.Repeat("9", 41)} {
		_, err := parseMinOutput(in, "uosmo")
		requireCode(t, err, codeInvalidAmount)
	}
}
