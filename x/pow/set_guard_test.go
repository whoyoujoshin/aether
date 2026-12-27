package pow_test

import (
	"bytes"
	"testing"
	"time"

	"cosmossdk.io/core/comet"
	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cometed25519 "github.com/cometbft/cometbft/crypto/ed25519"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/pow"
	"github.com/whoyoujoshin/aether/x/pow/testutil"
	"github.com/whoyoujoshin/aether/x/pow/types"
)

// The validator-set guard (set_guard.go). Each test runs its scene twice:
// on aether-1 below the guard's height, where CometBFT refuses the
// block's updates (the halt), and with the guard on, where it doesn't.

const guardRC, guardMainnet = "aether-rc-guard", "aether-1"

type guardScene struct {
	k   pow.Keeper
	ctx sdk.Context
	srv pow.MsgServer
	am  pow.AppModule
	set *cmttypes.ValidatorSet
}

// newGuardScene: miners registered with keys and made active as genesis
// would, each at power in CometBFT's set, and a first block (which, with
// the guard on, starts the record).
func newGuardScene(t *testing.T, chainID string, height int64, miners []sdk.AccAddress, keys []consensusKey) *guardScene {
	t.Helper()
	k, ctx, _ := setupKeeper(t)
	ctx = ctx.WithChainID(chainID).WithBlockHeight(height).WithBlockTime(time.Now())
	k.SetEpochLength(ctx, 1440)
	s := &guardScene{k: k, ctx: ctx, srv: pow.NewMsgServerImpl(k),
		am: pow.NewAppModule(codec.NewProtoCodec(codectypes.NewInterfaceRegistry()), k)}
	var vals []*cmttypes.Validator
	for i, m := range miners {
		require.NoError(t, register(s.srv, ctx, m, keys[i]))
		k.SetActiveValidator(ctx, m)
		vals = append(vals, cmttypes.NewValidator(cometed25519.PubKey(keys[i].pub), pow.ValidatorVotingPower))
	}
	s.set = cmttypes.NewValidatorSet(vals)
	require.NoError(t, s.block(t))
	return s
}

// block runs BeginBlock and EndBlock at the scene's height with ev, gives
// the updates to CometBFT's set, and moves to the next height. An error
// is CometBFT refusing the block: every node halts there.
func (s *guardScene) block(t *testing.T, ev ...comet.Evidence) error {
	t.Helper()
	err := evidenceBlock(t, s.am, s.ctx, s.set, ev...)
	s.ctx = s.ctx.WithBlockHeight(s.ctx.BlockHeight() + 1)
	return err
}

func doubleSign(key consensusKey, height int64) comet.Evidence {
	return testutil.FakeEvidence{MisbehaviorType: comet.MisbehaviorType(1),
		OffendingValidator: testutil.FakeValidator{Addr: cometed25519.PubKey(key.pub).Address(), Pow: 1},
		AtHeight:           height, AtTime: time.Now(), VotingPowerTotal: 3}
}

func guardKeys(t *testing.T, n int) (miners []sdk.AccAddress, keys []consensusKey) {
	names := []string{"guard_miner_one_____", "guard_miner_two_____", "guard_miner_three___", "guard_miner_four____"}
	for i := 0; i < n; i++ {
		miners = append(miners, sdk.AccAddress(names[i]))
		keys = append(keys, newConsensusKey(t))
	}
	return
}

func recordIs(t *testing.T, s *guardScene) {
	t.Helper()
	var want [][]byte
	for _, v := range s.set.Validators {
		want = append(want, v.PubKey.Bytes())
	}
	got := s.k.CometKeys(s.ctx)
	require.Len(t, got, len(want), "the record holds exactly CometBFT's keys")
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || bytes.Equal(g, w)
		}
		require.True(t, found, "CometBFT's key %X is in the record", w)
	}
}

