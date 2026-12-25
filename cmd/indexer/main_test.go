package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunRequiresChainID(t *testing.T) {
	err := run([]string{"-db", t.TempDir() + "/x.db"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "chain-id")
}

func TestRunRejectsUnknownFlag(t *testing.T) {
	err := run([]string{"-chain-id", "aether-1", "-nope"})
	require.Error(t, err)
}
