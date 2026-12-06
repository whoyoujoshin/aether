package app

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	icahosttypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host/types"
	icatypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	ibctesting "github.com/cosmos/ibc-go/v8/testing"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
)

// The gate opens at ICAHostOffHeight on aether-1, from block 1 on
// rehearsal chains, and never elsewhere.
func TestICAHostOff_Heights(t *testing.T) {
	at := func(chainID string, h int64) sdk.Context {
		return sdk.Context{}.WithChainID(chainID).WithBlockHeight(h)
	}
	require.False(t, icaHostOff(at(gates.MainnetChainID, ICAHostOffHeight-1)))
	require.True(t, icaHostOff(at(gates.MainnetChainID, ICAHostOffHeight)))
	require.True(t, icaHostOff(at("aether-rc-1", 1)))
	require.False(t, icaHostOff(at("aether-testnet-1", 10_000_000)))
	require.False(t, icaHostOff(at("aether-ica-b", 10_000_000)))
	require.False(t, icaHostOff(at("", 10_000_000)))
}

// With the host off, a controller chain can't open an interchain account
// here (the host refuses the channel), and a host packet on a channel
// opened before the height gets an error acknowledgement. A chain where
// it's on (the controller here) still opens them: TestICARegisterAndExecute.
func TestICAHostOff_RefusesChannelsAndPackets(t *testing.T) {
	coord := &ibctesting.Coordinator{T: t, CurrentTime: testGenesisTime}
	controller := newIBCTestChain(t, coord, "aether-ica-a")
	host := newIBCTestChain(t, coord, "aether-rc-icahost")
	coord.Chains = map[string]*ibctesting.TestChain{controller.ChainID: controller, host.ChainID: host}

	path := ibctesting.NewPath(controller, host)
	coord.SetupClients(path)
	coord.SetupConnections(path)

	owner := controller.SenderAccount.GetAddress().String()
	version := icaTestVersion(path.EndpointA.ConnectionID)
	path.EndpointA.ChannelConfig.Order = channeltypes.ORDERED
	path.EndpointB.ChannelConfig.Order = channeltypes.ORDERED
	path.EndpointA.ChannelConfig.Version = version
	path.EndpointB.ChannelConfig.Version = version

	appA := controller.App.(*App)
	channelSeq := appA.IBCKeeper.ChannelKeeper.GetNextChannelSequence(controller.GetContext())
	require.NoError(t, appA.ICAControllerKeeper.RegisterInterchainAccountWithOrdering(
		controller.GetContext(), path.EndpointA.ConnectionID, owner, version, channeltypes.ORDERED,
	))
	controller.NextBlock()

	portID, err := icatypes.NewControllerPortID(owner)
	require.NoError(t, err)
	path.EndpointA.ChannelConfig.PortID = portID
	path.EndpointA.ChannelID = channeltypes.FormatChannelIdentifier(channelSeq)
	path.EndpointB.ChannelConfig.PortID = icatypes.HostPortID

	err = path.EndpointB.ChanOpenTry()
	require.ErrorContains(t, err, icahosttypes.ErrHostSubModuleDisabled.Error())

	appB := host.App.(*App)
	_, found := appB.ICAHostKeeper.GetInterchainAccountAddress(host.GetContext(), path.EndpointA.ConnectionID, portID)
	require.False(t, found, "no interchain account on the host")

	// A host packet, as on a channel opened before the height.
	ack := newICAHostGate(appB.ICAHostKeeper).OnRecvPacket(host.GetContext(), channeltypes.Packet{
		SourcePort: portID, SourceChannel: "channel-0",
		DestinationPort: icatypes.HostPortID, DestinationChannel: "channel-0", Data: []byte("{}"),
	}, nil)
	require.False(t, ack.Success())
}
