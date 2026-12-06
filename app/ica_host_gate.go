package app

import (
	sdk "github.com/cosmos/cosmos-sdk/types"
	capabilitytypes "github.com/cosmos/ibc-go/modules/capability/types"
	icahost "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host"
	icahostkeeper "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host/keeper"
	icahosttypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"

	"github.com/whoyoujoshin/aether/gates"
)

// The interchain-accounts host off on aether-1 (docs/UPGRADE-ICA-HOST.md).
//
// aether-1's genesis has the host on with allow_messages ["*"]. IBC needs
// no one's permission: once any connection to aether-1 exists, an
// account on the other chain can open an interchain account here and run
// any message from it. Nothing on aether-1 needs that, and the host's
// params can't change by proposal while the spread lock holds, so from
// ICAHostOffHeight the host behaves as if host_enabled were false: it
// refuses to open a host channel and answers every host packet with an
// error acknowledgement, as ibc-go does for a disabled host. The ICA
// controller (Aether accounts controlling accounts elsewhere) is
// unchanged.
//
// Nothing is written to state: the stored params stay, and a binary
// without this change agrees on every block until the first host channel
// handshake or host packet at or after the height, where it splits.
// Rehearsal chains (aether-rc-*) have it from block 1; the retired
// testnet and other devnets never do.

// ICAHostOffHeight is the aether-1 height the host is off from.
const ICAHostOffHeight int64 = 43_200

// icaHostOff says whether the ICA host is off in ctx's block.
func icaHostOff(ctx sdk.Context) bool { return gates.AfterLaunch(ctx, ICAHostOffHeight) }

// icaHostGate is the ICA host's IBC module with the gate in front.
type icaHostGate struct {
	icahost.IBCModule
}

func newICAHostGate(k icahostkeeper.Keeper) icaHostGate {
	return icaHostGate{icahost.NewIBCModule(k)}
}

func (g icaHostGate) OnChanOpenTry(
	ctx sdk.Context,
	order channeltypes.Order,
	connectionHops []string,
	portID, channelID string,
	chanCap *capabilitytypes.Capability,
	counterparty channeltypes.Counterparty,
	counterpartyVersion string,
) (string, error) {
	if icaHostOff(ctx) {
		return "", icahosttypes.ErrHostSubModuleDisabled
	}
	return g.IBCModule.OnChanOpenTry(ctx, order, connectionHops, portID, channelID, chanCap, counterparty, counterpartyVersion)
}

func (g icaHostGate) OnRecvPacket(ctx sdk.Context, packet channeltypes.Packet, relayer sdk.AccAddress) ibcexported.Acknowledgement {
	if icaHostOff(ctx) {
		return channeltypes.NewErrorAcknowledgement(icahosttypes.ErrHostSubModuleDisabled)
	}
	return g.IBCModule.OnRecvPacket(ctx, packet, relayer)
}
