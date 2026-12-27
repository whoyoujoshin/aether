package guarded_test

import (
	"encoding/json"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	ibctesting "github.com/cosmos/ibc-go/v8/testing"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/relayer"
	"github.com/whoyoujoshin/aether/relayer/relayertest"
)

// pair is two in-process chains with an open transfer channel, each
// behind an RPC endpoint: "a" plays the other chain (the one a relayer
// only reads), "b" the chain relayed onto.
type pair struct {
	t            *testing.T
	coord        *ibctesting.Coordinator
	path         *ibctesting.Path
	chainA       *ibctesting.TestChain
	chainB       *ibctesting.TestChain
	nodeA, nodeB *relayertest.Node
	a, b         *relayer.Chain
}

func newPair(t *testing.T) *pair {
	t.Helper()
	coord := ibctesting.NewCoordinator(t, 2)
	chainA, chainB := coord.GetChain(ibctesting.GetChainID(1)), coord.GetChain(ibctesting.GetChainID(2))
	p := &pair{t: t, coord: coord, chainA: chainA, chainB: chainB}
	p.nodeA, p.nodeB = relayertest.New(t, chainA), relayertest.New(t, chainB)
	p.path = ibctesting.NewTransferPath(chainA, chainB)
	coord.Setup(p.path)
	p.a, p.b = p.nodeA.RelayerChain(t, "other"), p.nodeB.RelayerChain(t, "aether")
	return p
}

// clientOnB is b's client of a: the one a relayer onto b keeps.
func (p *pair) clientOnB() string { return p.path.EndpointB.ClientID }

// sendFromA sends a transfer a -> b and returns its sequence.
func (p *pair) sendFromA(timeoutHeight clienttypes.Height, timeoutTime uint64) channeltypes.Packet {
	return p.send(p.chainA, p.path.EndpointA, p.chainB, timeoutHeight, timeoutTime)
}

// sendFromB sends a transfer b -> a and returns its sequence.
func (p *pair) sendFromB(timeoutHeight clienttypes.Height, timeoutTime uint64) channeltypes.Packet {
	return p.send(p.chainB, p.path.EndpointB, p.chainA, timeoutHeight, timeoutTime)
}

func (p *pair) send(from *ibctesting.TestChain, ep *ibctesting.Endpoint, to *ibctesting.TestChain, th clienttypes.Height, tt uint64) channeltypes.Packet {
	p.t.Helper()
	msg := transfertypes.NewMsgTransfer(ep.ChannelConfig.PortID, ep.ChannelID,
		sdk.NewCoin(sdk.DefaultBondDenom, sdkmath.NewInt(1)),
		from.SenderAccount.GetAddress().String(), to.SenderAccount.GetAddress().String(), th, tt, "")
	res, err := from.SendMsgs(msg)
	require.NoError(p.t, err)
	packet, err := ibctesting.ParsePacketFromEvents(res.Events)
	require.NoError(p.t, err)
	// A block's state is proven by the next block's header: produce it,
	// as a live chain does a few seconds later.
	from.NextBlock()
	return packet
}

// far is a timeout height that never comes.
func (p *pair) far(on *ibctesting.TestChain) clienttypes.Height {
	return clienttypes.NewHeight(clienttypes.ParseChainID(on.ChainID), 1_000_000)
}

// deliverToB sends msgs to b in one transaction, as a relayer's
// transaction would land.
func (p *pair) deliverToB(msgs ...sdk.Msg) error {
	_, err := p.chainB.SendMsgs(msgs...)
	p.chainB.NextBlock()
	return err
}

func (p *pair) receivedOnB(seq uint64) bool {
	_, found := p.chainB.App.GetIBCKeeper().ChannelKeeper.GetPacketReceipt(p.chainB.GetContext(),
		p.path.EndpointB.ChannelConfig.PortID, p.path.EndpointB.ChannelID, seq)
	return found
}

func (p *pair) committedOnB(seq uint64) bool {
	return len(p.chainB.App.GetIBCKeeper().ChannelKeeper.GetPacketCommitment(p.chainB.GetContext(),
		p.path.EndpointB.ChannelConfig.PortID, p.path.EndpointB.ChannelID, seq)) > 0
}

func (p *pair) clientHeightOnB() uint64 {
	return p.chainB.GetClientState(p.clientOnB()).GetLatestHeight().GetRevisionHeight()
}

// receiveOnA has a receive packet (sent from b) and write its
// acknowledgement, as some other relayer would have delivered it.
func (p *pair) receiveOnA(packet channeltypes.Packet) {
	p.t.Helper()
	require.NoError(p.t, p.path.EndpointA.UpdateClient())
	require.NoError(p.t, p.path.EndpointA.RecvPacket(packet))
	p.chainA.NextBlock()
}

// hostile makes a's node answer method with raw from now on.
func (p *pair) hostile(method, raw string) {
	p.nodeA.Raw = func(m string, _ map[string]json.RawMessage) (string, bool) {
		return raw, m == method
	}
}

// within fails the test if f hasn't returned after d, and turns a panic
// in f into a failure naming it.
func within(t *testing.T, d time.Duration, f func()) {
	t.Helper()
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		f()
	}()
	select {
	case r := <-done:
		if r != nil {
			t.Fatalf("panicked: %v", r)
		}
	case <-time.After(d):
		t.Fatalf("still running after %s", d)
	}
}

// tickB produces a block on b at the present time, so that what b's node
// simulates next runs against the present, as on a live chain.
func (p *pair) tickB() {
	p.coord.IncrementTime()
	p.coord.UpdateTimeForChain(p.chainB)
	p.chainB.NextBlock()
}