// A removal of a key CometBFT doesn't hold: here a pending removal of a
// miner that registered a key but was never seated, standing in for
// whatever bug upstream might produce one.
func TestSetGuard_DropsARemovalOfAKeyThatHoldsNoPower(t *testing.T) {
	for _, on := range []bool{false, true} {
		chainID := guardMainnet
		if on {
			chainID = guardRC
		}
		miners, keys := guardKeys(t, 3)
		s := newGuardScene(t, chainID, 400_000, miners, keys)
		stranger, strangerKey := sdk.AccAddress("guard_stranger______"), newConsensusKey(t)
		require.NoError(t, register(s.srv, s.ctx, stranger, strangerKey))
		s.k.MarkPendingRemoval(s.ctx, stranger)

		err := s.block(t)
		if !on {
			require.ErrorContains(t, err, "failed to find validator", "below the height CometBFT refuses the block")
			continue
		}
		require.NoError(t, err)
		require.Equal(t, 3, s.set.Size())
		recordIs(t, s)
	}
}

// Evidence against the only validator: its removal would leave CometBFT
// no validator at all. The guard keeps it validating (banned, earning
// nothing) until a boundary seats someone else, and removes it then.
func TestSetGuard_WithholdsARemovalThatWouldEmptyTheSet(t *testing.T) {
	for _, on := range []bool{false, true} {
		chainID := guardMainnet
		if on {
			chainID = guardRC
		}
		miners, keys := guardKeys(t, 1)
		s := newGuardScene(t, chainID, 400_000, miners, keys)

		err := s.block(t, doubleSign(keys[0], s.ctx.BlockHeight()-1))
		if !on {
			require.ErrorContains(t, err, "empty set", "below the height CometBFT refuses the block")
			continue
		}
		require.NoError(t, err)
		require.True(t, s.k.IsBanned(s.ctx, miners[0]))
		require.False(t, s.k.IsActiveValidator(s.ctx, miners[0]))
		require.Equal(t, 1, s.set.Size(), "it still validates: there is nobody else")
		require.Len(t, s.k.HeldRemovals(s.ctx), 1)
		recordIs(t, s)

		// Blocks go on, the removal withheld each time.
		for i := 0; i < 3; i++ {
			require.NoError(t, s.block(t))
		}
		require.Len(t, s.k.HeldRemovals(s.ctx), 1)

		// A second miner registers and mines; the boundary seats it, and
		// the withheld removal goes with that update.
		other, otherKey := sdk.AccAddress("guard_miner_two_____"), newConsensusKey(t)
		require.NoError(t, register(s.srv, s.ctx, other, otherKey))
		s.ctx = s.ctx.WithBlockHeight((s.ctx.BlockHeight()/1440+1)*1440 - 1)
		s.k.AddSeatWork(s.ctx, s.k.CurrentEpoch(s.ctx), other, math.NewInt(1_000_000))
		require.NoError(t, s.block(t))
		require.Equal(t, 1, s.set.Size())
		_, v := s.set.GetByAddress(cometed25519.PubKey(otherKey.pub).Address())
		require.NotNil(t, v, "the newcomer is the validator now")
		require.Equal(t, pow.SeatPowerScale, v.VotingPower)
		require.Empty(t, s.k.HeldRemovals(s.ctx))
		recordIs(t, s)
	}
}

// The only active validator can't change its consensus key: the set
// would be empty until a boundary.
func TestSetGuard_TheLastValidatorCantChangeItsKey(t *testing.T) {
	for _, on := range []bool{false, true} {
		chainID := guardMainnet
		if on {
			chainID = guardRC
		}
		miners, keys := guardKeys(t, 1)
		s := newGuardScene(t, chainID, 400_000, miners, keys)
		newKey := newConsensusKey(t)
		err := register(s.srv, s.ctx, miners[0], newKey)
		if !on {
			require.NoError(t, err, "below the height the message is accepted")
			require.ErrorContains(t, s.block(t), "empty set", "and CometBFT refuses the block")
			continue
		}
		require.ErrorIs(t, err, types.ErrLastValidator)
		require.True(t, s.k.IsActiveValidator(s.ctx, miners[0]))
		require.NoError(t, s.block(t))
		require.Equal(t, 1, s.set.Size())
		// Registering the key it already holds is still fine.
		require.NoError(t, register(s.srv, s.ctx, miners[0], keys[0]))
		require.NoError(t, s.block(t))
		recordIs(t, s)
	}

	// With two validators either may change its key; the one left is then
	// the last, and may not.
	miners, keys := guardKeys(t, 2)
	s := newGuardScene(t, guardRC, 400_000, miners, keys)
	require.NoError(t, register(s.srv, s.ctx, miners[0], newConsensusKey(t)))
	require.ErrorIs(t, register(s.srv, s.ctx, miners[1], newConsensusKey(t)), types.ErrLastValidator)
	require.NoError(t, s.block(t))
	require.Equal(t, 1, s.set.Size())
	recordIs(t, s)
}

