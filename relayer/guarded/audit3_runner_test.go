package guarded_test

import (
	"errors"
	"fmt"
	"github.com/whoyoujoshin/aether/relayer/guarded"
	"math/rand"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	"github.com/stretchr/testify/require"
)

// simulateOnB runs msgs as one transaction on b without committing it,
// as a node's simulation does.
func (p *pair) simulateOnB(msgs ...sdk.Msg) error {
	acc := p.chainB.SenderAccount
	tx, err := simtestutil.GenSignedMockTx(rand.New(rand.NewSource(1)), p.chainB.TxConfig, msgs,
		sdk.Coins{sdk.NewInt64Coin(sdk.DefaultBondDenom, 0)}, simtestutil.DefaultGenTxGas, p.chainB.ChainID,
		[]uint64{acc.GetAccountNumber()}, []uint64{acc.GetSequence()}, p.chainB.SenderPrivKey)
	if err != nil {
		return err
	}
	bz, err := p.chainB.TxConfig.TxEncoder()(tx)
	if err != nil {
		return err
	}
	_, _, err = p.chainB.App.GetBaseApp().Simulate(bz)
	return err
}

// runner is a Runner a -> b whose sends land on b: simulated first, as
// Send does, then delivered in a block.
func (p *pair) runner() (*guarded.Runner, *time.Time, *int) {
	now := time.Now()
	sends := 0
	p.tickB()
	r := &guarded.Runner{Src: p.a, Dst: p.b, ClientID: p.clientOnB(), MaxMsgs: 20, Now: func() time.Time { return now }}
	r.SimulateFunc = p.simulateOnB
	r.SendFunc = func(_ uint64, msgs ...sdk.Msg) (*guarded.Sent, error) {
		if err := p.simulateOnB(msgs...); err != nil {
			return nil, &guarded.SendError{Stage: "simulate", Err: err}
		}
		sends++
		if err := p.deliverToB(msgs...); err != nil {
			return nil, &guarded.SendError{Stage: "block", Err: err}
		}
		return &guarded.Sent{}, nil
	}
	return r, &now, &sends
}

// spoil makes the runner's plan carry a wrong proof for packet seq while
// *on is true.
func spoil(p *pair, r *guarded.Runner, seq uint64, on *bool) {
	r.PlanFunc = func(opts guarded.PlanOptions) (*guarded.Batch, error) {
		b, err := guarded.PlanBatch(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, opts)
		if err != nil || !*on {
			return b, err
		}
		for _, m := range b.Msgs {
			if recv, ok := m.(*channeltypes.MsgRecvPacket); ok && recv.Packet.Sequence == seq {
				recv.ProofCommitment[len(recv.ProofCommitment)/2] ^= 0xff
			}
		}
		return b, nil
	}
}

func skippedHas(rep *guarded.Report, kind string, seq uint64) bool {
	for _, s := range rep.Skipped {
		if s.Kind == kind && s.Sequence == seq {
			return true
		}
	}
	return false
}

// REL-2 at the level of a cycle: a message the destination refuses is
// set aside; the rest of the batch, and the client update, go out.
func TestAudit3_Runner_ARefusedMessageDoesNotBlockTheRest(t *testing.T) {
	p := newPair(t)
	first := p.sendFromA(p.far(p.chainB), 0)
	bad := p.sendFromA(p.far(p.chainB), 0)
	third := p.sendFromA(p.far(p.chainB), 0)
	r, now, sends := p.runner()
	on := true
	spoil(p, r, bad.Sequence, &on)

	rep, err := r.Cycle()
	require.NoError(t, err)
	require.Equal(t, 2, rep.Sent.Packets)
	require.True(t, rep.Sent.Update)
	require.True(t, p.receivedOnB(first.Sequence))
	require.True(t, p.receivedOnB(third.Sequence))
	require.False(t, p.receivedOnB(bad.Sequence))
	require.True(t, skippedHas(rep, guarded.KindPacket, bad.Sequence), "the report names what was left out: %+v", rep.Skipped)

	// While it is set aside it costs nothing: no lookup, no send.
	*sends = 0
	rep, err = r.Cycle()
	require.NoError(t, err)
	require.Zero(t, *sends)
	require.Zero(t, rep.Sent.Packets)
	require.True(t, skippedHas(rep, guarded.KindPacket, bad.Sequence))

	// Later it is tried again, and goes through once it can.
	on = false
	*now = now.Add(11 * time.Minute)
	p.chainA.NextBlock()
	rep, err = r.Cycle()
	require.NoError(t, err)
	require.Equal(t, 1, rep.Sent.Packets)
	require.True(t, p.receivedOnB(bad.Sequence))
}

