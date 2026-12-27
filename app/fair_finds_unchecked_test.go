package app_test

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/miner"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/pow"
)

// A lone native "find" whose header proves nothing (made up, ground only
// until its hash is low) must not win the proposer's tie-break
// (fair_finds.go): CheckTx refuses it whatever gas and fee it carries, and
// a proposer only lets finds the block could accept compete, so a real
// find still lands and is paid.
func TestFairFinds_UncheckedFindCannotCensorRealFinds(t *testing.T) {
	c := newTippingChain(t, "0.0001uaeth", "honest", "attacker")
	c.fund("honest")
	c.fund("attacker")
	c.app.PowKeeper.SetDifficulty(c.ctx(), sdkmath.NewInt(4))
	c.block()
	height := c.height
	prevHash, ok := c.app.PowKeeper.GetRecentHash(c.ctx(), height)
	require.True(t, ok)
	diff, ok := c.app.PowKeeper.GetRecentDifficulty(c.ctx(), height)
	require.True(t, ok)

	var n atomic.Uint64
	real, ok := miner.Search(context.Background(), miner.Header{Height: uint64(height), Timestamp: e2eGenesisTime.Unix(),
		PrevHash: prevHash, MerkleRoot: miner.MerkleRoot, Difficulty: diff.Uint64(), Miner: c.addr("honest")}, 0, 1, 1_000_000, &n)
	require.True(t, ok)
	realHash := miner.Hash(real.Bytes())
	honestTx := c.signWithFee("honest", &pow.MsgSubmitPoW{Miner: c.addr("honest").String(), Submission: &pow.MsgSubmitPoW_Native{Native: &pow.NativeSubmission{
		Height: real.Height, Timestamp: real.Timestamp, PrevHash: real.PrevHash, MerkleRoot: real.MerkleRoot, Nonce: real.Nonce, Difficulty: real.Difficulty,
	}}}, 0)

	fake := miner.Header{Height: 1, Timestamp: 1, PrevHash: make([]byte, 32), MerkleRoot: miner.MerkleRoot, Difficulty: 1, Miner: c.addr("attacker")}
	for bytes.Compare(miner.Hash(fake.Bytes()), realHash) >= 0 {
		fake.Nonce++
	}
	info := c.app.AccountKeeper.GetAccount(c.ctx(), c.addr("attacker"))
	signed, err := c.w.BuildAndSignMsgTx("attacker", &pow.MsgSubmitPoW{Miner: c.addr("attacker").String(), Submission: &pow.MsgSubmitPoW_Native{Native: &pow.NativeSubmission{
		Height: fake.Height, Timestamp: fake.Timestamp, PrevHash: fake.PrevHash, MerkleRoot: fake.MerkleRoot, Nonce: fake.Nonce, Difficulty: fake.Difficulty,
	}}}, wallet.TxParams{ChainID: c.chainID, AccountNumber: info.GetAccountNumber(), Sequence: info.GetSequence(),
		GasLimit: 1_000_001, Fees: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 101))})
	require.NoError(t, err)
	fakeTx := signed.Bytes

	require.Zero(t, checkTx(t, c, honestTx).Code)
	require.NotZero(t, checkTx(t, c, fakeTx).Code, "CheckTx checks a paying lone find's proof of work too")

	// As if it had passed CheckTx before the chain moved on: put it in the
	// mempool directly. The proposer still lets only a find the block could
	// accept compete.
	decoded, err := c.app.TxDecode(fakeTx)
	require.NoError(t, err)
	require.NoError(t, c.app.Mempool().Insert(c.ctx().WithPriority(app.MiningPriority), decoded))

	honestBefore := c.app.BankKeeper.GetBalance(c.ctx(), c.addr("honest"), "uaeth")
	proposal := c.propose(1 << 20)
	require.True(t, containsTx(proposal, honestTx), "the real find is in the proposal")
	c.block(proposal...)
	honestAfter := c.app.BankKeeper.GetBalance(c.ctx(), c.addr("honest"), "uaeth")
	require.True(t, honestAfter.Amount.GT(honestBefore.Amount), "the real find was paid")
}

func containsTx(txs [][]byte, tx []byte) bool {
	for _, x := range txs {
		if bytes.Equal(x, tx) {
			return true
		}
	}
	return false
}
