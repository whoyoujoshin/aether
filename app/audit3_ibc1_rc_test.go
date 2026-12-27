package app

import (
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	ibctransfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	ibctesting "github.com/cosmos/ibc-go/v8/testing"
	"github.com/stretchr/testify/require"
)

// Audit pass 3, IBC-1: the recipient guard read every transfer channel
// to tell whether a 20-byte address was a channel's escrow, on the
// sender's gas, and anyone may open channels. These helpers and the test
// below use nothing the fix adds, so they also run on a tree without it.

// ibc1Path is a transfer path from chainID (the chain under test) to a
// chain that stands in for the counterparty.
func ibc1Path(t *testing.T, chainID string) (*ibctesting.Path, *ibctesting.TestChain, *ibctesting.TestChain) {
	t.Helper()
	coord := &ibctesting.Coordinator{T: t, CurrentTime: time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)}
	a := newIBCTestChain(t, coord, chainID)
	b := newIBCTestChain(t, coord, "aether-test-b")
	coord.Chains = map[string]*ibctesting.TestChain{a.ChainID: a, b.ChainID: b}
	path := ibctesting.NewTransferPath(a, b)
	coord.Setup(path)
	return path, a, b
}

// ibc1OpenInit is a stranger's MsgChannelOpenInit on the transfer port:
// it needs only a connection, and leaves a channel in INIT for good.
func ibc1OpenInit(chain *ibctesting.TestChain, connectionID string) *channeltypes.MsgChannelOpenInit {
	return channeltypes.NewMsgChannelOpenInit(ibctransfertypes.PortID, ibctransfertypes.Version, channeltypes.UNORDERED,
		[]string{connectionID}, ibctransfertypes.PortID, chain.SenderAccount.GetAddress().String())
}

// ibc1OpenStrangers opens n more transfer channels on chain, 50 a
// transaction, and returns the gas one transaction of 50 used.
func ibc1OpenStrangers(t *testing.T, chain *ibctesting.TestChain, connectionID string, n int) (gasPer50 int64) {
	t.Helper()
	for n > 0 {
		k := min(n, 50)
		msgs := make([]sdk.Msg, k)
		for i := range msgs {
			msgs[i] = ibc1OpenInit(chain, connectionID)
		}
		res, err := chain.SendMsgs(msgs...)
		require.NoError(t, err)
		if k == 50 {
			gasPer50 = res.GasUsed
		}
		n -= k
	}
	return gasPer50
}

// ibc1TransferGas sends 1 uaeth over the path's channel in a real signed
// transaction and returns the gas it used.
func ibc1TransferGas(t *testing.T, path *ibctesting.Path, a, b *ibctesting.TestChain) int64 {
	t.Helper()
	res, err := a.SendMsgs(ibctransfertypes.NewMsgTransfer(ibctransfertypes.PortID, path.EndpointA.ChannelID, sdk.NewInt64Coin("uaeth", 1),
		a.SenderAccount.GetAddress().String(), b.SenderAccount.GetAddress().String(), clienttypes.NewHeight(0, 1_000_000), 0, ""))
	require.NoError(t, err)
	return res.GasUsed
}

// On a chain with every rule on (a rehearsal chain), an outgoing
// transfer costs the same gas however many channels strangers have
// opened. Without the fix each stranger's channel adds about 239 gas to
// every transfer, for good.
func TestAudit3_IBC1_TransferGasFlat(t *testing.T) {
	path, a, b := ibc1Path(t, "aether-rc-ibc1")
	ibc1TransferGas(t, path, a, b) // the first transfer also creates the escrow's account
	before := ibc1TransferGas(t, path, a, b)
	ibc1OpenStrangers(t, a, path.EndpointA.ConnectionID, 300)
	after := ibc1TransferGas(t, path, a, b)
	t.Logf("a transfer used %d gas before and %d after 300 strangers' channels", before, after)
	require.Less(t, after-before, int64(5000), "300 strangers' channels must not make a transfer dearer")
	require.Greater(t, after-before, int64(-5000), "nor cheaper: the two transfers do the same work")
}
