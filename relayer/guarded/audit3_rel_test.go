package guarded_test

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/crypto/ed25519"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/relayer/relayertest"
)

// The harness itself: a packet sent on one chain is planned over RPC and
// lands on the other, with a real client update and a real proof.
func TestAudit3_Harness_RelaysAPacket(t *testing.T) {
	p := newPair(t)
	seq := p.sendFromA(p.far(p.chainB), 0).Sequence

	plan, err := planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, 0)
	require.NoError(t, err)
	require.True(t, plan.Update)
	require.Equal(t, 1, plan.Packets)
	require.NoError(t, p.deliverToB(plan.Msgs...))
	require.True(t, p.receivedOnB(seq))
}

// REL-1. A packet's timeout height has a revision. One that names a
// later revision than the other chain is on has not passed, whatever the
// block numbers say; comparing the block numbers alone builds a timeout
// the chain refuses, and in one transaction with everything else that
// stops all relaying on the path.
func TestAudit3_REL1_TimeoutHeightComparesRevisionFirst(t *testing.T) {
	p := newPair(t)
	// b sends a packet that times out at height 2-1; a is on revision 1.
	packet := p.sendFromB(clienttypes.NewHeight(2, 1), 0)
	// And an ordinary packet a -> b, which must still be relayed.
	in := p.sendFromA(p.far(p.chainB), 0)

	plan, err := planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, 0)
	require.NoError(t, err)
	require.Zero(t, plan.Timeouts, "packet %d times out at 2-1 and the proof height is %s: it has not timed out", packet.Sequence, plan.ProofHeight)
	require.Equal(t, 1, plan.Packets)
	require.NoError(t, p.deliverToB(plan.Msgs...), "the planned transaction must land")
	require.True(t, p.receivedOnB(in.Sequence))
	require.True(t, p.committedOnB(packet.Sequence), "the packet is still pending")
}

// The other side of REL-1: a packet whose height has passed, same
// revision, is still timed out.
func TestAudit3_REL1_APassedHeightStillTimesOut(t *testing.T) {
	p := newPair(t)
	packet := p.sendFromB(clienttypes.NewHeight(1, uint64(p.nodeA.Tip())+2), 0)
	for i := 0; i < 4; i++ {
		p.chainA.NextBlock()
	}
	plan, err := planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, 0)
	require.NoError(t, err)
	require.Equal(t, 1, plan.Timeouts)
	require.NoError(t, p.deliverToB(plan.Msgs...))
	require.False(t, p.committedOnB(packet.Sequence), "the timeout refunds the packet")
}

// unfindable makes a's node unable to say anything about the packet a
// sent with sequence seq: the search errors and so does every block
// result.
func (p *pair) unfindable(seq uint64) {
	needle := fmt.Sprintf("packet_sequence='%d'", seq)
	p.nodeA.Raw = func(m string, params map[string]json.RawMessage) (string, bool) {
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
}

// REL-2. One pending packet the relayer can't find the transaction of
// must not stop the others.
func TestAudit3_REL2_OneFailedLookupDoesNotStopTheOthers(t *testing.T) {
	p := newPair(t)
	first := p.sendFromA(p.far(p.chainB), 0)
	lost := p.sendFromA(p.far(p.chainB), 0)
	third := p.sendFromA(p.far(p.chainB), 0)
	p.unfindable(lost.Sequence)

	plan, err := planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, 0)
	require.NoError(t, err, "one packet that can't be looked up failed the whole cycle")
	require.Equal(t, 2, plan.Packets)
	require.NoError(t, p.deliverToB(plan.Msgs...))
	require.True(t, p.receivedOnB(first.Sequence))
	require.True(t, p.receivedOnB(third.Sequence))
	require.False(t, p.receivedOnB(lost.Sequence))
}

