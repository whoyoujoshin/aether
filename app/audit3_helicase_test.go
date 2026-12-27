package app

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	ibctransfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	ibctesting "github.com/cosmos/ibc-go/v8/testing"
	"github.com/stretchr/testify/require"
)

// audit3Process is how a validator answers a proposal of txs at the
// next height.
func audit3Process(t *testing.T, chain *ibctesting.TestChain, txs ...[]byte) abci.ResponseProcessProposal_ProposalStatus {
	t.Helper()
	app := chain.App.(*App)
	res, err := app.ProcessProposal(&abci.RequestProcessProposal{
		Height: app.LastBlockHeight() + 1, Time: chain.CurrentHeader.Time, Txs: txs,
		NextValidatorsHash: chain.NextVals.Hash(), ProposerAddress: chain.CurrentHeader.ProposerAddress,
	})
	require.NoError(t, err)
	return res.Status
}

// audit3Prepare is what a proposer holding source's batch proposes for
// the next height.
func audit3Prepare(t *testing.T, chain *ibctesting.TestChain, source HelicaseSource) [][]byte {
	t.Helper()
	app := chain.App.(*App)
	chain.Coordinator.UpdateTimeForChain(chain)
	app.SetHelicaseSource(source)
	defer app.SetHelicaseSource(nil)
	prep, err := app.PrepareProposal(&abci.RequestPrepareProposal{
		Height: app.LastBlockHeight() + 1, Time: chain.CurrentHeader.Time, MaxTxBytes: 1 << 20,
		NextValidatorsHash: chain.NextVals.Hash(), ProposerAddress: chain.CurrentHeader.ProposerAddress,
	})
	require.NoError(t, err)
	return prep.Txs
}

// audit3Force executes and commits a block of txs with no proposal
// checks at all: what happens when a block carrying them is decided,
// whoever voted for it.
func audit3Force(t *testing.T, chain *ibctesting.TestChain, txs ...[]byte) *abci.ResponseFinalizeBlock {
	t.Helper()
	app := chain.App.(*App)
	res, err := app.FinalizeBlock(&abci.RequestFinalizeBlock{
		Height: app.LastBlockHeight() + 1, Time: chain.CurrentHeader.Time, Txs: txs,
		NextValidatorsHash: chain.NextVals.Hash(), ProposerAddress: chain.CurrentHeader.ProposerAddress,
	})
	require.NoError(t, err)
	commitHelicaseBlock(t, chain, res)
	chain.Coordinator.IncrementTime()
	return res
}

// audit3Mempools is the node with and without an app-side mempool.
// aetherd always runs the second (TippingMempoolOption).
var audit3Mempools = map[string][]func(*baseapp.BaseApp){
	"no app mempool":   nil,
	"priority mempool": {baseapp.SetMempool(NewTippingMempool(5000))},
}

