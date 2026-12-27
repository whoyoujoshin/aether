package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
)

func TestCheckServedSharing(t *testing.T) {
	const aeth, base = "aether1payee", "0xPayee"
	for _, c := range []struct {
		name               string
		dir                string
		allow, exact, usdc bool
		refused, warned    bool
	}{
		{name: "exact, no folder", exact: true, refused: true},
		{name: "base, no folder", usdc: true, refused: true},
		{name: "exact and base, no folder", exact: true, usdc: true, refused: true},
		{name: "exact, no folder, allowed", exact: true, allow: true, warned: true},
		{name: "base, no folder, allowed", usdc: true, allow: true, warned: true},
		{name: "exact, folder", dir: "/claims", exact: true},
		{name: "base, folder", dir: "/claims", usdc: true},
		{name: "folder and allowed", dir: "/claims", exact: true, allow: true},
		{name: "memo only", exact: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			warning, err := checkServedSharing(c.dir, c.allow, c.exact, c.usdc, aeth, base)
			if c.refused {
				require.ErrorContains(t, err, "--settlement-claims is required")
				require.ErrorContains(t, err, aeth)
				if c.usdc {
					require.ErrorContains(t, err, base)
				}
				return
			}
			require.NoError(t, err)
			require.Equal(t, c.warned, warning != "", warning)
		})
	}
}

// Two paywall processes given one folder share the record whichever
// schemes each offers: the store main gives a paywall as ServedTx is the
// folder's, with or without the exact scheme.
func TestServedSharing_OneFolderIsOneRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "claims")
	a, err := openServed(dir)
	require.NoError(t, err)
	b, err := openServed(dir)
	require.NoError(t, err)
	key := paywall.ServedTxKey("abc123")
	require.True(t, a.Redeem(key, time.Time{}))
	require.False(t, b.Redeem(key, time.Time{}), "a second process with the same folder didn't see the first one's record")
	require.False(t, b.Redeem(paywall.ServedTxKey("ABC123"), time.Time{}))

	other, err := openServed(filepath.Join(t.TempDir(), "claims"))
	require.NoError(t, err)
	require.True(t, other.Redeem(key, time.Time{}), "separate folders are separate records: the configuration the paywall refuses to guess at")
}
