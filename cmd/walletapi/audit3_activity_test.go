package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// audit3 WAL-3: the window reports that its user typed or clicked
// (POST /api/keyring/activity). That counts as use; it never unlocks.
func TestAudit3_AutoLock_ActivityCountsAndNeverUnlocks(t *testing.T) {
	audit3AutoLockWallet(t)

	code, _ := call(t, handleActivity, "GET", "/api/keyring/activity", "")
	require.Equal(t, http.StatusMethodNotAllowed, code, "a GET can't be activity")

	// Four minutes idle, the user clicks, four more: still open.
	audit3Pass(4 * time.Minute)
	code, out := call(t, handleActivity, "POST", "/api/keyring/activity", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, false, out["locked"])
	audit3Pass(4 * time.Minute)
	require.False(t, audit3Locked(t))

	// Six minutes idle: locked, and a click afterwards doesn't bring the
	// password back.
	audit3Pass(2*time.Minute + time.Second)
	code, out = call(t, handleActivity, "POST", "/api/keyring/activity", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, true, out["locked"], "activity after the lock was due must not revive it")
	code, _ = call(t, handleAccounts, "GET", "/api/accounts", "")
	require.Equal(t, http.StatusLocked, code)
	passMu.RLock()
	gone := unlocked == ""
	passMu.RUnlock()
	require.True(t, gone, "the password is forgotten")

	// Never unlocked at all.
	code, out = call(t, handleActivity, "POST", "/api/keyring/activity", "")
	require.Equal(t, true, out["locked"])
	code, _ = call(t, handleCreateAccount, "POST", "/api/accounts/create", `{"name":"x"}`)
	require.Equal(t, http.StatusLocked, code)
}
