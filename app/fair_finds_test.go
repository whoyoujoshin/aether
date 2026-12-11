package app_test

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"

	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/miner"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/pow"
)

// Two miners' finds wait for the same block. The block takes one, and
// it is the luckier (lower scrypt hash) whatever the addresses: before,
// the mempool's tie-break by address gave it to the address that sorts
// last (docs/AGENT-ECONOMY.md, run 3). The other waits in the mempool
// and lands in the next block.
func TestFairFinds_TheLuckierFindGetsTheBlock(t *testing.T) {
	c := newTippingChain(t, "0.0001uaeth", "m1", "m2")
	c.fund("m1")
	c.fund("m2")
	c.app.PowKeeper.SetDifficulty(c.ctx(), sdkmath.NewInt(4))
	c.block()
	height := c.height
	prevHash, ok := c.app.PowKeeper.GetRecentHash(c.ctx(), height)
	require.True(t, ok)
	diff, ok := c.app.PowKeeper.GetRecentDifficulty(c.ctx(), height)
	require.True(t, ok)

	// early sorts before late as a string: the old rule's winner was late.
	early, late := "m1", "m2"
	if c.addr(early).String() > c.addr(late).String() {
		early, late = late, early
	}
	header := func(name string) miner.Header {
		return miner.Header{Height: uint64(height), Timestamp: e2eGenesisTime.Unix(), PrevHash: prevHash,
			MerkleRoot: miner.MerkleRoot, Difficulty: diff.Uint64(), Miner: c.addr(name)}
	}
	search := func(name string, start uint64) (miner.Header, []byte) {
		var n atomic.Uint64
		f, ok := miner.Search(context.Background(), header(name), start, 1, 1_000_000, &n)
		require.True(t, ok)
		return f, miner.Hash(f.Bytes())
	}
	// Pick finds where the early address's hash is the lower one: the
	// case the old rule got wrong.
	var earlyFind, lateFind miner.Header
	for start := uint64(0); ; {
		var eh, lh []byte
		earlyFind, eh = search(early, start)
		lateFind, lh = search(late, start)
		if bytes.Compare(eh, lh) < 0 {
			break
		}
		start = earlyFind.Nonce + 1
		if lateFind.Nonce+1 > start {
			start = lateFind.Nonce + 1
		}
	}
	tx := func(name string, f miner.Header) []byte {
		return c.signWithFee(name, &pow.MsgSubmitPoW{Miner: c.addr(name).String(), Submission: &pow.MsgSubmitPoW_Native{Native: &pow.NativeSubmission{
			Height: f.Height, Timestamp: f.Timestamp, PrevHash: f.PrevHash, MerkleRoot: f.MerkleRoot, Nonce: f.Nonce, Difficulty: f.Difficulty,
		}}}, 0)
	}
	lateTx, earlyTx := tx(late, lateFind), tx(early, earlyFind)
	require.Zero(t, checkTx(t, c, lateTx).Code)
	require.Zero(t, checkTx(t, c, earlyTx).Code)
	require.Equal(t, 2, c.app.Mempool().CountTx())

	// The proposal carries only the luckier find, from the early address.
	first := c.propose(1 << 20)
	require.Equal(t, [][]byte{earlyTx}, first)
	out := c.block(first...)
	require.Zero(t, out[0].Code, out[0].Log)

	// The other waited, and the next block takes it.
	second := c.propose(1 << 20)
	require.Equal(t, [][]byte{lateTx}, second)
	out = c.block(second...)
	require.Zero(t, out[0].Code, out[0].Log)
}

// With one find, or none, a proposal is left as it is.
func TestFairFinds_NothingToChooseBetween(t *testing.T) {
	c := newTippingChain(t, "0.0001uaeth", "m1", "a")
	c.fund("m1")
	c.fund("a")
	floor := int64(40)
	s := c.signWithFee("a", send(c.addr("a"), 1), floor)
	require.Zero(t, checkTx(t, c, s).Code)
	require.Equal(t, [][]byte{s}, c.propose(1<<20))
	_ = sdk.AccAddress{}
}

