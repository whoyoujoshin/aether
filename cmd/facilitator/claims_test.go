package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPrepareClaimsRequireNeedsADirectory(t *testing.T) {
	_, _, err := prepareClaims("", true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "--require-claims")
}

func TestPrepareClaimsEmptyWithoutRequireIsMemory(t *testing.T) {
	store, mode, err := prepareClaims("", false)
	require.NoError(t, err)
	require.Equal(t, "memory", mode)
	require.NotNil(t, store)
}

func TestPrepareClaimsOpensAWritableDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "claims")
	store, mode, err := prepareClaims(dir, true)
	require.NoError(t, err)
	require.Equal(t, "durable", mode)
	require.NotNil(t, store)
	require.NoError(t, probeClaimsDir(dir))
}

func TestPrepareClaimsRefusesAnUnwritableDirectory(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, _, err := prepareClaims(dir, true)
	require.Error(t, err)
}

func TestPrepareClaimsRefusesAFileAsTheDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
	_, _, err := prepareClaims(path, true)
	require.Error(t, err)
}

func TestProbeClaimsDirFailsWhenMissing(t *testing.T) {
	err := probeClaimsDir(filepath.Join(t.TempDir(), "missing"))
	require.Error(t, err)
}
