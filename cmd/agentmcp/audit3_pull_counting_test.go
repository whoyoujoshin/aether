package main

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

// audit3 WAL-6, the chosen design in detail: an allowance counts once, in
// full, when granted; requests under it don't count again; what agentmcp
// can't know is counted on the safe side.

func audit3Allowance(t *testing.T, grantee string) *pullAllowance {
	t.Helper()
	st, err := loadState()
	require.NoError(t, err)
	return st.PullAllowances[grantee]
}

func TestAudit3_Pull_RequestsUnderACountedAllowanceArentCountedAgain(t *testing.T) {
	f := setupAgent(t)
	f.autoInclude = true
	srv, served, _, _ := pullSeller(t, f)

	out, err := fetchPullWith(t, srv.URL+"/q", "k1", "0.1 AETH")
	require.NoError(t, err)
	require.Equal(t, "paid", out.Status, out.Message)
	require.Equal(t, int64(100_000), spent(t), "the allowance, once; not the allowance plus the request")
	require.Equal(t, int64(80_000), audit3Allowance(t, collectorAddr()).Left)

	for _, k := range []string{"k2", "k3"} {
		_, err = fetchPullWith(t, srv.URL+"/q", k, "0.1 AETH")
		require.NoError(t, err)
	}
	require.Equal(t, int64(100_000), spent(t))
	require.Equal(t, int64(40_000), audit3Allowance(t, collectorAddr()).Left)

	// A retry of a served request takes nothing more off it.
	_, err = fetchPullWith(t, srv.URL+"/q", "k3", "0.1 AETH")
	requireCode(t, err, codePaymentAlreadyRedeemed)
	require.Equal(t, int64(40_000), audit3Allowance(t, collectorAddr()).Left)
	require.Equal(t, int64(100_000), spent(t))
	require.Equal(t, int32(3), served.Load())
	require.Len(t, f.broadcasts, 1)
}

// A new allowance to the same seller replaces the old one on chain. It is
// counted in full and the old one's count stays: the seller may have
// collected all of the old one.
func TestAudit3_Pull_AReplacementIsCountedInFull(t *testing.T) {
	f := setupAgent(t)
	f.autoInclude = true
	srv, _, pw, _ := pullSeller(t, f)
	for _, k := range []string{"a", "b"} {
		_, err := fetchPullWith(t, srv.URL+"/q", k, "0.05 AETH")
		require.NoError(t, err)
	}
	require.Equal(t, int64(50_000), spent(t))
	pw.CollectAll() // 0.04 collected: 0.01 left on chain, not enough for a request
	out, err := fetchPullWith(t, srv.URL+"/q", "c", "0.05 AETH")
	require.NoError(t, err)
	require.Equal(t, "paid", out.Status)
	require.Len(t, f.broadcasts, 2)
	require.Equal(t, int64(100_000), spent(t), "both allowances count; the three requests don't count again")
	require.Equal(t, int64(30_000), audit3Allowance(t, collectorAddr()).Left, "the new allowance, less the request it paid")
}

