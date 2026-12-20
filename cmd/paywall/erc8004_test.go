package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseERC8004Agent(t *testing.T) {
	a, err := parseERC8004Agent("8453:1237117")
	require.NoError(t, err)
	require.Equal(t, "eip155:8453:0x8004A169FB4a3325136EB29fA0ceB6D2e539a432", a.Registry)
	require.Equal(t, "1237117", a.AgentID)
	a, err = parseERC8004Agent("84532:7")
	require.NoError(t, err)
	require.Equal(t, "eip155:84532:0x8004A818BFB912233c491871b3d84c89A494BD9e", a.Registry, "Base Sepolia's registry")
	for _, bad := range []string{"", "1237117", "base:1", "0:5", "8453:-1", "8453:x"} {
		_, err := parseERC8004Agent(bad)
		require.Error(t, err, bad)
	}
}
