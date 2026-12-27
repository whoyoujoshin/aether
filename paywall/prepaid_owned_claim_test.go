package paywall

import (
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// A crash after the claim and before the credit doesn't lose the
// deposit: the claim names the ledger that made it, which finishes the
// credit when the deposit is named again. No other ledger can.
func TestPrepaidDeposit_CreditCutShortIsFinishedByItsOwnLedger(t *testing.T) {
	chain := a3Ledger()
	dir := t.TempDir()
	store := fileStore(t, filepath.Join(dir, "served"))
	a := prepaidAt(t, chain, fileLedger(t, filepath.Join(dir, "a.json")), store)
	b := prepaidAt(t, chain, fileLedger(t, filepath.Join(dir, "b.json")), store)
	require.NotEqual(t, a.pw.depositOwner, b.pw.depositOwner, "two ledgers under one service name must not share a name")
	agent := newAgentKey(t)
	const dep = "DEP0005"
	a.deposit(dep, agent.address, 50_000)

	// The claim was made; the process died before the ledger was written.
	require.True(t, a.pw.claimTxFor(dep, a.pw.depositOwner))

	b.refused(signedReq{key: agent, path: "/api/x", requestID: "r1", deposit: dep}, ErrAlreadyRedeemed)
	resp, body := a.do(signedReq{key: agent, path: "/api/x", requestID: "r1", deposit: dep})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, "40000", balanceOf(t, resp))
}

// An owned record: its owner may claim it again, nobody else may, a plain
// claim never can, and of many claiming at once exactly one owner wins.
func TestOwnedRecords(t *testing.T) {
	stores := map[string]RedeemedStore{
		"file":      fileStore(t, t.TempDir()),
		"memory":    NewMemoryStore(),
		"permanent": newPermanentStore(),
	}
	for name, s := range stores {
		t.Run(name, func(t *testing.T) {
			o := s.(ownedRedeemer)
			require.True(t, o.RedeemAs("k", "alice", servedTxForever))
			require.True(t, o.RedeemAs("k", "alice", servedTxForever), "the owner claims its own record again")
			require.False(t, o.RedeemAs("k", "bob", servedTxForever))
			require.False(t, s.Redeem("k", servedTxForever), "a plain claim of an owned record")

			require.True(t, s.Redeem("plain", servedTxForever))
			require.False(t, o.RedeemAs("plain", "alice", servedTxForever), "a record claimed plainly has no owner")

			s.Release("k")
			require.True(t, o.RedeemAs("k", "bob", servedTxForever), "a released record is free")

			var wg sync.WaitGroup
			wins := make([]bool, 16)
			for i := range wins {
				wg.Add(1)
				go func() {
					defer wg.Done()
					wins[i] = o.RedeemAs("race", fmt.Sprintf("owner-%d", i), servedTxForever)
				}()
			}
			wg.Wait()
			won := 0
			for _, w := range wins {
				if w {
					won++
				}
			}
			require.Equal(t, 1, won, "exactly one owner claims a record")
		})
	}
}
