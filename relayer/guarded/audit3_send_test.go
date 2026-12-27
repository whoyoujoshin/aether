package guarded_test

import (
	"sync"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/relayer"
)

// signer is a signing relayer chain on b whose node answers simulations
// with answer, and a record of what it was asked to broadcast.
func signerWithSimulation(t *testing.T, p *pair, answer *txtypes.SimulateResponse) (*relayer.Chain, func() []sdk.FeeTx) {
	c := p.nodeB.SigningChain(t, "aether")
	p.nodeB.Query = func(req *abci.RequestQuery) (*abci.ResponseQuery, bool) {
		if req.Path != "/cosmos.tx.v1beta1.Service/Simulate" {
			return nil, false
		}
		bz, err := answer.Marshal()
		require.NoError(t, err)
		return &abci.ResponseQuery{Value: bz, Height: req.Height}, true
	}
	var mu sync.Mutex
	var seen []sdk.FeeTx
	p.nodeB.Broadcast = func(bz []byte) uint32 {
		tx, err := p.chainB.TxConfig.TxDecoder()(bz)
		require.NoError(t, err)
		mu.Lock()
		seen = append(seen, tx.(sdk.FeeTx))
		mu.Unlock()
		return 1 // refused by the mempool: the test doesn't wait for a block
	}
	return c, func() []sdk.FeeTx { mu.Lock(); defer mu.Unlock(); return seen }
}

func selfSend(p *pair) sdk.Msg {
	addr := p.chainB.SenderAccount.GetAddress()
	return banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewCoin(sdk.DefaultBondDenom, sdkmath.NewInt(1))))
}

// REL-4. The gas limit, and with a gas price the fee, comes from the
// node's simulation. A node that answers with a huge number must not
// have the relayer sign its balance away as one transaction's fee.
func TestAudit3_REL4_AHugeSimulatedGasIsNotSigned(t *testing.T) {
	p := newPair(t)
	c, broadcasts := signerWithSimulation(t, p, &txtypes.SimulateResponse{GasInfo: &sdk.GasInfo{GasUsed: 300_000_000}})

	var err error
	within(t, 60*time.Second, func() { err = sendForTest(c, selfSend(p)) })
	require.Error(t, err)
	for _, tx := range broadcasts() {
		t.Errorf("signed and broadcast a transaction with a gas limit of %d and a fee of %s", tx.GetGas(), tx.GetFee())
	}
}

// REL-4. A simulation answer with no gas information is an error, not a
// panic.
func TestAudit3_REL4_ASimulationWithoutGasInfoIsAnError(t *testing.T) {
	for name, answer := range map[string]*txtypes.SimulateResponse{
		"no gas info": {},
		"zero gas":    {GasInfo: &sdk.GasInfo{}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPair(t)
			c, broadcasts := signerWithSimulation(t, p, answer)
			var err error
			within(t, 60*time.Second, func() { err = sendForTest(c, selfSend(p)) })
			require.Error(t, err)
			require.Empty(t, broadcasts(), "nothing may be signed on a simulation that says nothing")
		})
	}
}

// An honest simulation still goes out, with the gas the node said and
// the fee that follows from it.
func TestAudit3_REL4_AnHonestSimulationIsSigned(t *testing.T) {
	p := newPair(t)
	c, broadcasts := signerWithSimulation(t, p, &txtypes.SimulateResponse{GasInfo: &sdk.GasInfo{GasUsed: 100_000}})
	var err error
	within(t, 60*time.Second, func() { err = sendForTest(c, selfSend(p)) })
	t.Log(err)
	seen := broadcasts()
	require.Len(t, seen, 1)
	require.Equal(t, uint64(130_000), seen[0].GetGas())
	require.Equal(t, "3250stake", seen[0].GetFee().String())
}
