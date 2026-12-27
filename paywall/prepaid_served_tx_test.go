package paywall

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"
)

// prepaidAt is a prepaid paywall for service "weather" paid to seller(),
// on chain, keeping balances in led and its served records in store.
func prepaidAt(t *testing.T, chain *fakeLedger, led Ledger, store RedeemedStore) *prepaidHarness {
	t.Helper()
	h := &harness{t: t, ledger: chain, now: time.Now()}
	p, err := New(Config{
		PayTo: seller(), Price: math.NewInt(10_000), Network: "aether-testnet-1",
		Lookup: chain.lookup, Now: func() time.Time { return h.now }, Store: store,
		Prepaid: &PrepaidConfig{Ledger: led, Service: "weather", MinDeposit: math.NewInt(30_000)},
	})
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.Handle("/api/", p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.served++
		fmt.Fprintf(w, "ok %s %s", r.URL.Path, body)
	})))
	h.srv = httptest.NewServer(mux)
	t.Cleanup(h.srv.Close)
	fl, _ := led.(*FileLedger)
	return &prepaidHarness{harness: h, ledger: fl, payTo: seller(), pw: p}
}

func fileLedger(t *testing.T, path string) *FileLedger {
	t.Helper()
	led, err := NewFileLedger(path)
	require.NoError(t, err)
	return led
}

func fileStore(t *testing.T, dir string) *FileRedeemed {
	t.Helper()
	s, err := OpenFileRedeemed(dir)
	require.NoError(t, err)
	return s
}

// Two paywalls paid to one address were given one service name and a
// ledger each (the configuration PrepaidConfig.Service warns against).
// They share the store of served transactions. One deposit, named at
// both, was credited by both: one send bought two balances.
func TestPrepaidDeposit_CreditedOnceAcrossLedgersSharingAStore(t *testing.T) {
	chain := a3Ledger()
	dir := t.TempDir()
	store := fileStore(t, filepath.Join(dir, "served"))
	a := prepaidAt(t, chain, fileLedger(t, filepath.Join(dir, "a.json")), store)
	b := prepaidAt(t, chain, fileLedger(t, filepath.Join(dir, "b.json")), store)
	agent := newAgentKey(t)
	const dep = "DEP0001"
	a.deposit(dep, agent.address, 50_000)

	resp, body := a.do(signedReq{key: agent, path: "/api/x", requestID: "r1", deposit: dep})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, "40000", balanceOf(t, resp))

	resp, body = b.do(signedReq{key: agent, path: "/api/x", requestID: "r1", deposit: dep})
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode, "one deposit was credited by two ledgers: %s", body)
	require.Contains(t, body, ErrAlreadyRedeemed)
	bal, err := b.ledger.Balance(agent.address)
	require.NoError(t, err)
	require.True(t, bal.IsZero(), "the second ledger credited %s for a deposit already credited elsewhere", bal)
	require.Equal(t, 0, b.served)

	// The ledger that credited it is still told about it as often as the
	// client likes, and credits it once.
	resp, body = a.do(signedReq{key: agent, path: "/api/x", requestID: "r2", deposit: dep})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, "30000", balanceOf(t, resp))
}

// A credited deposit holds the transaction's shared record, the one the
// memo and exact schemes claim: the transaction can buy nothing else at
// any paywall sharing the store, whatever its memo.
func TestPrepaidDeposit_ClaimsTheSharedServedRecord(t *testing.T) {
	chain := a3Ledger()
	dir := t.TempDir()
	store := fileStore(t, filepath.Join(dir, "served"))
	a := prepaidAt(t, chain, fileLedger(t, filepath.Join(dir, "a.json")), store)
	agent := newAgentKey(t)
	const dep = "DEP0002"
	a.deposit(dep, agent.address, 50_000)
	resp, body := a.do(signedReq{key: agent, path: "/api/x", requestID: "r1", deposit: "dep0002"}) // as a node answers for it
	require.Equal(t, http.StatusOK, resp.StatusCode, body)

	require.False(t, store.Redeem(ServedTxKey(dep), time.Time{}),
		"a credited deposit left the transaction's served record unclaimed: another scheme could still be shown it")
	require.False(t, store.Redeem(ServedTxKey("dep0002"), time.Time{}))
}