// A message refused again waits twice as long, up to six hours.
func TestAudit3_Runner_SetAsideDoublesAndIsCapped(t *testing.T) {
	p := newPair(t)
	bad := p.sendFromA(p.far(p.chainB), 0)
	r, now, _ := p.runner()
	on := true
	spoil(p, r, bad.Sequence, &on)

	wait := 10 * time.Minute
	for i := 0; i < 9; i++ {
		rep, err := r.Cycle()
		require.NoError(t, err)
		require.True(t, skippedHas(rep, guarded.KindPacket, bad.Sequence))
		// Just before its time it is still left alone...
		*now = now.Add(wait - time.Second)
		calls := p.nodeA.Calls("tx_search")
		_, err = r.Cycle()
		require.NoError(t, err)
		require.Equal(t, calls, p.nodeA.Calls("tx_search"), "round %d: looked up before %s had passed", i, wait)
		// ...and after it, tried again.
		*now = now.Add(2 * time.Second)
		if wait *= 2; wait > 6*time.Hour {
			wait = 6 * time.Hour
		}
		p.chainA.NextBlock()
	}
	require.Equal(t, 6*time.Hour, wait)
}

// A refused message never keeps the client from being refreshed.
func TestAudit3_Runner_ARefusedMessageDoesNotStarveTheClientUpdate(t *testing.T) {
	p := newPair(t)
	bad := p.sendFromA(p.far(p.chainB), 0)
	r, _, _ := p.runner()
	r.RefreshAfter = time.Nanosecond
	on := true
	spoil(p, r, bad.Sequence, &on)
	before := p.clientHeightOnB()

	rep, err := r.Cycle()
	require.NoError(t, err)
	require.True(t, rep.Sent.Update)
	require.Zero(t, rep.Sent.Packets)
	require.Greater(t, p.clientHeightOnB(), before)
}

// Nor does a send that fails outright: the update goes out alone, and
// the cycle still reports the failure.
func TestAudit3_Runner_AFailedBatchStillRefreshesTheClient(t *testing.T) {
	p := newPair(t)
	p.sendFromA(p.far(p.chainB), 0)
	r, _, _ := p.runner()
	r.RefreshAfter = time.Nanosecond
	deliver := r.SendFunc
	r.SendFunc = func(g uint64, msgs ...sdk.Msg) (*guarded.Sent, error) {
		if len(msgs) > 1 {
			return nil, &guarded.SendError{Stage: "block", Err: errors.New("did not land")}
		}
		return deliver(g, msgs...)
	}
	before := p.clientHeightOnB()
	rep, err := r.Cycle()
	require.Error(t, err)
	require.True(t, rep.Sent.Update)
	require.Greater(t, p.clientHeightOnB(), before)
}

// A batch above the gas ceiling is cut down, not dropped and not signed.
func TestAudit3_Runner_ABatchAboveTheCeilingIsCutDown(t *testing.T) {
	p := newPair(t)
	var seqs []uint64
	for i := 0; i < 4; i++ {
		seqs = append(seqs, p.sendFromA(p.far(p.chainB), 0).Sequence)
	}
	r, _, _ := p.runner()
	deliver := r.SendFunc
	r.SendFunc = func(g uint64, msgs ...sdk.Msg) (*guarded.Sent, error) {
		if len(msgs) > 3 {
			return nil, &guarded.SendError{Stage: "gas", Err: fmt.Errorf("%d messages need more than the ceiling", len(msgs))}
		}
		return deliver(g, msgs...)
	}
	rep, err := r.Cycle()
	require.NoError(t, err)
	require.Equal(t, 2, rep.Sent.Packets)
	require.Len(t, rep.Skipped, 2)
	p.chainA.NextBlock()
	rep, err = r.Cycle()
	require.NoError(t, err)
	require.Equal(t, 2, rep.Sent.Packets)
	for _, s := range seqs {
		require.True(t, p.receivedOnB(s))
	}
}

