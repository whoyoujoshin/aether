package app_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/quest"
)

// The guard lets the services' keyless addresses be credited: the ones
// the services themselves send memos to.
func TestRecipientGuard_KeylessServiceAddresses(t *testing.T) {
	var got []string
	for _, a := range app.KeylessServiceAddresses() {
		require.Len(t, a, 20)
		got = append(got, a.String())
	}
	require.ElementsMatch(t, []string{directory.Address(), jobs.Address(), quest.Address()}, got)
}

// Bonds pay the job board's keyless address: the one jobs reads them by.
func TestBondTake_PayeeIsTheJobBoard(t *testing.T) {
	require.Equal(t, jobs.Address(), app.JobBoardAddress())
}