// On aether-1 the record starts in the first block at the height, from
// the validators active then; nothing is written below it.
func TestSetGuard_RecordStartsAtTheHeightOnARunningChain(t *testing.T) {
	t.Cleanup(pow.SetValidatorSetGuardHeightForTest(400_003))
	miners, keys := guardKeys(t, 3)
	s := newGuardScene(t, guardMainnet, 400_000, miners, keys) // runs block 400,000

	guardWrites := func() int {
		n := 0
		for _, prefix := range [][]byte{pow.KeyCometKeyPrefix, pow.KeyCometKeysSeeded, pow.KeyHeldRemovalPrefix} {
			it := s.ctx.KVStore(s.k.StoreKeyForTest()).Iterator(prefix, storetypes.PrefixEndBytes(prefix))
			for ; it.Valid(); it.Next() {
				n++
			}
			it.Close()
		}
		return n
	}
	// 400,001: miner three changes its key (its old key leaves CometBFT's set).
	require.NoError(t, register(s.srv, s.ctx, miners[2], newConsensusKey(t)))
	require.NoError(t, s.block(t))
	require.NoError(t, s.block(t)) // 400,002
	require.Equal(t, 2, s.set.Size())
	require.Zero(t, guardWrites(), "nothing of the guard's is in the store below its height")

	// 400,003: the height. The record is the two keys still holding power.
	require.NoError(t, s.block(t))
	require.Len(t, s.k.CometKeys(s.ctx), 2)
	recordIs(t, s)

	// A removal of the key that left is dropped from here on.
	s.k.MarkPendingKeyRevocation(s.ctx, miners[2], keys[2].pub)
	require.NoError(t, s.block(t))
	require.Equal(t, 2, s.set.Size())
	recordIs(t, s)
}

// Below the height EndBlock returns exactly what it did before the guard
// existed, through boundaries, a key change, evidence and a downtime of
// seat work; and with the guard on it returns the same again whenever
// there is nothing to withhold, while keeping the record equal to
// CometBFT's set.
func TestSetGuard_ChangesNothingItNeedNot(t *testing.T) {
	run := func(chainID string) (all [][]abci.ValidatorUpdate) {
		miners, _ := guardKeys(t, 4)
		// Fixed keys, so both runs make the same updates.
		var keys []consensusKey
		for i := range miners {
			priv := cometed25519.GenPrivKeyFromSecret([]byte{byte(i), 'g'})
			keys = append(keys, consensusKey{pub: priv.PubKey().Bytes(), priv: priv.Bytes()})
		}
		s := newGuardScene(t, chainID, 1440*300, miners, keys)
		step := func(ev ...comet.Evidence) {
			t.Helper()
			ctx := s.ctx.WithCometInfo(testutil.FakeBlockInfo{Evidence: testutil.FakeEvidenceList(ev), LastCommit: testutil.FakeCommitInfo{VoteList: testutil.FakeVoteInfos{}}})
			require.NoError(t, s.am.BeginBlock(ctx))
			// What every binary before the guard returned, computed on a
			// copy of the state.
			cache, _ := ctx.CacheContext()
			before := s.am.EndBlockUpdatesForTest(cache)
			updates, err := s.am.EndBlock(ctx)
			require.NoError(t, err)
			require.Equal(t, before, updates, "height %d", ctx.BlockHeight())
			require.NoError(t, applyToComet(t, s.set, updates))
			all = append(all, updates)
			s.ctx = s.ctx.WithBlockHeight(s.ctx.BlockHeight() + 1)
			if chainID == guardRC {
				recordIs(t, s)
			}
		}
		boundary := func(work ...int64) {
			s.ctx = s.ctx.WithBlockHeight((s.ctx.BlockHeight()/1440+1)*1440 - 1)
			for i, w := range work {
				if w > 0 {
					s.k.AddSeatWork(s.ctx, s.k.CurrentEpoch(s.ctx), miners[i], math.NewInt(w))
					s.k.RecordProofSignatureForTest(s.ctx, miners[i])
				}
			}
			step()
			if chainID == guardRC {
				require.Equal(t, pow.SeatPowerScale, s.set.TotalVotingPower(), "a boundary's powers add up to the scale exactly")
			}
		}
		boundary(500, 300, 150, 50)
		step()
		boundary(100, 300, 550, 50)
		rotated := cometed25519.GenPrivKeyFromSecret([]byte("rotated"))
		require.NoError(t, register(s.srv, s.ctx, miners[1], consensusKey{pub: rotated.PubKey().Bytes(), priv: rotated.Bytes()}))
		step()
		boundary(100, 300, 550, 50)
		step(doubleSign(keys[3], s.ctx.BlockHeight()-1))
		step(doubleSign(keys[3], s.ctx.BlockHeight()-2)) // again: already banned
		step(doubleSign(keys[1], s.ctx.BlockHeight()-2)) // the key miner two left
		boundary(0, 300, 550, 0)
		boundary(0, 0, 550, 0)
		boundary(0, 0, 550, 0)
		return all
	}
	off := run(guardMainnet)
	on := run(guardRC)
	// The two chains differ in one thing the scene touches, the exact
	// totals at a boundary; everything else is the same update for update.
	require.Len(t, on, len(off))
	for i := range off {
		require.Len(t, on[i], len(off[i]), "block %d", i)
		for j := range off[i] {
			require.Equal(t, off[i][j].PubKey, on[i][j].PubKey)
			require.InDelta(t, off[i][j].Power, on[i][j].Power, 8)
		}
	}
}