// A message that passes simulation and fails in its block shows itself
// after two failed batches: one message per transaction, the failing one
// set aside.
func TestAudit3_Runner_AMessageFailingInItsBlockIsFoundOneByOne(t *testing.T) {
	p := newPair(t)
	first := p.sendFromA(p.far(p.chainB), 0)
	bad := p.sendFromA(p.far(p.chainB), 0)
	third := p.sendFromA(p.far(p.chainB), 0)
	r, _, _ := p.runner()
	deliver := r.SendFunc
	r.SendFunc = func(g uint64, msgs ...sdk.Msg) (*guarded.Sent, error) {
		for _, m := range msgs {
			if recv, ok := m.(*channeltypes.MsgRecvPacket); ok && recv.Packet.Sequence == bad.Sequence {
				return nil, &guarded.SendError{Stage: "block", Err: errors.New("failed in its block")}
			}
		}
		return deliver(g, msgs...)
	}
	for i := 0; i < 2; i++ {
		_, err := r.Cycle()
		require.Error(t, err)
		p.chainA.NextBlock()
	}
	rep, err := r.Cycle()
	require.NoError(t, err)
	require.Equal(t, 2, rep.Sent.Packets)
	require.True(t, p.receivedOnB(first.Sequence))
	require.True(t, p.receivedOnB(third.Sequence))
	require.True(t, skippedHas(rep, guarded.KindPacket, bad.Sequence))
}

// REL-4. Once the signer's balance is down to the reserve, packets wait
// and only the client's own updates are paid for.
func TestAudit3_Runner_PacketsWaitWhenTheBalanceIsDownToTheReserve(t *testing.T) {
	p := newPair(t)
	in := p.sendFromA(p.far(p.chainB), 0)
	r, _, _ := p.runner()
	r.Dst = p.nodeB.SigningChain(t, "aether") // a gas price, and real simulations for the estimate
	r.SimulateFunc = nil
	r.RefreshAfter = time.Nanosecond
	r.ReserveUpdates = 72
	balance := sdkmath.NewInt(1000)
	r.BalanceFunc = func(denom string) (sdkmath.Int, error) {
		require.Equal(t, "stake", denom)
		return balance, nil
	}
	before := p.clientHeightOnB()

	rep, err := r.Cycle()
	require.NoError(t, err)
	require.True(t, rep.LowBalance)
	require.Equal(t, "1000stake", rep.Balance)
	require.Zero(t, rep.Sent.Packets, "packets wait")
	require.True(t, rep.Sent.Update, "the client is still refreshed")
	require.Greater(t, p.clientHeightOnB(), before)
	require.True(t, skippedHas(rep, guarded.KindPacket, in.Sequence))

	balance = sdkmath.NewInt(1_000_000_000)
	p.chainA.NextBlock()
	rep, err = r.Cycle()
	require.NoError(t, err)
	require.False(t, rep.LowBalance)
	require.Equal(t, 1, rep.Sent.Packets)
	require.True(t, p.receivedOnB(in.Sequence))
}

// REL-4. A client update with nothing to carry is sent at most four
// times per RefreshAfter, whatever the nodes say about its being due.
func TestAudit3_Runner_UpdateOnlyTransactionsAreRateLimited(t *testing.T) {
	p := newPair(t)
	r, now, sends := p.runner()
	r.RefreshAfter = time.Hour
	// Every plan says the client is due.
	r.PlanFunc = func(opts guarded.PlanOptions) (*guarded.Batch, error) {
		b, err := guarded.PlanBatch(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, opts)
		if err == nil && b.UpdateMsg != nil {
			b.RefreshDue = true
		}
		return b, err
	}
	for i := 0; i < 20; i++ { // twenty cycles in an hour
		p.chainA.NextBlock()
		_, err := r.Cycle()
		require.NoError(t, err)
		*now = now.Add(3 * time.Minute)
	}
	require.LessOrEqual(t, *sends, 5)
	require.GreaterOrEqual(t, *sends, 3)
}

// REL-3. A panic anywhere in a cycle is the cycle's error.
func TestAudit3_Runner_APanicIsAnError(t *testing.T) {
	p := newPair(t)
	r, _, _ := p.runner()
	r.PlanFunc = func(guarded.PlanOptions) (*guarded.Batch, error) { panic("a node's answer") }
	within(t, 10*time.Second, func() {
		rep, err := r.Cycle()
		require.Error(t, err)
		require.NotNil(t, rep)
	})
	r.PlanFunc = nil
	r.SendFunc = func(uint64, ...sdk.Msg) (*guarded.Sent, error) { panic("sending") }
	p.sendFromA(p.far(p.chainB), 0)
	within(t, 10*time.Second, func() {
		_, err := r.Cycle()
		require.Error(t, err)
	})
}
