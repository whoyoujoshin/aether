package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// audit3 WAL-5: `agentmcp approve` doesn't sign a request the tools could
// not have recorded (a control character outside the memo); the owner can
// still reject it. And the two encodings can't be made to meet.
func TestAudit3_Approval_TheOwnersCommandRefusesAMalformedRequest(t *testing.T) {
	setupAgent(t)
	o := setupApprovals(t, 500_000)
	run := func(cmd, id string) error {
		ks, sf := keyringDir, stateFile
		defer func() { keyringDir, stateFile = ks, sf }()
		return runApprovalCommand([]string{cmd, id, "--approver-keyring-dir", o.dir, "--approver-key", o.key,
			"--approver-keyring-backend", "test", "--keyring-dir", keyringDir, "--state-file", stateFile})
	}
	stateMu.Lock()
	st, err := loadState()
	require.NoError(t, err)
	st.Approvals["k"] = &approvalRequest{ID: "a1b2c3d4e5f6", From: "aether1agent", To: recipient(), Amount: "900000", Key: "k\nibc/X", CreatedAt: time.Now().UTC()}
	st.Approvals["m"] = &approvalRequest{ID: "0a0b0c0d0e0f", From: "aether1agent", To: recipient(), Amount: "900000", Memo: "line one\nline two", Key: "m", CreatedAt: time.Now().UTC()}
	require.NoError(t, st.save())
	stateMu.Unlock()

	err = run("approve", "a1b2c3d4e5f6")
	require.ErrorContains(t, err, "malformed")
	require.Empty(t, readDecisionUnverified("a1b2c3d4e5f6"), "nothing was signed")
	require.NoError(t, run("reject", "a1b2c3d4e5f6"))
	// A memo may have lines: it is shown quoted and hashed unambiguously.
	require.NoError(t, run("approve", "0a0b0c0d0e0f"))
}

func TestAudit3_ApprovalHash_TheTwoEncodingsNeverMeet(t *testing.T) {
	// A request shaped like the second encoding's preimage still hashes
	// as the first (no control characters), and differs from the request
	// it imitates.
	target := &approvalRequest{ID: "a1", From: "f", To: "t", Amount: "1", Memo: "x\ny", Key: "k"}
	require.Equal(t, target.paramsHashV2(), target.paramsHash())
	mimic := &approvalRequest{ID: approvalParamsDomainV2, From: `{"id":"a1","from":"f","to":"t","amount":"1","denom":"","memo":"x\ny","idempotencyKey":"k"}`}
	require.NotEqual(t, target.paramsHash(), mimic.paramsHash())
	require.True(t, hasControl("a\nb") && hasControl("a\x00") && hasControl("a\u2029b") && hasControl("\xff"))
	require.False(t, hasControl("order-17 / ключ ✓"))
	require.Error(t, checkIdempotencyKey("a\tb"))
	require.NoError(t, checkIdempotencyKey("a b"))
}
