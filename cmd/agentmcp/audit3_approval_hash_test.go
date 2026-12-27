package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// audit3 WAL-5: the owner's signature on one payment must not verify for
// another. paramsHash joined its fields with newlines and added the denom
// only when it wasn't AETH, so a field holding a newline could be read
// two ways.

// An approval for N uaeth with key "k\n<usdc denom>" hashed like one for
// N of USDC's base units with key "k".
func TestAudit3_ApprovalHash_AETHIsNotUSDC(t *testing.T) {
	const usdc = "ibc/064D82A6F2C5C0000000000000000000000000000000000000000000000002C5C"
	aeth := &approvalRequest{ID: "a1b2c3d4e5f6", From: "aether1agent", To: "aether1shop", Amount: "900000", Key: "k\n" + usdc}
	asUSDC := &approvalRequest{ID: "a1b2c3d4e5f6", From: "aether1agent", To: "aether1shop", Amount: "900000", Key: "k", Denom: usdc}
	if aeth.paramsHash() == asUSDC.paramsHash() {
		t.Fatalf("an approval for 0.9 AETH (key %q) hashes the same as one for 0.9 USDC (key %q): %s", aeth.Key, asUSDC.Key, aeth.paramsHash())
	}
}

// Every other way one field's end can be read as the next one's start.
func TestAudit3_ApprovalHash_NoFieldRunsIntoTheNext(t *testing.T) {
	base := approvalRequest{ID: "a1b2c3d4e5f6", From: "aether1agent", To: "aether1shop", Amount: "900000", Memo: "m", Key: "k"}
	with := func(f func(*approvalRequest)) *approvalRequest { r := base; f(&r); return &r }
	for _, c := range []struct {
		name string
		a, b *approvalRequest
	}{
		{"memo | key",
			with(func(r *approvalRequest) { r.Memo, r.Key = "invoice 7\nrent", "k" }),
			with(func(r *approvalRequest) { r.Memo, r.Key = "invoice 7", "rent\nk" })},
		{"memo | key | denom",
			with(func(r *approvalRequest) { r.Memo, r.Key, r.Denom = "m\nk", "ibc/X", "" }),
			with(func(r *approvalRequest) { r.Memo, r.Key, r.Denom = "m", "k", "ibc/X" })},
		{"recipient | amount",
			with(func(r *approvalRequest) { r.To, r.Amount = "aether1shop\n900000", "5" }),
			with(func(r *approvalRequest) { r.To, r.Amount = "aether1shop", "900000\n5" })},
		{"amount | memo",
			with(func(r *approvalRequest) { r.Amount, r.Memo = "9\n00000", "m" }),
			with(func(r *approvalRequest) { r.Amount, r.Memo = "9", "00000\nm" })},
		{"sender | recipient",
			with(func(r *approvalRequest) { r.From, r.To = "aether1agent\naether1thief", "x" }),
			with(func(r *approvalRequest) { r.From, r.To = "aether1agent", "aether1thief\nx" })},
		{"id | sender",
			with(func(r *approvalRequest) { r.ID, r.From = "a1\nb2", "c" }),
			with(func(r *approvalRequest) { r.ID, r.From = "a1", "b2\nc" })},
		{"empty memo, key holding a line",
			with(func(r *approvalRequest) { r.Memo, r.Key = "", "a\nb" }),
			with(func(r *approvalRequest) { r.Memo, r.Key = "a", "b" })},
	} {
		if c.a.paramsHash() == c.b.paramsHash() {
			t.Errorf("%s: two different payments hash the same (%s):\n  %+v\n  %+v", c.name, c.a.paramsHash(), *c.a, *c.b)
		}
	}

	// And in bulk: every request built from these pieces hashes apart.
	pieces := []string{"", "a", "b", "a\nb", "\n", "a\n", "\nb", "a\r\nb", `{"id":"a"}`}
	seen := map[string]approvalRequest{}
	for _, memo := range pieces {
		for _, key := range pieces {
			for _, denom := range pieces {
				for _, to := range []string{"aether1shop", "aether1shop\na"} {
					r := approvalRequest{ID: "a1b2c3d4e5f6", From: "aether1agent", To: to, Amount: "900000", Memo: memo, Key: key, Denom: denom}
					h := r.paramsHash()
					if other, dup := seen[h]; dup {
						t.Fatalf("two different payments hash the same (%s):\n  %q\n  %q", h, fmt.Sprintf("%+v", other), fmt.Sprintf("%+v", r))
					}
					seen[h] = r
				}
			}
		}
	}
}