// A transaction already used for a response (its record claimed by the
// memo or exact scheme, here or at another paywall sharing the store) is
// not credited as a deposit.
func TestPrepaidDeposit_RefusedForATransactionAlreadyServed(t *testing.T) {
	chain := a3Ledger()
	dir := t.TempDir()
	store := fileStore(t, filepath.Join(dir, "served"))
	a := prepaidAt(t, chain, fileLedger(t, filepath.Join(dir, "a.json")), store)
	agent := newAgentKey(t)
	const dep = "DEP0003"
	a.deposit(dep, agent.address, 50_000)
	require.True(t, store.Redeem(ServedTxKey(dep), time.Time{})) // as serveExactPaid and the memo scheme claim it

	a.refused(signedReq{key: agent, path: "/api/x", requestID: "r1", deposit: dep}, ErrAlreadyRedeemed)
	bal, err := a.ledger.Balance(agent.address)
	require.NoError(t, err)
	require.True(t, bal.IsZero(), "a transaction already used for a response was credited as a deposit (%s)", bal)
}

// The record and the ledger outlive the process: after a restart the
// deposit is still credited once here and refused there.
func TestPrepaidDeposit_SharedRecordSurvivesARestart(t *testing.T) {
	chain := a3Ledger()
	dir := t.TempDir()
	served := filepath.Join(dir, "served")
	agent := newAgentKey(t)
	const dep = "DEP0004"

	a := prepaidAt(t, chain, fileLedger(t, filepath.Join(dir, "a.json")), fileStore(t, served))
	a.deposit(dep, agent.address, 50_000)
	resp, body := a.do(signedReq{key: agent, path: "/api/x", requestID: "r1", deposit: dep})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)

	// Both start again from their files.
	a = prepaidAt(t, chain, fileLedger(t, filepath.Join(dir, "a.json")), fileStore(t, served))
	b := prepaidAt(t, chain, fileLedger(t, filepath.Join(dir, "b.json")), fileStore(t, served))
	resp, body = a.do(signedReq{key: agent, path: "/api/x", requestID: "r2", deposit: dep})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, "30000", balanceOf(t, resp), "credited again after a restart")
	b.refused(signedReq{key: agent, path: "/api/x", requestID: "r1", deposit: dep}, ErrAlreadyRedeemed)
}

// failingLedger fails Credit until told otherwise.
type failingLedger struct {
	*FileLedger
	fail bool
}

func (l *failingLedger) Credit(tx, account string, amount math.Int) (math.Int, bool, error) {
	if l.fail {
		return math.Int{}, false, errors.New("disk full")
	}
	return l.FileLedger.Credit(tx, account, amount)
}

// A credit that fails gives the claim back: the deposit can be named
// again once the ledger works, and isn't lost.
func TestPrepaidDeposit_FailedCreditReleasesTheClaim(t *testing.T) {
	chain := a3Ledger()
	dir := t.TempDir()
	store := fileStore(t, filepath.Join(dir, "served"))
	led := &failingLedger{FileLedger: fileLedger(t, filepath.Join(dir, "a.json")), fail: true}
	a := prepaidAt(t, chain, led, store)
	agent := newAgentKey(t)
	const dep = "DEP0006"
	a.deposit(dep, agent.address, 50_000)

	resp, body := a.do(signedReq{key: agent, path: "/api/x", requestID: "r1", deposit: dep})
	require.Equal(t, http.StatusInternalServerError, resp.StatusCode, body)
	require.True(t, store.Redeem(ServedTxKey(dep), time.Time{}), "a failed credit kept the transaction's record")
	store.Release(ServedTxKey(dep))

	led.fail = false
	resp, body = a.do(signedReq{key: agent, path: "/api/x", requestID: "r1", deposit: dep})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, "40000", balanceOf(t, resp))
}
