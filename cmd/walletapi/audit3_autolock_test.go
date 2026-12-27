package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/osmo"
)

// audit3 WAL-3: the window reads on timers (GET /api/osmosis every 20 to
// 60 s, the account list, balances). Reading must not count as use, or a
// wallet left open never locks itself.

// audit3Polls are the read-only routes: everything the window fetches on
// a timer or when a screen opens, without its user asking for anything to
// be done.
var audit3Polls = []struct {
	name string
	h    func() http.HandlerFunc
	path string
}{
	{"osmosis", func() http.HandlerFunc { return handleOsmosis }, "/api/osmosis"},
	{"osmosis quote", func() http.HandlerFunc { return handleOsmosisQuote }, "/api/osmosis/quote?usdc=2500000"},
	{"osmosis job status", func() http.HandlerFunc { return handleOsmosisBuyStatus }, "/api/osmosis/buy/status?id=none"},
	{"keyring", func() http.HandlerFunc { return handleKeyring }, "/api/keyring"},
	{"network", func() http.HandlerFunc { return handleNetwork }, "/api/network"},
	{"accounts", func() http.HandlerFunc { return handleAccounts }, "/api/accounts"},
	{"account", func() http.HandlerFunc { return handleAccount }, "/api/account?name=main"},
	{"grants", func() http.HandlerFunc { return handleGrants }, "/api/grants?name=main"},
	{"accountauth", func() http.HandlerFunc { return handleAccountAuth }, "/api/accountauth?name=main"},
	{"location", func() http.HandlerFunc { return handleLocation }, "/api/location?name=main"},
	{"mine status", func() http.HandlerFunc { return handleMineStatus }, "/api/mine/status"},
}

// audit3AutoLockWallet is an unlocked wallet with a five-minute lock, an
// account and an Osmosis account, whose node, explorer and Osmosis are
// local stand-ins (nothing leaves this machine).
func audit3AutoLockWallet(t *testing.T) {
	t.Helper()
	encryptedWallet(t)
	origCfg, origChannel, origAfter, origGRPC, origExplorer := osmoCfg, osmosisChannel, lockAfter, grpcEndpoint, explorerURL
	osmosisChannel = "channel-0"
	osmoCfg = osmo.Mainnet()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/cosmos/bank/v1beta1/balances/"):
			io.WriteString(w, `{"balances":[{"denom":"uosmo","amount":"90000"}]}`)
		case strings.Contains(r.URL.Path, "/estimate/single_pool_swap_exact_amount_in"):
			io.WriteString(w, `{"token_out_amount":"4970000"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	osmoCfg.REST = []string{srv.URL}
	grpcEndpoint = "127.0.0.1:1" // nothing listens: the node part of a read fails at once
	explorerURL = srv.URL
	t.Cleanup(func() {
		srv.Close()
		osmoCfg, osmosisChannel, grpcEndpoint, explorerURL = origCfg, origChannel, origGRPC, origExplorer
		passMu.Lock()
		lockAfter = origAfter
		passMu.Unlock()
	})
	code, _ := call(t, handleUnlock, "POST", "/api/keyring/unlock", `{"password":"correct horse"}`)
	require.Equal(t, http.StatusOK, code)
	code, _ = call(t, handleCreateAccount, "POST", "/api/accounts/create", `{"name":"main"}`)
	require.Equal(t, http.StatusOK, code)
	code, out := call(t, handleOsmosisCreate, "POST", "/api/osmosis/create", "")
	require.Equal(t, http.StatusOK, code, out)
	code, _ = call(t, handleLockAfter, "POST", "/api/keyring/lock-after", `{"minutes":5}`)
	require.Equal(t, http.StatusOK, code)
}

// audit3Pass is d of time passing with nobody at the wallet: the clock
// the auto-lock reads moves on, as if lastUse were that much longer ago.
func audit3Pass(d time.Duration) {
	passMu.Lock()
	lastUse = lastUse.Add(-d)
	passMu.Unlock()
}

func audit3Locked(t *testing.T) bool {
	t.Helper()
	passMu.RLock()
	defer passMu.RUnlock()
	return unlocked == "" || (lockAfter > 0 && time.Since(lastUse) > lockAfter)
}

// Three lock-after periods in which the window only polls: the wallet
// has to have locked. Each route is tried alone, so the one that keeps
// the wallet open is named.
func TestAudit3_AutoLock_PollingIsNotUse(t *testing.T) {
	for _, poll := range audit3Polls {
		t.Run(poll.name, func(t *testing.T) {
			audit3AutoLockWallet(t)
			// Fifteen minutes, polled every minute (Home's rate; Buy polls
			// every 20 s), with a five-minute lock.
			for i := 0; i < 15; i++ {
				audit3Pass(time.Minute)
				call(t, poll.h(), "GET", poll.path, "")
			}
			if !audit3Locked(t) {
				t.Fatalf("after three lock-after periods (15 min with a 5-minute lock) in which the window only polled GET %s, the wallet is still unlocked", poll.path)
			}
			code, out := call(t, handleCreateAccount, "POST", "/api/accounts/create", `{"name":"later"}`)
			require.Equal(t, http.StatusLocked, code, "a key is still usable after it should have locked: %v", out)
			_, out = call(t, handleKeyring, "GET", "/api/keyring", "")
			require.Equal(t, true, out["locked"])
		})
	}
}

// All of them together, as the window does on Home and Buy.
func TestAudit3_AutoLock_AWindowLeftOpenLocks(t *testing.T) {
	audit3AutoLockWallet(t)
	for i := 0; i < 15; i++ {
		audit3Pass(time.Minute)
		for _, poll := range audit3Polls {
			call(t, poll.h(), "GET", poll.path, "")
		}
	}
	if !audit3Locked(t) {
		t.Fatal("after three lock-after periods with only the window's polling, the wallet is still unlocked")
	}
	code, _ := call(t, handleOsmosis, "GET", "/api/osmosis", "")
	require.Equal(t, http.StatusLocked, code)
}

// Something the user does still counts: four minutes of polling, an
// action, four more minutes of polling, and the wallet is open (eight
// minutes after unlocking, four after the action); two more and it locks.
func TestAudit3_AutoLock_AnActionStillCounts(t *testing.T) {
	audit3AutoLockWallet(t)
	idle := func(minutes int) {
		for i := 0; i < minutes; i++ {
			audit3Pass(time.Minute)
			for _, poll := range audit3Polls {
				call(t, poll.h(), "GET", poll.path, "")
			}
		}
	}
	idle(4)
	code, out := call(t, handleCreateAccount, "POST", "/api/accounts/create", `{"name":"second"}`)
	require.Equal(t, http.StatusOK, code, out)
	idle(4)
	require.False(t, audit3Locked(t), "an action four minutes ago keeps a five-minute lock open")
	code, _ = call(t, handleAccounts, "GET", "/api/accounts", "")
	require.Equal(t, http.StatusOK, code)
	idle(2)
	if !audit3Locked(t) {
		t.Fatal("six minutes after the last action, with only polling since, the wallet is still unlocked")
	}
}