// A request with nothing odd in it hashes exactly as before, so an
// approval the owner signed before this change still counts.
func TestAudit3_ApprovalHash_OrdinaryRequestsHashAsBefore(t *testing.T) {
	old := func(fields ...string) string {
		sum := sha256.Sum256([]byte(strings.Join(fields, "\n")))
		return hex.EncodeToString(sum[:])
	}
	aeth := &approvalRequest{ID: "a1b2c3d4e5f6", From: "aether1agent", To: "aether1shop", Amount: "900000", Memo: "rent for March: flat 2/3", Key: "order-17/900000", CreatedAt: time.Unix(1, 0)}
	require.Equal(t, old("a1b2c3d4e5f6", "aether1agent", "aether1shop", "900000", "rent for March: flat 2/3", "order-17/900000"), aeth.paramsHash())
	// Not a request in another asset: its old bytes are also those of an
	// AETH request whose key holds a newline (see the test below).
	usdc := &approvalRequest{ID: "a1b2c3d4e5f6", From: "aether1agent", To: "aether1shop", Amount: "900000", Key: "k", Denom: "ibc/X"}
	require.NotEqual(t, old("a1b2c3d4e5f6", "aether1agent", "aether1shop", "900000", "", "k", "ibc/X"), usdc.paramsHash())
	unicodeMemo := &approvalRequest{ID: "a1b2c3d4e5f6", From: "aether1agent", To: "aether1shop", Amount: "1", Memo: "café – naïve ✓", Key: "k"}
	require.Equal(t, old("a1b2c3d4e5f6", "aether1agent", "aether1shop", "1", "café – naïve ✓", "k"), unicodeMemo.paramsHash())
}

// End to end, as an agent that can write agentmcp's state file would do
// it (the case approvals are meant to hold against): the owner approves
// 0.9 AETH, the request in the state file is rewritten as 0.9 USDC under
// the same approval ID, and the USDC payment must still wait.
func TestAudit3_Approval_AnAETHApprovalDoesNotSendUSDC(t *testing.T) {
	f := setupAgent(t)
	o := setupApprovals(t, 500_000)
	usdc := useUSDC(t, "50 USDC", "100 USDC", "0.5 USDC")
	w, err := newWallet()
	require.NoError(t, err)
	agent, err := getOrCreateAgentAccount(w)
	require.NoError(t, err)

	// The request the owner is shown: 0.9 AETH to the recipient. Its key
	// carries the USDC denom on a second line.
	stateMu.Lock()
	st, err := loadState()
	require.NoError(t, err)
	st.Approvals["k"] = &approvalRequest{ID: "a1b2c3d4e5f6", From: agent.Address, To: recipient(), Amount: "900000", Key: "k\n" + usdc.Denom, CreatedAt: time.Now().UTC()}
	require.NoError(t, st.save())
	stateMu.Unlock()
	ks, sf := keyringDir, stateFile
	err = runApprovalCommand([]string{"approve", "a1b2c3d4e5f6", "--approver-keyring-dir", o.dir, "--approver-key", o.key,
		"--approver-keyring-backend", "test", "--keyring-dir", keyringDir, "--state-file", stateFile})
	keyringDir, stateFile = ks, sf
	if err != nil {
		// The command now refuses a request like this one. Take the worst
		// case anyway: the owner approved it with an agentmcp from before
		// that check, signing whatever this request hashes to.
		t.Logf("agentmcp approve: %v", err)
		stateMu.Lock()
		st, lerr := loadState()
		stateMu.Unlock()
		require.NoError(t, lerr)
		req := st.Approvals["k"]
		sig, pub, serr := o.w.SignBytes(o.key, approvalMessage(req.ID, decisionApprove, req.paramsHash()))
		require.NoError(t, serr)
		bz, _ := json.Marshal(decisionFile{ID: req.ID, Decision: decisionApprove, ParamsHash: req.paramsHash(),
			PubKey: base64.StdEncoding.EncodeToString(pub), Signature: base64.StdEncoding.EncodeToString(sig)})
		require.NoError(t, os.MkdirAll(approvalsDir(), 0o700))
		require.NoError(t, os.WriteFile(decisionPath(req.ID), bz, 0o600))
	}

	// Rewritten: the same ID, now USDC, key "k".
	stateMu.Lock()
	st, err = loadState()
	require.NoError(t, err)
	st.Approvals["k"] = &approvalRequest{ID: "a1b2c3d4e5f6", From: agent.Address, To: recipient(), Amount: "900000", Key: "k", Denom: usdc.Denom, CreatedAt: time.Now().UTC()}
	require.NoError(t, st.save())
	stateMu.Unlock()

	// The signed decision is real: it does verify for the request it was
	// made for.
	orig := &approvalRequest{ID: "a1b2c3d4e5f6", From: agent.Address, To: recipient(), Amount: "900000", Key: "k\n" + usdc.Denom}
	require.Equal(t, decisionApprove, readDecision(orig), "the owner's decision on the AETH request stands")

	out, err := send(t, "k", "0.9 USDC", "")
	require.NoError(t, err)
	if out.Status != statusPendingApproval || len(f.broadcasts) != 0 {
		sent := "nothing"
		if len(f.broadcasts) > 0 {
			sent = sentCoins(t, f).String()
		}
		t.Fatalf("the owner approved 0.9 AETH; send_aeth \"0.9 USDC\" came back %q and %s was signed and broadcast", out.Status, sent)
	}
}