// A miner whose find loses the block may have more transactions behind
// it in the same proposal (agents mine and pay from one account). Those
// were checked against the sequence the dropped find used, so the
// proposal must leave them out too: otherwise ProcessProposal rejects
// the block, every round, and the chain halts (agentsim run 4 did, at
// block 88).
func TestFairFinds_ALosingFindTakesItsSendersLaterTxsWithIt(t *testing.T) {
	c := newTippingChain(t, "0.0001uaeth", "m1", "m2")
	c.fund("m1")
	c.fund("m2")
	c.app.PowKeeper.SetDifficulty(c.ctx(), sdkmath.NewInt(4))
	c.block()
	height := c.height
	prevHash, ok := c.app.PowKeeper.GetRecentHash(c.ctx(), height)
	require.True(t, ok)
	diff, ok := c.app.PowKeeper.GetRecentDifficulty(c.ctx(), height)
	require.True(t, ok)
	search := func(name string, start uint64) (miner.Header, []byte) {
		var n atomic.Uint64
		h := miner.Header{Height: uint64(height), Timestamp: e2eGenesisTime.Unix(), PrevHash: prevHash,
			MerkleRoot: miner.MerkleRoot, Difficulty: diff.Uint64(), Miner: c.addr(name)}
		f, ok := miner.Search(context.Background(), h, start, 1, 1_000_000, &n)
		require.True(t, ok)
		return f, miner.Hash(f.Bytes())
	}
	// m1's find is the unlucky one.
	var f1, f2 miner.Header
	for start := uint64(0); ; {
		var h1, h2 []byte
		f1, h1 = search("m1", start)
		f2, h2 = search("m2", start)
		if bytes.Compare(h1, h2) > 0 {
			break
		}
		start = max(f1.Nonce, f2.Nonce) + 1
	}
	findTx := func(name string, f miner.Header) []byte {
		return c.signWithFee(name, &pow.MsgSubmitPoW{Miner: c.addr(name).String(), Submission: &pow.MsgSubmitPoW_Native{Native: &pow.NativeSubmission{
			Height: f.Height, Timestamp: f.Timestamp, PrevHash: f.PrevHash, MerkleRoot: f.MerkleRoot, Nonce: f.Nonce, Difficulty: f.Difficulty,
		}}}, 0)
	}
	unlucky := findTx("m1", f1)
	require.Zero(t, checkTx(t, c, unlucky).Code)
	lucky := findTx("m2", f2)
	require.Zero(t, checkTx(t, c, lucky).Code)
	// m1 pays right after its find: the next sequence.
	info := c.app.AccountKeeper.GetAccount(c.ctx(), c.addr("m1"))
	signed, err := c.w.BuildAndSignMsgTx("m1", send(c.addr("m1"), 1), wallet.TxParams{
		ChainID: c.chainID, AccountNumber: info.GetAccountNumber(), Sequence: info.GetSequence() + 1,
		GasLimit: 400_000, Fees: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 40)),
	})
	require.NoError(t, err)
	pay := signed.Bytes
	require.Zero(t, checkTx(t, c, pay).Code)

	proposal := c.propose(1 << 20)
	require.Equal(t, [][]byte{lucky}, proposal, "the lucky find alone: m1's find and its payment wait")
	res, err := c.app.ProcessProposal(&abci.RequestProcessProposal{Height: c.height + 1, Time: e2eGenesisTime, Txs: proposal})
	require.NoError(t, err)
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, res.Status)
	out := c.block(proposal...)
	require.Zero(t, out[0].Code, out[0].Log)

	// Next block: m1's find and payment, in order.
	next := c.propose(1 << 20)
	require.Equal(t, [][]byte{unlucky, pay}, next)
	res, err = c.app.ProcessProposal(&abci.RequestProcessProposal{Height: c.height + 1, Time: e2eGenesisTime, Txs: next})
	require.NoError(t, err)
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, res.Status)
}