// AUDIT-4 through the keeper: a newcomer that entered at the entry limit
// can be removed for downtime in its first epoch.
func TestSetGuard_AnEntrantAtTheLimitCanBeRemovedForDowntime(t *testing.T) {
	for _, on := range []bool{false, true} {
		chainID := guardMainnet
		if on {
			chainID = guardRC
		}
		miners, keys := guardKeys(t, 4)
		s := newGuardScene(t, chainID, 1440*300, miners[:3], keys[:3])
		boundary := func(work ...int64) {
			s.ctx = s.ctx.WithBlockHeight((s.ctx.BlockHeight()/1440+1)*1440 - 1)
			for i, w := range work {
				s.k.AddSeatWork(s.ctx, s.k.CurrentEpoch(s.ctx), miners[i], math.NewInt(w))
				s.k.RecordProofSignatureForTest(s.ctx, miners[i])
			}
			require.NoError(t, s.block(t))
		}
		boundary(411, 333, 257)
		boundary(411, 333, 257)
		boundary(411, 333, 257)
		require.NoError(t, register(s.srv, s.ctx, miners[3], keys[3]))
		boundary(411, 333, 257, 9000)
		require.True(t, s.k.IsActiveValidator(s.ctx, miners[3]))
		power, _ := s.k.GetValidatorPower(s.ctx, miners[3])
		t.Logf("guard on %v: the newcomer holds %d of %d", on, power, s.set.TotalVotingPower())
		if on {
			require.Equal(t, pow.SeatPowerScale, s.set.TotalVotingPower())
			require.True(t, s.k.MayRemoveForDowntimeForTest(s.ctx, miners[3]), "an entrant at the limit is within the removal cap")
		} else {
			require.Less(t, s.set.TotalVotingPower(), pow.SeatPowerScale)
			require.False(t, s.k.MayRemoveForDowntimeForTest(s.ctx, miners[3]), "the finding, below the height: a hair over the cap")
		}
	}
}

// The guard is never on for the retired testnet or a chain with no name
// (devnets, unit tests), whatever the height: nothing recorded, and the
// last validator's key change accepted as before.
func TestSetGuard_NeverOffAetherOneAndRehearsals(t *testing.T) {
	for _, chainID := range []string{"aether-testnet-1", "", "aether-devnet"} {
		miners, keys := guardKeys(t, 1)
		s := newGuardScene(t, chainID, 1<<40, miners, keys)
		require.NoError(t, s.block(t))
		require.Empty(t, s.k.CometKeys(s.ctx), chainID)
		require.NoError(t, register(s.srv, s.ctx, miners[0], newConsensusKey(t)), chainID)
	}
}