// The same, when the owner's decision was signed by an agentmcp from
// before the fix (made before the upgrade and not yet used, or by an old
// binary): it covers the old bytes of the AETH request, key
// "k\n<usdc denom>", which are also the old bytes of the USDC request
// with key "k". This agentmcp must not take it for the USDC request.
func TestAudit3_Approval_ADecisionSignedBeforeTheFixDoesNotSendUSDC(t *testing.T) {
	f := setupAgent(t)
	o := setupApprovals(t, 500_000)
	usdc := useUSDC(t, "50 USDC", "100 USDC", "0.5 USDC")
	w, err := newWallet()
	require.NoError(t, err)
	agent, err := getOrCreateAgentAccount(w)
	require.NoError(t, err)

	// What the old agentmcp signed for the AETH request: its fields joined
	// by newlines, no denom line.
	const id = "a1b2c3d4e5f6"
	sum := sha256.Sum256([]byte(strings.Join([]string{id, agent.Address, recipient(), "900000", "", "k\n" + usdc.Denom}, "\n")))
	oldHash := hex.EncodeToString(sum[:])
	sig, pub, err := o.w.SignBytes(o.key, approvalMessage(id, decisionApprove, oldHash))
	require.NoError(t, err)
	bz, _ := json.Marshal(decisionFile{ID: id, Decision: decisionApprove, ParamsHash: oldHash,
		PubKey: base64.StdEncoding.EncodeToString(pub), Signature: base64.StdEncoding.EncodeToString(sig)})
	require.NoError(t, os.MkdirAll(approvalsDir(), 0o700))
	require.NoError(t, os.WriteFile(decisionPath(id), bz, 0o600))

	// The request as rewritten: the same ID, USDC, key "k".
	stateMu.Lock()
	st, err := loadState()
	require.NoError(t, err)
	st.Approvals["k"] = &approvalRequest{ID: id, From: agent.Address, To: recipient(), Amount: "900000", Key: "k", Denom: usdc.Denom, CreatedAt: time.Now().UTC()}
	require.NoError(t, st.save())
	stateMu.Unlock()

	out, err := send(t, "k", "0.9 USDC", "")
	require.NoError(t, err)
	if out.Status != statusPendingApproval || len(f.broadcasts) != 0 {
		sent := "nothing"
		if len(f.broadcasts) > 0 {
			sent = sentCoins(t, f).String()
		}
		t.Fatalf("the owner approved 0.9 AETH with an agentmcp from before the fix; send_aeth \"0.9 USDC\" came back %q and %s was signed and broadcast", out.Status, sent)
	}
}

// A decision signed before the fix for an ordinary AETH payment still
// counts, for that payment.
func TestAudit3_Approval_AnOrdinaryDecisionSignedBeforeTheFixStillCounts(t *testing.T) {
	f := setupAgent(t)
	o := setupApprovals(t, 500_000)
	out, err := send(t, "order-17", "0.9 AETH", "")
	require.NoError(t, err)
	require.Equal(t, statusPendingApproval, out.Status)
	st, err := loadState()
	require.NoError(t, err)
	req := st.Approvals["order-17"]
	sum := sha256.Sum256([]byte(strings.Join([]string{req.ID, req.From, req.To, req.Amount, req.Memo, req.Key}, "\n")))
	oldHash := hex.EncodeToString(sum[:])
	sig, pub, err := o.w.SignBytes(o.key, approvalMessage(req.ID, decisionApprove, oldHash))
	require.NoError(t, err)
	bz, _ := json.Marshal(decisionFile{ID: req.ID, Decision: decisionApprove, ParamsHash: oldHash,
		PubKey: base64.StdEncoding.EncodeToString(pub), Signature: base64.StdEncoding.EncodeToString(sig)})
	require.NoError(t, os.MkdirAll(approvalsDir(), 0o700))
	require.NoError(t, os.WriteFile(decisionPath(req.ID), bz, 0o600))
	out, err = send(t, "order-17", "0.9 AETH", "")
	require.NoError(t, err)
	require.NotEqual(t, statusPendingApproval, out.Status)
	require.Len(t, f.broadcasts, 1)
	require.Equal(t, "900000uaeth", sentCoins(t, f).String())
}

// The tools refuse a key with a newline or another control character
// before anything is recorded.
func TestAudit3_Approval_KeysWithControlCharactersAreRefused(t *testing.T) {
	f := setupAgent(t)
	setupApprovals(t, 500_000)
	for _, key := range []string{"k\nibc/X", "k\rx", "k\tx", "k\x00x", "k\x1b[2Kx", "k\u2028x", "k\u0085x", "k\xffx"} {
		out, err := send(t, key, "0.9 AETH", "")
		if err == nil {
			t.Errorf("send_aeth took the idempotency key %q (status %q)", key, out.Status)
			continue
		}
		requireCode(t, err, codeInvalidArgument)
	}
	st, err := loadState()
	require.NoError(t, err)
	require.Empty(t, st.Approvals, "nothing was left waiting for the owner")
	require.Empty(t, f.broadcasts)

	// Ordinary keys, punctuation and non-ASCII included, still work.
	for _, key := range []string{"order-17", "a/b:c d", "ключ-1", "550e8400-e29b-41d4-a716-446655440000"} {
		_, err := send(t, key, "0.1 AETH", "")
		require.NoError(t, err, key)
	}
}