// REL-2. Nor may it keep the client from being refreshed: a client that
// isn't updated expires, and an expired client closes the path for good.
func TestAudit3_REL2_AFailedLookupDoesNotStarveTheClientUpdate(t *testing.T) {
	p := newPair(t)
	lost := p.sendFromA(p.far(p.chainB), 0)
	p.unfindable(lost.Sequence)
	before := p.clientHeightOnB()

	// refreshAfter of a nanosecond: the client is due an update.
	plan, err := planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, time.Nanosecond)
	require.NoError(t, err, "a packet that can't be looked up kept the client from being updated")
	require.True(t, plan.Update)
	require.Zero(t, plan.Packets)
	require.NoError(t, p.deliverToB(plan.Msgs...))
	require.Greater(t, p.clientHeightOnB(), before)
}

// REL-2. The transaction index keeps one result per transaction hash,
// and a node may have pruned it: when the search finds nothing, the
// acknowledgement is still in the block's results.
func TestAudit3_REL2_AckFoundInBlockResultsWhenTheIndexLostIt(t *testing.T) {
	p := newPair(t)
	packet := p.sendFromB(p.far(p.chainA), 0)
	p.receiveOnA(packet)
	p.nodeA.LoseIndex()

	plan, err := planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, 0)
	require.NoError(t, err)
	require.Equal(t, 1, plan.Acks, "the acknowledgement is in block results; the index lost it")
	require.NoError(t, p.deliverToB(plan.Msgs...))
	require.False(t, p.committedOnB(packet.Sequence), "acknowledged")
}

// The same for a packet to relay, and for the packet a timeout names
// (looked up on the chain relayed onto).
func TestAudit3_REL2_PacketsFoundInBlockResultsWhenTheIndexLostThem(t *testing.T) {
	p := newPair(t)
	in := p.sendFromA(p.far(p.chainB), 0)
	out := p.sendFromB(clienttypes.NewHeight(1, uint64(p.nodeA.Tip())+2), 0)
	for i := 0; i < 4; i++ {
		p.chainA.NextBlock()
	}
	p.nodeA.LoseIndex()
	p.nodeB.LoseIndex()

	plan, err := planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, 0)
	require.NoError(t, err)
	require.Equal(t, 1, plan.Packets)
	require.Equal(t, 1, plan.Timeouts)
	require.NoError(t, p.deliverToB(plan.Msgs...))
	require.True(t, p.receivedOnB(in.Sequence))
	require.False(t, p.committedOnB(out.Sequence))
}

// validatorsAnswer is a's real validator set at its tip, for a test to
// spoil.
func (p *pair) validatorsAnswer() *ctypes.ResultValidators {
	vals := p.chainA.Vals.Copy().Validators
	return &ctypes.ResultValidators{BlockHeight: p.nodeA.Tip(), Validators: vals, Count: len(vals), Total: len(vals)}
}

