package accountauth

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

// AA-2. A key rotation retires what the old key set up (keygen.go), but
// not a recovery-set change the old key scheduled and that is still
// pending when the rotation applies. A thief holding the old key
// schedules its own recovery set one block before the owner's rotation
// applies. The rotation applies; the owner is on the new key and the old
// key no longer signs. About a day later the thief's recovery set
// applies, and the thief recovers the account onto its own key at once.
func TestAA2_PendingRecoverySetSurvivesARotation(t *testing.T) {
	f := newRotFixture(t, rotChain, 100)
	fresh, thiefGuardian, thiefKey := newRotKey(t), newRotKey(t), newRotKey(t)

	// The owner, whose key has leaked, rotates to a fresh key.
	res, err := f.ms.RotateKey(f.ctx, f.rotateMsg(fresh, f.state().Nonce))
	require.NoError(t, err)

	// One block before it applies, the thief (who holds the leaked key,
	// still the account's key) schedules a recovery set of its own.
	f.at(res.ApplyHeight - 1)
	set, err := f.ms.SetRecovery(f.ctx, &MsgSetRecovery{Account: f.addr(), GuardianPubkeys: [][]byte{thiefGuardian.pub}, Threshold: 1})
	require.NoError(t, err)

	// The owner's rotation applies: new key, next generation.
	f.at(res.ApplyHeight)
	f.k.ApplyDueRotations(f.ctx)
	require.Equal(t, fresh.pub, f.currentKey())
	require.Equal(t, uint64(1), f.k.KeyGeneration(f.ctx, f.account))

	// Nothing more happens on the account: the owner believes the leaked
	// key is dead. The thief's change applies at its height.
	f.at(set.ApplyHeight)
	f.k.ApplyDueRotations(f.ctx)

	// The thief takes the account, at once, with no key of the owner's.
	st := f.state()
	if st.Recovery != nil {
		sig := thiefGuardian.guardianSig(t, RecoverKeySigningBytes(f.ctx.ChainID(), f.addr(), st.RecoveryNonce, thiefKey.pub))
		_, _ = f.ms.RecoverKey(f.ctx, &MsgRecoverKey{Submitter: f.addr(), Account: f.addr(), NewPubkey: thiefKey.pub,
			NewKeySignature:    thiefKey.sign(t, RotateKeySigningBytes(f.ctx.ChainID(), f.addr(), st.RecoveryNonce, thiefKey.pub)),
			GuardianSignatures: []*GuardianSignature{sig}})
	}
	require.False(t, bytes.Equal(f.currentKey(), thiefKey.pub), "the account ended on the thief's key: a recovery set the retired key scheduled applied after the rotation")
	require.True(t, bytes.Equal(f.currentKey(), fresh.pub))
	require.True(t, f.state().Recovery == nil && f.state().PendingRecovery == nil, "the retired key's recovery-set change is still there")
}