// HEL-2. Every validator runs each message's ValidateBasic on every
// transaction of a proposal and rejects the whole proposal on one
// failure. A proposer that takes a relay transaction failing it from its
// worker proposes a block nobody accepts, for as long as the worker
// hands it over.
func TestAudit3_HelicaseProposesARelayTxThatEveryValidatorRejects(t *testing.T) {
	for name, opts := range audit3Mempools {
		t.Run(name, func(t *testing.T) {
			activateHelicaseAt(t, 0)
			coord := &ibctesting.Coordinator{T: t, CurrentTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
			chain := newIBCTestChainWithOptions(t, coord, "aether-test-a", opts...)
			app := chain.App.(*App)

			good := encodeRelay(t, app, wellFormedRecv())
			noData := channeltypes.NewPacket(nil, 1, "transfer", "channel-0", "transfer", "channel-0", clienttypes.ZeroHeight(), 1)
			bad := map[string][]byte{
				"a packet with no data":                  encodeRelay(t, app, channeltypes.NewMsgRecvPacket(noData, []byte("proof"), clienttypes.NewHeight(0, 1), HelicaseAddress.String())),
				"a client update with no client message": encodeRelay(t, app, &clienttypes.MsgUpdateClient{ClientId: "07-tendermint-0", Signer: HelicaseAddress.String()}),
				"a packet with no proof": encodeRelay(t, app, channeltypes.NewMsgRecvPacket(
					channeltypes.NewPacket([]byte("data"), 1, "transfer", "channel-0", "transfer", "channel-0", clienttypes.ZeroHeight(), 1),
					nil, clienttypes.NewHeight(0, 1), HelicaseAddress.String())),
			}
			for what, tx := range bad {
				proposed := audit3Prepare(t, chain, fixedHelicaseSource{tx, good})
				status := audit3Process(t, chain, proposed...)
				require.Equalf(t, abci.ResponseProcessProposal_ACCEPT, status,
					"%s: the proposer put %d relay transactions in its block and validators answered %s", what, len(proposed), status)
				require.Equalf(t, [][]byte{good}, proposed, "%s: the good relay transaction must still be proposed, alone", what)
			}
		})
	}
}

// audit3Relayed sets up Aether (A) and another chain with a transfer
// channel and delivers one packet to A in an unsigned relay transaction.
// It returns that transaction.
func audit3Relayed(t *testing.T, opts ...func(*baseapp.BaseApp)) (*ibctesting.TestChain, []byte) {
	t.Helper()
	activateHelicaseAt(t, 0)
	coord := &ibctesting.Coordinator{T: t, CurrentTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	chainA := newIBCTestChainWithOptions(t, coord, "aether-test-a", opts...)
	chainB := newIBCTestChain(t, coord, "aether-test-b")
	coord.Chains = map[string]*ibctesting.TestChain{chainA.ChainID: chainA, chainB.ChainID: chainB}
	path := ibctesting.NewTransferPath(chainA, chainB)
	coord.Setup(path)

	relayed := 0
	var last []byte
	chainA.SendMsgsOverride = relayViaHelicase(t, chainA, &relayed, &last)
	msg := ibctransfertypes.NewMsgTransfer(path.EndpointB.ChannelConfig.PortID, path.EndpointB.ChannelID,
		sdk.NewCoin("uaeth", sdkmath.NewInt(250)), chainB.SenderAccount.GetAddress().String(), chainA.SenderAccount.GetAddress().String(),
		clienttypes.NewHeight(0, 1_000_000), 0, "")
	res, err := chainB.SendMsgs(msg)
	require.NoError(t, err)
	packet, err := ibctesting.ParsePacketFromEvents(res.Events)
	require.NoError(t, err)
	// A client update, then the packet in a relay transaction of its
	// own: last is the one that delivered it.
	require.NoError(t, path.RelayPacket(packet))
	require.NotNil(t, last)
	tx, err := chainA.App.(*App).TxDecode(last)
	require.NoError(t, err)
	_, isRecv := tx.GetMsgs()[0].(*channeltypes.MsgRecvPacket)
	require.True(t, isRecv)
	chainA.SendMsgsOverride = nil
	return chainA, last
}

// audit3HasEvent reports whether res's first transaction emitted an
// event of this type.
func audit3HasEvent(res *abci.ResponseFinalizeBlock, typ string) bool {
	for _, ev := range res.TxResults[0].Events {
		if ev.Type == typ {
			return true
		}
	}
	return false
}

// HEL-1. A relay transaction has no signature and no sequence: the bytes
// that delivered a packet are valid again in any later block, at no
// cost, where they execute as a no-op with code 0, the same hash and no
// write_acknowledgement event. CometBFT's index keeps one result per
// hash, so a proposer repeating them, a week later as well as a block
// later, erases the acknowledgement from every node's index. Validators
// that saw the transaction execute must vote against that block.
func TestAudit3_HelicaseReplayedRelayTxWipesTheAckFromTheIndex(t *testing.T) {
	for name, opts := range audit3Mempools {
		t.Run(name, func(t *testing.T) {
			chain, delivered := audit3Relayed(t, opts...)
			app := chain.App.(*App)

			// Well past the ten blocks a proposer used to remember.
			for i := 0; i < 15; i++ {
				audit3Force(t, chain)
			}
			require.Equal(t, abci.ResponseProcessProposal_REJECT, audit3Process(t, chain, delivered),
				"validators accepted a block repeating a relay transaction that executed 15 blocks ago")
			require.Empty(t, audit3Prepare(t, chain, fixedHelicaseSource{delivered}),
				"a proposer proposed a relay transaction that executed 15 blocks ago")

			// What the block they refuse would have done: code 0, same
			// hash, and no acknowledgement event.
			res := audit3Force(t, chain, delivered)
			require.Zero(t, res.TxResults[0].Code)
			require.False(t, audit3HasEvent(res, channeltypes.EventTypeWriteAck))

			// Twice in one block is refused whether or not it ran before.
			fresh := encodeRelay(t, app, wellFormedRecv())
			require.Equal(t, abci.ResponseProcessProposal_ACCEPT, audit3Process(t, chain, fresh))
			require.Equal(t, abci.ResponseProcessProposal_REJECT, audit3Process(t, chain, fresh, fresh),
				"validators accepted a block carrying the same relay transaction twice")
			require.Len(t, audit3Prepare(t, chain, fixedHelicaseSource{fresh, fresh}), 1)
		})
	}
}

// Only what executed is remembered: a relay transaction that failed did
// nothing, and the same bytes may be right in a later block (a packet
// relayed before the client update it needs).
func TestAudit3_HelicaseAFailedRelayTxMayBeProposedAgain(t *testing.T) {
	activateHelicaseAt(t, 0)
	chain := helicaseTestChain(t)
	app := chain.App.(*App)
	tx := encodeRelay(t, app, wellFormedRecv()) // no such channel: fails when it runs
	res := audit3Force(t, chain, tx)
	require.NotZero(t, res.TxResults[0].Code)
	for i := 0; i < helicaseRecentBlocks+1; i++ {
		audit3Force(t, chain)
	}
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, audit3Process(t, chain, tx))
	require.Equal(t, [][]byte{tx}, audit3Prepare(t, chain, fixedHelicaseSource{tx}))
}

// The memory is bounded in blocks and in entries, and nothing but relay
// transactions goes into it.
func TestAudit3_HelicaseReplayMemoryIsBounded(t *testing.T) {
	var s helicaseState
	tx := func(i int) []byte { return []byte(fmt.Sprintf("relay-%d", i)) }
	for h := int64(1); h <= 50; h++ {
		s.noteDone(h, tx(int(h)))
	}
	require.EqualValues(t, 7, s.doneAt(60, tx(7)))
	require.Zero(t, s.doneAt(7, tx(7)), "not before the block it ran in")
	require.Zero(t, s.doneAt(7+helicaseReplayWindow, tx(7)), "forgotten after the window")
	require.EqualValues(t, 7, s.doneAt(6+helicaseReplayWindow, tx(7)))

	s.noteDone(60+helicaseReplayWindow, tx(1000))
	require.Len(t, s.order, 1, "entries out of the window are dropped")
	require.Len(t, s.done, 1)

	var full helicaseState
	for i := 0; i < helicaseReplayMax+500; i++ {
		full.noteDone(5, tx(i))
	}
	require.LessOrEqual(t, len(full.order), helicaseReplayMax)
	require.Equal(t, len(full.order), len(full.done))
	require.Zero(t, full.doneAt(6, tx(0)), "the oldest go first when it is full")
	require.EqualValues(t, 5, full.doneAt(6, tx(helicaseReplayMax+499)))

	// A signed transaction that succeeded is not remembered.
	activateHelicaseAt(t, 0)
	chain := helicaseTestChain(t)
	app := chain.App.(*App)
	app.noteRelayTxsDone(&abci.RequestFinalizeBlock{Height: 5, Txs: [][]byte{[]byte("not a transaction")}},
		&abci.ResponseFinalizeBlock{TxResults: []*abci.ExecTxResult{{Code: 0}}})
	app.noteRelayTxsDone(&abci.RequestFinalizeBlock{Height: 5, Txs: [][]byte{nil, nil}}, &abci.ResponseFinalizeBlock{})
	app.noteRelayTxsDone(&abci.RequestFinalizeBlock{Height: 5, Txs: [][]byte{nil}}, nil)
	require.Empty(t, app.helicase.done)
}

// audit3Shape is what consensus fixes about a block's execution that
// doesn't depend on the keys a test run happened to generate: each
// transaction's code, codespace, gas wanted and used, and its events
// with their attribute keys.
func audit3Shape(res *abci.ResponseFinalizeBlock) string {
	var b strings.Builder
	events := func(evs []abci.Event) {
		for _, ev := range evs {
			keys := make([]string, 0, len(ev.Attributes))
			for _, a := range ev.Attributes {
				keys = append(keys, a.Key)
			}
			fmt.Fprintf(&b, "  %s(%s)\n", ev.Type, strings.Join(keys, ","))
		}
	}
	for i, r := range res.TxResults {
		fmt.Fprintf(&b, "tx %d: code=%d codespace=%q wanted=%d used=%d\n", i, r.Code, r.Codespace, r.GasWanted, r.GasUsed)
		events(r.Events)
	}
	fmt.Fprintf(&b, "block events:\n")
	events(res.Events)
	fmt.Fprintf(&b, "validator updates: %d\n", len(res.ValidatorUpdates))
	return b.String()
}

// TestAudit3_ExecutionShape runs the blocks this change is about through
// FinalizeBlock alone (no proposal checks) and prints a digest of how
// each executed. The same digest on the tree without the change and on
// the tree with it is the evidence that no block executes differently:
// the change is in what a proposer proposes and how a validator votes.
// A second node that remembers nothing must execute them identically
// too (see ..._MemoryDoesNotChangeExecution).
func TestAudit3_ExecutionShape(t *testing.T) {
	var all []string
	for _, name := range []string{"no app mempool", "priority mempool"} {
		chain, delivered := audit3Relayed(t, audit3Mempools[name]...)
		app := chain.App.(*App)
		noData := channeltypes.NewPacket(nil, 1, "transfer", "channel-0", "transfer", "channel-0", clienttypes.ZeroHeight(), 1)
		badBasic := encodeRelay(t, app, channeltypes.NewMsgRecvPacket(noData, []byte("proof"), clienttypes.NewHeight(0, 1), HelicaseAddress.String()))
		fresh := encodeRelay(t, app, wellFormedRecv())
		blocks := [][][]byte{
			{delivered},                   // a replay, one block on
			{delivered, delivered},        // twice in a block
			{badBasic},                    // fails its own basic checks
			{fresh, fresh, badBasic},      // a mix
			{},                            // empty
			{delivered, fresh},            // again later
			{[]byte("not a transaction")}, // undecodable
		}
		for i, txs := range blocks {
			res := audit3Force(t, chain, txs...)
			all = append(all, fmt.Sprintf("== %s, block %d\n%s", name, i, audit3Shape(res)))
		}
	}
	sort.Strings(all)
	text := strings.Join(all, "")
	t.Logf("execution digest %x (%d bytes of shape)", sha256.Sum256([]byte(text)), len(text))
}

// With the memory primed and with it empty, as after a restart, the same
// blocks execute the same way: the memory decides votes and proposals
// and nothing else.
func TestAudit3_MemoryDoesNotChangeExecution(t *testing.T) {
	run := func(forget bool) string {
		chain, delivered := audit3Relayed(t)
		app := chain.App.(*App)
		fresh := encodeRelay(t, app, wellFormedRecv())
		require.NotZero(t, app.helicase.doneAt(app.LastBlockHeight()+1, delivered), "the node remembers the delivery")
		if forget {
			app.helicase.forgetForTest()
		}
		return audit3Shape(audit3Force(t, chain, delivered, delivered, fresh)) + audit3Shape(audit3Force(t, chain, delivered))
	}
	require.Equal(t, run(false), run(true), "a block's results differ with the node's memory")
}