// An allowance this state never counted (granted by an older agentmcp, or
// under another state file) covers nothing: its requests count one by
// one, as they did before.
func TestAudit3_Pull_AnUncountedAllowanceCountsPerRequest(t *testing.T) {
	f := setupAgent(t)
	f.autoInclude = true
	srv, _, _, _ := pullSeller(t, f)
	_, err := fetchPullWith(t, srv.URL+"/q", "k1", "0.1 AETH")
	require.NoError(t, err)

	// The grant is on chain; this state forgets it was counted.
	stateMu.Lock()
	st, err := loadState()
	require.NoError(t, err)
	st.PullAllowances = nil
	st.Events = nil
	require.NoError(t, st.save())
	stateMu.Unlock()
	require.Zero(t, spent(t))

	for _, k := range []string{"k2", "k3"} {
		out, err := fetchPullWith(t, srv.URL+"/q", k, "0.1 AETH")
		require.NoError(t, err)
		require.Equal(t, "paid", out.Status)
	}
	require.Equal(t, int64(40_000), spent(t), "0.02 a request")
	require.Len(t, f.broadcasts, 1, "no new allowance was needed")

	// The same when the counted amount is used up but the server still
	// serves: what is over counts by itself.
	stateMu.Lock()
	st, err = loadState()
	require.NoError(t, err)
	st.PullAllowances = map[string]*pullAllowance{collectorAddr(): {PayTo: sellerAddr(), Left: 10_000, TxHash: "x", Expires: time.Now().Add(pullGrantDays * 24 * time.Hour)}}
	require.NoError(t, st.save())
	stateMu.Unlock()
	_, err = fetchPullWith(t, srv.URL+"/q", "k4", "0.1 AETH")
	require.NoError(t, err)
	require.Equal(t, int64(60_000), spent(t))
	require.Equal(t, int64(10_000), audit3Allowance(t, collectorAddr()).Left, "untouched: it didn't cover the request")

	// One for another payee or another asset covers nothing either.
	st, _ = loadState()
	usdc := wallet.AETH
	usdc.Denom = "ibc/X"
	require.Nil(t, st.countedAllowance(collectorAddr(), recipient(), wallet.AETH, math.NewInt(1), time.Now()))
	require.Nil(t, st.countedAllowance(collectorAddr(), sellerAddr(), usdc, math.NewInt(1), time.Now()))
	require.NotNil(t, st.countedAllowance(collectorAddr(), sellerAddr(), wallet.AETH, math.NewInt(10_000), time.Now()))
	require.Nil(t, st.countedAllowance(collectorAddr(), sellerAddr(), wallet.AETH, math.NewInt(10_001), time.Now()))
	require.Nil(t, st.countedAllowance(collectorAddr(), sellerAddr(), wallet.AETH, math.NewInt(1), time.Now().Add(8*24*time.Hour)), "expired")
}

// An allowance the node refuses, or that fails in its block, granted
// nothing: it stops counting.
func TestAudit3_Pull_AnAllowanceThatDidntHappenIsntCounted(t *testing.T) {
	f := setupAgent(t)
	srv, _, _, _ := pullSeller(t, f)

	f.checkTxCode = 5 // refused at broadcast
	_, err := fetchPullWith(t, srv.URL+"/q", "a", "0.1 AETH")
	require.Error(t, err)
	require.Zero(t, spent(t), "a refused allowance isn't counted")
	require.Nil(t, audit3Allowance(t, collectorAddr()))

	// Signed and waiting for a block: counted from the moment it's signed.
	out, err := fetchPullWith(t, srv.URL+"/q", "a", "0.1 AETH")
	require.NoError(t, err)
	require.Equal(t, "payment_pending", out.Status)
	require.Equal(t, int64(100_000), spent(t))

	// It fails in its block.
	f.include(out.Payment.GrantTxHash, 11)
	_, err = fetchPullWith(t, srv.URL+"/q", "a", "0.1 AETH")
	if err == nil {
		// The follow-up found it failed and granted a fresh one.
		require.Equal(t, int64(100_000), spent(t), "only the live allowance counts")
	} else {
		require.Zero(t, spent(t), "a failed allowance isn't counted")
		require.Nil(t, audit3Allowance(t, collectorAddr()))
	}
}

// The daily limit is checked before the owner is asked to approve, and
// the per-transaction limit still applies.
func TestAudit3_Pull_LimitsComeBeforeApproval(t *testing.T) {
	f := setupAgent(t)
	f.autoInclude = true
	setupApprovals(t, 50_000)
	// 4.95 AETH already committed today.
	stateMu.Lock()
	st, err := loadState()
	require.NoError(t, err)
	st.Events = append(st.Events, newSpend(time.Now(), wallet.AETH, 4_950_000, "filler"))
	require.NoError(t, st.save())
	stateMu.Unlock()
	srv, _, _, _ := pullSeller(t, f)
	before := len(f.broadcasts)
	_, err = fetchPullWith(t, srv.URL+"/q", "a", "0.1 AETH") // 4.95 + 0.1 > 5
	requireCode(t, err, codeDailyLimit)
	st, _ = loadState()
	require.Empty(t, st.Approvals, "the owner isn't asked about an allowance the limit refuses")
	require.Len(t, f.broadcasts, before)

	_, err = fetchPullWith(t, srv.URL+"/q", "b", "2 AETH")
	requireCode(t, err, codePerTxLimit)
}
