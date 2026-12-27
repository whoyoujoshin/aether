package helicase

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/log"
	sdkmath "cosmossdk.io/math"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cosmos/cosmos-sdk/client"
	sdk "github.com/cosmos/cosmos-sdk/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	ibctesting "github.com/cosmos/ibc-go/v8/testing"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/relayer/relayertest"
)

// These tests run the worker as aetherd runs it, against two in-process
// chains behind RPC endpoints: "a" is the other chain, whose node the
// worker only reads and which may answer anything; "b" plays Aether.

type rig struct {
	t            *testing.T
	coord        *ibctesting.Coordinator
	path         *ibctesting.Path
	chainA       *ibctesting.TestChain
	chainB       *ibctesting.TestChain
	nodeA, nodeB *relayertest.Node
	w            *Worker
}

func newRig(t *testing.T) *rig {
	t.Helper()
	coord := ibctesting.NewCoordinator(t, 2)
	r := &rig{t: t, coord: coord, chainA: coord.GetChain(ibctesting.GetChainID(1)), chainB: coord.GetChain(ibctesting.GetChainID(2))}
	r.nodeA, r.nodeB = relayertest.New(t, r.chainA), relayertest.New(t, r.chainB)
	r.path = ibctesting.NewTransferPath(r.chainA, r.chainB)
	coord.Setup(r.path)
	// A relay transaction, as far as these tests go: the messages, each
	// naming b's sender so that b takes them when the test delivers them.
	signer := r.chainB.SenderAccount.GetAddress().String()
	encode := func(cfg client.TxConfig, msgs ...sdk.Msg) ([]byte, error) {
		for _, m := range msgs {
			switch m := m.(type) {
			case *clienttypes.MsgUpdateClient:
				m.Signer = signer
			case *channeltypes.MsgRecvPacket:
				m.Signer = signer
			case *channeltypes.MsgAcknowledgement:
				m.Signer = signer
			case *channeltypes.MsgTimeout:
				m.Signer = signer
			}
		}
		b := cfg.NewTxBuilder()
		if err := b.SetMsgs(msgs...); err != nil {
			return nil, err
		}
		return cfg.TxEncoder()(b.GetTx())
	}
	w, err := New(Config{CounterpartyRPC: r.nodeA.URL, AetherRPC: r.nodeB.URL, ClientID: r.path.EndpointB.ClientID, RefreshAfter: time.Hour},
		r.chainB.Codec, r.chainB.TxConfig, encode, log.NewNopLogger())
	require.NoError(t, err)
	r.w = w
	return r
}

func (r *rig) send(from *ibctesting.TestChain, ep *ibctesting.Endpoint, to *ibctesting.TestChain, th clienttypes.Height) channeltypes.Packet {
	r.t.Helper()
	msg := transfertypes.NewMsgTransfer(ep.ChannelConfig.PortID, ep.ChannelID, sdk.NewCoin(sdk.DefaultBondDenom, sdkmath.NewInt(1)),
		from.SenderAccount.GetAddress().String(), to.SenderAccount.GetAddress().String(), th, 0, "")
	res, err := from.SendMsgs(msg)
	require.NoError(r.t, err)
	packet, err := ibctesting.ParsePacketFromEvents(res.Events)
	require.NoError(r.t, err)
	from.NextBlock()
	return packet
}

func (r *rig) sendFromA() channeltypes.Packet {
	return r.send(r.chainA, r.path.EndpointA, r.chainB, clienttypes.NewHeight(1, 1_000_000))
}

// cycle runs one cycle and returns the messages of the batch the worker
// would hand the proposer. A panic or a cycle that doesn't return fails
// the test.
func (r *rig) cycle(limit time.Duration) []sdk.Msg {
	r.t.Helper()
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		r.w.runCycle()
	}()
	select {
	case p := <-done:
		if p != nil {
			r.t.Fatalf("the cycle panicked, which inside aetherd ends the node: %v", p)
		}
	case <-time.After(limit):
		r.t.Fatalf("the cycle was still running after %s", limit)
	}
	if r.w.lastError != "" {
		r.t.Logf("the cycle failed: %s", r.w.lastError)
	}
	var msgs []sdk.Msg
	for _, bz := range r.w.RelayTxs(r.nodeB.Tip() + 1) {
		tx, err := r.chainB.TxConfig.TxDecoder()(bz)
		require.NoError(r.t, err)
		msgs = append(msgs, tx.GetMsgs()...)
	}
	return msgs
}

func count[T sdk.Msg](msgs []sdk.Msg) int {
	n := 0
	for _, m := range msgs {
		if _, ok := m.(T); ok {
			n++
		}
	}
	return n
}

func (r *rig) deliver(msgs []sdk.Msg) {
	r.t.Helper()
	_, err := r.chainB.SendMsgs(msgs...)
	require.NoError(r.t, err)
	r.chainB.NextBlock()
}

func (r *rig) received(seq uint64) bool {
	_, found := r.chainB.App.GetIBCKeeper().ChannelKeeper.GetPacketReceipt(r.chainB.GetContext(),
		r.path.EndpointB.ChannelConfig.PortID, r.path.EndpointB.ChannelID, seq)
	return found
}

