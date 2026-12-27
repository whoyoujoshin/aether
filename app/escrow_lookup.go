package app

import (
	"fmt"
	"sort"
	"strings"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	capabilitytypes "github.com/cosmos/ibc-go/modules/capability/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	porttypes "github.com/cosmos/ibc-go/v8/modules/core/05-port/types"
	host "github.com/cosmos/ibc-go/v8/modules/core/24-host"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"

	"github.com/whoyoujoshin/aether/gates"
)

// The recipient guard's escrow lookup (audit pass 3, IBC-1).
//
// The guard (recipient_guard.go) lets a 20-byte address be credited when
// it is the ICS-20 escrow of one of this chain's transfer channels. An
// escrow address is a hash of "transfer/<channel ID>", so the guard
// answered by reading every transfer channel in state, on the gas of
// whoever was sending: about 239 gas per channel on every credit to a
// 20-byte address that is neither a module account nor a keyless service
// address, which is every outgoing transfer (each credits its channel's
// escrow) and every send the guard goes on to refuse. Opening a channel needs no one's permission and a channel is never
// deleted, so anyone could raise that cost for everyone, for good: about
// 840 channels put a 400,000-gas transfer out of gas, enough of them put
// any transfer past the block's gas limit.
//
// From EscrowLookupHeight the guard reads an index instead
// (x/inflowcap/escrow_index.go): escrow address -> channel ID, one key
// per transfer channel, in x/inflowcap's store.
//
//   - Written with the channel. The transfer route's outermost callbacks
//     (escrowIndexModule) write a channel's entry in OnChanOpenInit and
//     OnChanOpenTry, the only two places ibc-go creates a channel, in
//     the transaction that creates it: a transaction that fails, or one
//     that is only simulated, leaves no entry, as it leaves no channel.
//   - Backfilled once. From the first block the lookup is on,
//     BeginBlock writes the entries of the transfer channels already in
//     state (indexTransferEscrows), before any transaction of the
//     block: all of them in that block when there are at most
//     EscrowBackfillPerBlock, else that many a block until they are all
//     written. The marker is set in the block that writes the last.
//   - Checked on reading. A hit is trusted only if the named channel is
//     in state on the transfer port and its escrow is the address asked
//     about: the lookup can never allow an address the scan refused.
//     A miss refuses only where the backfill's marker is in state; where
//     it isn't yet (a context of the first block made before that
//     block's BeginBlock, or a block of a backfill that takes several),
//     the scan answers.
//
// Which addresses are allowed doesn't change: the escrow of every
// channel on the transfer port, in whatever state (INIT and TRYOPEN
// that never open, OPEN, CLOSED), and no other port's.
//
// The cost does: two reads for a hit (the entry, the channel) and two
// for a miss (no entry, the marker), through the context's own gas
// meter, whatever the number of channels, once the marker is set. Gas used is
// part of every transaction's result, so the change has a height: below
// it on aether-1 the scan runs exactly as before and nothing is written.
// Opening a transfer channel costs one more write from the height. A
// binary without it reports different gas from the first transaction at
// or after the height that credits a 20-byte address (any outgoing
// transfer), and splits there; block H itself writes the index marker.
// Rehearsal chains (aether-rc-*) have it from block 1; the retired
// testnet, other devnets and an empty chain ID never do.

// EscrowLookupHeight is the aether-1 height the indexed lookup applies
// from: the consensus hardening release's, never until a release sets it
// (a test holds it equal to the release's other heights).
const EscrowLookupHeight = gates.ConsensusHardeningHeight

// escrowLookupHeight is what the gate reads, so tests can move it.
var escrowLookupHeight = EscrowLookupHeight

// escrowLookupGate is the height gate alone.
func escrowLookupGate(ctx sdk.Context) bool { return gates.Hardening(ctx, escrowLookupHeight) }

// escrowLookupOn reports whether the index is written and read in ctx's
// block. The index lives in x/inflowcap's store, which every chain the
// gate can open on (aether-1, aether-rc-*) has from block 1, as it has
// IBC; were either ever missing, the scan would go on answering.
func (app *App) escrowLookupOn(ctx sdk.Context) bool {
	return app.ibcWired && app.inflowCapWired && escrowLookupGate(ctx)
}

