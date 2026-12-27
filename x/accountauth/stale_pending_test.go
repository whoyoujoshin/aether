package accountauth

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
)

// A set change scheduled before the rotation was has applied by the time
// the rotation does, and stays; one scheduled in the rotation's own block
// or later is dropped when the rotation applies, and leaves no due entry.
func TestKeyChangeDropsPending(t *testing.T) {
	f := newRotFixture(t, rotChain, 100)
	early := recoverySet(t, 1)
	set, err := f.ms.SetRecovery(f.ctx, &MsgSetRecovery{Account: f.addr(), GuardianPubkeys: pubs(early), Threshold: 1})
	require.NoError(t, err)
	f.at(200)
	rot, err := f.ms.RotateKey(f.ctx, f.rotateMsg(newRotKey(t), f.state().Nonce))
	require.NoError(t, err)
	f.at(set.ApplyHeight)
	f.k.ApplyDueRotations(f.ctx)
	require.Equal(t, pubs(early), f.state().Recovery.GuardianPubkeys)

	// The same block as the rotation applies in: scheduled, then dropped.
	f.at(rot.ApplyHeight - 5)
	late, err := f.ms.SetRecovery(f.ctx, &MsgSetRecovery{Account: f.addr(), GuardianPubkeys: pubs(recoverySet(t, 1)), Threshold: 1})
	require.NoError(t, err)
	f.at(rot.ApplyHeight)
	f.k.ApplyDueRotations(f.ctx)
	require.Nil(t, f.state().PendingRecovery)
	require.True(t, hasEventType(f.ctx, EventTypeRotationCancelled))
	require.False(t, f.ctx.KVStore(f.k.storeKey).Has(rotationDueKey(late.ApplyHeight, f.account)))
	f.at(late.ApplyHeight)
	f.k.ApplyDueRotations(f.ctx)
	require.Equal(t, pubs(early), f.state().Recovery.GuardianPubkeys, "the earlier set stays")
}

// On aether-1 the old behaviour below the release's height, so a replay
// matches.
func TestKeyChangeDropsPending_Gate(t *testing.T) {
	require.EqualValues(t, gates.ConsensusHardeningHeight, KeyChangeDropsPendingHeight, "set only by the release (gates.ConsensusHardeningHeight)")
	run := func(height int64) *PendingRecovery {
		f := newRotFixture(t, gates.MainnetChainID, height)
		rot, err := f.ms.RotateKey(f.ctx, f.rotateMsg(newRotKey(t), 0))
		require.NoError(t, err)
		_, err = f.ms.SetRecovery(f.ctx, &MsgSetRecovery{Account: f.addr(), GuardianPubkeys: pubs(recoverySet(t, 1)), Threshold: 1})
		require.NoError(t, err)
		f.at(rot.ApplyHeight + 0)
		// Both are due in this block; the rotation applies first.
		f.k.ApplyDueRotations(f.ctx)
		st := f.state()
		if st.Recovery != nil {
			return &PendingRecovery{Recovery: st.Recovery}
		}
		return nil
	}
	require.NotNil(t, run(100), "below the release's height: both apply, as before")
	defer SetKeyChangeDropsPendingHeightForTest(RotationDelayBlocks + 500)()
	require.NotNil(t, run(100), "below the height")
	require.Nil(t, run(500), "from the height the set change is dropped")
}