// The worker's batch lands: a client update and a packet with its proof.
func TestAudit3_Helicase_BatchLands(t *testing.T) {
	r := newRig(t)
	packet := r.sendFromA()
	msgs := r.cycle(time.Minute)
	require.Equal(t, 1, count[*clienttypes.MsgUpdateClient](msgs))
	require.Equal(t, 1, count[*channeltypes.MsgRecvPacket](msgs))
	r.deliver(msgs)
	require.True(t, r.received(packet.Sequence))
}

// REL-3 in Helicase. The other chain's node answers with a validator set
// CometBFT's constructor panics on, a page count that never ends, or
// nothing where a header should be. The cycle must fail, not the node.
func TestAudit3_REL3_Helicase_HostileAnswersDoNotEndTheNode(t *testing.T) {
	vals := func(r *rig) *ctypes.ResultValidators {
		v := r.chainA.Vals.Copy().Validators
		return &ctypes.ResultValidators{BlockHeight: r.nodeA.Tip(), Validators: v, Count: len(v), Total: len(v)}
	}
	cases := map[string]func(r *rig) (string, string){
		"a validator listed twice": func(r *rig) (string, string) {
			v := vals(r)
			v.Validators = append(v.Validators, v.Validators[0])
			v.Count, v.Total = 2, 2
			return "validators", relayertest.JSON(v)
		},
		"a validator with negative power": func(r *rig) (string, string) {
			v := vals(r)
			v.Validators[0].VotingPower = -1
			return "validators", relayertest.JSON(v)
		},
		"a null validator": func(*rig) (string, string) {
			return "validators", `{"block_height":"5","validators":[null],"count":"1","total":"1"}`
		},
		"validator pages without end": func(r *rig) (string, string) {
			v := vals(r)
			v.Total = 1 << 40
			return "validators", relayertest.JSON(v)
		},
		"no validators and a total": func(*rig) (string, string) {
			return "validators", `{"block_height":"5","validators":[],"count":"0","total":"7"}`
		},
		"a null header": func(*rig) (string, string) {
			return "commit", `{"signed_header":{"header":null,"commit":null},"canonical":true}`
		},
		"a search answer of null txs": func(*rig) (string, string) {
			return "tx_search", `{"txs":[null],"total_count":"1"}`
		},
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.sendFromA()
			method, raw := spoil(r)
			r.nodeA.Raw = func(m string, _ map[string]json.RawMessage) (string, bool) { return raw, m == method }
			r.cycle(45 * time.Second)
		})
	}
}

// The same with the client already at the other chain's tip, where the
// planner reads the proof height's block time and nothing else of the
// header: a null header there was a nil dereference.
func TestAudit3_REL3_Helicase_NullHeaderAtTheProofHeight(t *testing.T) {
	r := newRig(t)
	packet := r.send(r.chainB, r.path.EndpointB, r.chainA, clienttypes.NewHeight(1, 1_000_000))
	_ = packet
	require.NoError(t, r.path.EndpointB.UpdateClient()) // b's client is at a's tip
	r.nodeA.Raw = func(m string, _ map[string]json.RawMessage) (string, bool) {
		return `{"signed_header":{"header":null,"commit":null},"canonical":true}`, m == "commit"
	}
	r.cycle(45 * time.Second)
}

// REL-1 in Helicase: a packet whose timeout height names a later
// revision has not timed out.
func TestAudit3_REL1_Helicase_NoTimeoutAcrossRevisions(t *testing.T) {
	r := newRig(t)
	r.send(r.chainB, r.path.EndpointB, r.chainA, clienttypes.NewHeight(2, 1))
	in := r.sendFromA()
	msgs := r.cycle(time.Minute)
	require.Zero(t, count[*channeltypes.MsgTimeout](msgs), "a timeout at height 2-1 was built at a proof height on revision 1")
	require.Equal(t, 1, count[*channeltypes.MsgRecvPacket](msgs))
	r.deliver(msgs)
	require.True(t, r.received(in.Sequence))
}

// REL-2 in Helicase: one packet the other chain's node can't show
// doesn't empty the batch.
func TestAudit3_REL2_Helicase_OneFailedLookupDoesNotEmptyTheBatch(t *testing.T) {
	r := newRig(t)
	first := r.sendFromA()
	lost := r.sendFromA()
	third := r.sendFromA()
	needle := fmt.Sprintf("packet_sequence='%d'", lost.Sequence)
	r.nodeA.Raw = func(m string, params map[string]json.RawMessage) (string, bool) {
		switch m {
		case "tx_search":
			if strings.Contains(string(params["query"]), needle) {
				return `{"txs":[],"total_count":"0"}`, true
			}
		case "block_results":
			return `{"height":"1","txs_results":[],"finalize_block_events":[]}`, true
		}
		return "", false
	}
	msgs := r.cycle(time.Minute)
	require.Equal(t, 2, count[*channeltypes.MsgRecvPacket](msgs), "one packet that can't be looked up emptied the batch")
	r.deliver(msgs)
	require.True(t, r.received(first.Sequence))
	require.True(t, r.received(third.Sequence))
}

// And a packet whose transaction the index lost is read from the block.
func TestAudit3_REL2_Helicase_PacketFoundInBlockResults(t *testing.T) {
	r := newRig(t)
	packet := r.sendFromA()
	r.nodeA.LoseIndex()
	msgs := r.cycle(time.Minute)
	require.Equal(t, 1, count[*channeltypes.MsgRecvPacket](msgs))
	r.deliver(msgs)
	require.True(t, r.received(packet.Sequence))
}