// isTransferEscrow reports whether to is the escrow address of a channel
// on this chain's transfer port.
func (app *App) isTransferEscrow(ctx sdk.Context, to sdk.AccAddress) bool {
	if app.IBCKeeper == nil {
		return false
	}
	if app.escrowLookupOn(ctx) {
		if channelID, ok := app.InflowCapKeeper.EscrowChannel(ctx, to); ok {
			// The entry is only a pointer: the channel itself decides.
			_, found := app.IBCKeeper.ChannelKeeper.GetChannel(ctx, transfertypes.PortID, channelID)
			return found && to.Equals(transfertypes.GetEscrowAddress(transfertypes.PortID, channelID))
		}
		// No entry means no such channel once the older channels are
		// in the index. They are from BeginBlock of the first block the
		// lookup is on, so every transaction of a block finds them
		// there; a context of that height made before its BeginBlock
		// (a proposal being prepared or checked) doesn't, and gets the
		// scan's answer.
		if app.InflowCapKeeper.EscrowChannelsIndexed(ctx) {
			return false
		}
	}
	// Below the height: every transfer channel, as since RecipientGuardHeight.
	for _, ch := range app.IBCKeeper.ChannelKeeper.GetAllChannelsWithPortPrefix(ctx, transfertypes.PortID) {
		if ch.PortId == transfertypes.PortID && to.Equals(transfertypes.GetEscrowAddress(ch.PortId, ch.ChannelId)) {
			return true
		}
	}
	return false
}

// EscrowBackfillPerBlock is how many older channels a block writes into
// the index. Opening a channel costs a few uaeth and the height is
// public before it comes, so the number of channels in state at the
// height is whatever anyone chose to make it; BeginBlock runs unmetered
// on every node at once, so its work has to have a bound of its own.
// Measured (TestAudit3_IBC1_BackfillCost, goleveldb on disk): written
// in one block, 100,000 channels took 2.2 s and a million 30 s and
// 1.7 GB more heap; at 2,000 a block the slowest block took 0.25 s with
// 100,000 channels and 2.3 s with a million (500 blocks).
const EscrowBackfillPerBlock = 2000

// escrowBackfillPerBlock is what the backfill reads, so tests can move it.
var escrowBackfillPerBlock = EscrowBackfillPerBlock

// indexTransferEscrows writes the entries of the transfer channels that
// were in state before the lookup's first block: from that block's
// BeginBlock on, at most EscrowBackfillPerBlock of them a block, in the
// order of their keys in IBC's store, until none is left; then it sets
// the marker and from the next block reads one key. A cursor (the last
// channel written) carries the walk from one block to the next.
//
// Until the marker is set the guard answers a miss by the scan, as below
// the height, so the answer is right at every block of the walk. A
// channel created during the walk is written as it is created
// (escrowIndexModule), on either side of the cursor, and channels are
// never deleted: when the walk reaches the end, every transfer channel
// has its entry.
func (app *App) indexTransferEscrows(ctx sdk.Context) {
	if !app.escrowLookupOn(ctx) || app.InflowCapKeeper.EscrowChannelsIndexed(ctx) {
		return
	}
	// Channel ends on the transfer port, and on no port whose name
	// merely starts with "transfer": the prefix ends in "/channels/".
	prefix := host.ChannelKey(transfertypes.PortID, "")
	start := prefix
	if last := app.InflowCapKeeper.EscrowBackfillCursor(ctx); last != "" {
		start = append(host.ChannelKey(transfertypes.PortID, last), 0)
	}
	it := ctx.KVStore(app.keys[ibcexported.StoreKey]).Iterator(start, storetypes.PrefixEndBytes(prefix))
	n, last, more := 0, "", false
	for ; it.Valid(); it.Next() {
		if n == escrowBackfillPerBlock {
			more = true
			break
		}
		last = string(it.Key()[len(prefix):])
		app.InflowCapKeeper.SetEscrowChannel(ctx, last)
		n++
	}
	it.Close()
	if more {
		app.InflowCapKeeper.SetEscrowBackfillCursor(ctx, last)
		app.Logger().Info("indexing transfer channels by escrow address", "channels", n, "up_to", last, "height", ctx.BlockHeight())
		return
	}
	app.InflowCapKeeper.SetEscrowBackfillCursor(ctx, "")
	app.InflowCapKeeper.SetEscrowChannelsIndexed(ctx)
	app.Logger().Info("indexed transfer channels by escrow address", "channels", n, "height", ctx.BlockHeight())
}