// REL-3. Nothing the other chain's node answers may panic the planner or
// keep it busy for ever: inside aetherd (Helicase) a panic ends the
// node, and it would again at every restart.
func TestAudit3_REL3_HostileAnswersAreErrors(t *testing.T) {
	spoil := map[string]func(p *pair) (method, raw string){
		"a validator listed twice": func(p *pair) (string, string) {
			v := p.validatorsAnswer()
			v.Validators = append(v.Validators, v.Validators[0])
			v.Count, v.Total = len(v.Validators), len(v.Validators)
			return "validators", relayertest.JSON(v)
		},
		"a validator with negative power": func(p *pair) (string, string) {
			v := p.validatorsAnswer()
			v.Validators[0].VotingPower = -5
			return "validators", relayertest.JSON(v)
		},
		"a validator with zero power": func(p *pair) (string, string) {
			v := p.validatorsAnswer()
			v.Validators[0].VotingPower = 0
			return "validators", relayertest.JSON(v)
		},
		"voting power that overflows": func(p *pair) (string, string) {
			v := p.validatorsAnswer()
			extra := *v.Validators[0]
			pk := ed25519.GenPrivKey().PubKey()
			extra.PubKey, extra.Address = pk, pk.Address()
			v.Validators[0].VotingPower = math.MaxInt64 / 2
			extra.VotingPower = math.MaxInt64 / 2
			v.Validators = append(v.Validators, &extra)
			v.Count, v.Total = 2, 2
			return "validators", relayertest.JSON(v)
		},
		"a null validator": func(p *pair) (string, string) {
			return "validators", `{"block_height":"5","validators":[null],"count":"1","total":"1"}`
		},
		"a validator with no key": func(p *pair) (string, string) {
			return "validators", `{"block_height":"5","validators":[{"address":"","pub_key":null,"voting_power":"1","proposer_priority":"0"}],"count":"1","total":"1"}`
		},
		"no validators and a total": func(p *pair) (string, string) {
			return "validators", `{"block_height":"5","validators":[],"count":"0","total":"7"}`
		},
		"validator pages without end": func(p *pair) (string, string) {
			v := p.validatorsAnswer()
			v.Total = 1 << 40
			return "validators", relayertest.JSON(v)
		},
		"a null header": func(p *pair) (string, string) {
			return "commit", `{"signed_header":{"header":null,"commit":null},"canonical":true}`
		},
		"a header without its commit": func(p *pair) (string, string) {
			sh := *p.chainA.LastHeader.SignedHeader
			h, err := cmttypes.SignedHeaderFromProto(&sh)
			require.NoError(p.t, err)
			h.Commit = nil
			return "commit", relayertest.JSON(&ctypes.ResultCommit{SignedHeader: *h, CanonicalCommit: true})
		},
		"a commit with a null signature list": func(p *pair) (string, string) {
			sh := *p.chainA.LastHeader.SignedHeader
			h, err := cmttypes.SignedHeaderFromProto(&sh)
			require.NoError(p.t, err)
			h.Commit.Signatures = nil
			return "commit", relayertest.JSON(&ctypes.ResultCommit{SignedHeader: *h, CanonicalCommit: true})
		},
		"an empty commit answer":      func(*pair) (string, string) { return "commit", `{}` },
		"a null commit answer":        func(*pair) (string, string) { return "commit", `null` },
		"a null validators answer":    func(*pair) (string, string) { return "validators", `null` },
		"an empty validators answer":  func(*pair) (string, string) { return "validators", `{}` },
		"a null status":               func(*pair) (string, string) { return "abci_info", `null` },
		"an empty status":             func(*pair) (string, string) { return "abci_info", `{}` },
		"a null search answer":        func(*pair) (string, string) { return "tx_search", `null` },
		"a search answer of null txs": func(*pair) (string, string) { return "tx_search", `{"txs":[null,null],"total_count":"2"}` },
		"a null query answer":         func(*pair) (string, string) { return "abci_query", `null` },
		"an empty query answer":       func(*pair) (string, string) { return "abci_query", `{}` },
		"a query answer of null":      func(*pair) (string, string) { return "abci_query", `{"response":null}` },
		"null block results":          func(*pair) (string, string) { return "block_results", `null` },
		"block results of null entries": func(*pair) (string, string) {
			return "block_results", `{"height":"3","txs_results":[null,null],"finalize_block_events":null}`
		},
	}
	names := make([]string, 0, len(spoil))
	for name := range spoil {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			p := newPair(t)
			p.sendFromA(p.far(p.chainB), 0)
			packet := p.sendFromB(p.far(p.chainA), 0)
			p.receiveOnA(packet)
			p.sendFromA(p.far(p.chainB), 0)
			p.hostile(spoil[name](p))
			if strings.Contains(name, "search") || strings.Contains(name, "block results") {
				p.nodeA.LoseIndex()
			}
			within(t, 60*time.Second, func() {
				// Whether it errs or works around the answer is the
				// planner's business; that it returns is the point.
				_, _ = planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, time.Nanosecond)
			})
		})
	}
}

// REL-3. The same for the queries answered over abci_query, whose
// protobuf answers can carry nil where the planner expects a value.
func TestAudit3_REL3_HostileQueryAnswersAreErrors(t *testing.T) {
	answers := map[string]func(req *abci.RequestQuery) (*abci.ResponseQuery, bool){
		"packet commitments with nil entries": func(req *abci.RequestQuery) (*abci.ResponseQuery, bool) {
			if req.Path != "/ibc.core.channel.v1.Query/PacketCommitments" {
				return nil, false
			}
			bz, _ := (&channeltypes.QueryPacketCommitmentsResponse{Commitments: []*channeltypes.PacketState{nil, {Sequence: 1}, nil}}).Marshal()
			return &abci.ResponseQuery{Value: bz, Height: req.Height}, true
		},
		"acknowledgements with nil entries": func(req *abci.RequestQuery) (*abci.ResponseQuery, bool) {
			if req.Path != "/ibc.core.channel.v1.Query/PacketAcknowledgements" {
				return nil, false
			}
			bz, _ := (&channeltypes.QueryPacketAcknowledgementsResponse{Acknowledgements: []*channeltypes.PacketState{nil, {Sequence: 1}}}).Marshal()
			return &abci.ResponseQuery{Value: bz, Height: req.Height}, true
		},
		"unreceived sequences that were never sent": func(req *abci.RequestQuery) (*abci.ResponseQuery, bool) {
			if req.Path != "/ibc.core.channel.v1.Query/UnreceivedPackets" {
				return nil, false
			}
			bz, _ := (&channeltypes.QueryUnreceivedPacketsResponse{Sequences: []uint64{0, 99, math.MaxUint64}}).Marshal()
			return &abci.ResponseQuery{Value: bz, Height: req.Height}, true
		},
		"empty answers to everything": func(req *abci.RequestQuery) (*abci.ResponseQuery, bool) {
			return &abci.ResponseQuery{Height: req.Height}, true
		},
		"garbage answers to everything": func(req *abci.RequestQuery) (*abci.ResponseQuery, bool) {
			return &abci.ResponseQuery{Value: []byte{0xff, 0xff, 0xff, 0x01, 0x02}, Height: req.Height}, true
		},
		"store proofs without proof ops": func(req *abci.RequestQuery) (*abci.ResponseQuery, bool) {
			if !req.Prove {
				return nil, false
			}
			return &abci.ResponseQuery{Value: []byte("x"), Height: req.Height}, true
		},
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			p := newPair(t)
			p.sendFromA(p.far(p.chainB), 0)
			packet := p.sendFromB(p.far(p.chainA), 0)
			p.receiveOnA(packet)
			p.sendFromB(clienttypes.NewHeight(1, uint64(p.nodeA.Tip())+1), 0)
			p.chainA.NextBlock()
			p.chainA.NextBlock()
			p.nodeA.Query = answer
			within(t, 60*time.Second, func() {
				_, _ = planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, time.Nanosecond)
			})
		})
	}
}

// REL-3, the named cases: each is an error, by name, and none stops the
// planner for more than a moment.
func TestAudit3_REL3_NamedCases(t *testing.T) {
	t.Run("duplicate validator", func(t *testing.T) {
		p := newPair(t)
		p.sendFromA(p.far(p.chainB), 0)
		v := p.validatorsAnswer()
		v.Validators = append(v.Validators, v.Validators[0])
		v.Count, v.Total = 2, 2
		p.hostile("validators", relayertest.JSON(v))
		within(t, 30*time.Second, func() {
			_, err := planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, 0)
			require.Error(t, err)
		})
	})
	t.Run("null header", func(t *testing.T) {
		p := newPair(t)
		p.sendFromA(p.far(p.chainB), 0)
		p.hostile("commit", `{"signed_header":{"header":null,"commit":null},"canonical":true}`)
		within(t, 30*time.Second, func() {
			_, err := planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, 0)
			require.Error(t, err)
		})
	})
	t.Run("endless validator pages", func(t *testing.T) {
		p := newPair(t)
		p.sendFromA(p.far(p.chainB), 0)
		v := p.validatorsAnswer()
		v.Total = 1 << 40
		p.hostile("validators", relayertest.JSON(v))
		within(t, 30*time.Second, func() {
			_, err := planForTest(p.a, p.b, p.clientOnB(), p.b.FromAddrStr, 20, 0)
			require.Error(t, err)
		})
		require.LessOrEqual(t, p.nodeA.Calls("validators"), 1000, "the node was asked for page after page")
	})
}