// escrowIndexModule wraps the transfer route's IBC callbacks, outermost,
// and writes a new transfer channel's escrow into the index. ibc-go
// creates a channel in two places only, MsgChannelOpenInit and
// MsgChannelOpenTry, and in both it calls the route's callback and then,
// if that returned no error, writes the channel, with nothing in between
// that can fail: so an entry is written in exactly the transactions that
// write a channel, and reverted with them.
//
// It embeds porttypes.IBCModule only, so it adds no optional interface
// (channel upgrades stay unimplemented on the transfer route).
type escrowIndexModule struct {
	porttypes.IBCModule
	app *App
}

func (m escrowIndexModule) OnChanOpenInit(ctx sdk.Context, order channeltypes.Order, connectionHops []string, portID, channelID string,
	channelCap *capabilitytypes.Capability, counterparty channeltypes.Counterparty, version string,
) (string, error) {
	v, err := m.IBCModule.OnChanOpenInit(ctx, order, connectionHops, portID, channelID, channelCap, counterparty, version)
	if err == nil {
		m.index(ctx, portID, channelID)
	}
	return v, err
}

func (m escrowIndexModule) OnChanOpenTry(ctx sdk.Context, order channeltypes.Order, connectionHops []string, portID, channelID string,
	channelCap *capabilitytypes.Capability, counterparty channeltypes.Counterparty, counterpartyVersion string,
) (string, error) {
	v, err := m.IBCModule.OnChanOpenTry(ctx, order, connectionHops, portID, channelID, channelCap, counterparty, counterpartyVersion)
	if err == nil {
		m.index(ctx, portID, channelID)
	}
	return v, err
}

func (m escrowIndexModule) index(ctx sdk.Context, portID, channelID string) {
	if portID == transfertypes.PortID && m.app.escrowLookupOn(ctx) {
		m.app.InflowCapKeeper.SetEscrowChannel(ctx, channelID)
	}
}

// The index is exactly the transfer channels: every channel on the
// transfer port has its entry, and every entry names one. Checked from
// the block the older channels were written in.
func invEscrowIndex(app *App, ctx sdk.Context) string {
	if !app.escrowLookupOn(ctx) {
		return ""
	}
	// While the older channels are still being written an entry may be
	// missing, but none may be wrong; once the marker is set, none may
	// be missing either, and the walk's cursor is gone.
	complete := app.InflowCapKeeper.EscrowChannelsIndexed(ctx)
	var bad []string
	if cursor := app.InflowCapKeeper.EscrowBackfillCursor(ctx); complete && cursor != "" {
		bad = append(bad, fmt.Sprintf("the index is marked complete with its cursor still at %q", cursor))
	}
	channels := map[string]bool{}
	app.IBCKeeper.ChannelKeeper.IterateChannels(ctx, func(ch channeltypes.IdentifiedChannel) bool {
		if ch.PortId != transfertypes.PortID {
			return false
		}
		channels[ch.ChannelId] = true
		if !complete {
			return false
		}
		escrow := transfertypes.GetEscrowAddress(ch.PortId, ch.ChannelId)
		if id, ok := app.InflowCapKeeper.EscrowChannel(ctx, escrow); !ok || id != ch.ChannelId {
			bad = append(bad, fmt.Sprintf("%s has no entry (found %q)", ch.ChannelId, id))
		}
		return false
	})
	app.InflowCapKeeper.IterateEscrowChannels(ctx, func(escrow sdk.AccAddress, channelID string) bool {
		if !channels[channelID] || !escrow.Equals(transfertypes.GetEscrowAddress(transfertypes.PortID, channelID)) {
			bad = append(bad, fmt.Sprintf("entry %X names %q, not a transfer channel with that escrow", []byte(escrow), channelID))
		}
		return false
	})
	sort.Strings(bad)
	return strings.Join(bad, "; ")
}
