package app

import (
	"math"
	"math/rand"
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	ibctransfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	ibctesting "github.com/cosmos/ibc-go/v8/testing"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/treasury"
)

// Audit pass 3, IBC-1 (app/escrow_lookup.go). The tests below run on
// aether-1's own chain ID, with the recipient guard on from block 1 and
// the escrow lookup's height moved to where each test needs it.

// ibc1Mainnet is ibc1Path on aether-1 with the guard on from block 1 and
// the escrow lookup from lookupHeight.
func ibc1Mainnet(t *testing.T, lookupHeight int64) (*ibctesting.Path, *ibctesting.TestChain, *ibctesting.TestChain) {
	t.Helper()
	origGuard, origLookup := recipientGuardHeight, escrowLookupHeight
	t.Cleanup(func() { recipientGuardHeight, escrowLookupHeight = origGuard, origLookup })
	recipientGuardHeight, escrowLookupHeight = 1, lookupHeight
	return ibc1Path(t, gates.MainnetChainID)
}

// ibc1ScanCheckRecipient is checkRecipient as it was before the fix,
// word for word: what the chain must go on doing below the height.
func ibc1ScanCheckRecipient(app *App, ctx sdk.Context, to sdk.AccAddress) error {
	if !recipientGuardOn(ctx) || len(to) != 20 {
		return nil
	}
	if acc := app.AccountKeeper.GetAccount(ctx, to); acc != nil {
		if _, ok := acc.(sdk.ModuleAccountI); ok {
			return nil
		}
	}
	for _, a := range KeylessServiceAddresses() {
		if to.Equals(a) {
			return nil
		}
	}
	if app.IBCKeeper != nil {
		for _, ch := range app.IBCKeeper.ChannelKeeper.GetAllChannelsWithPortPrefix(ctx, ibctransfertypes.PortID) {
			if ch.PortId == ibctransfertypes.PortID && to.Equals(ibctransfertypes.GetEscrowAddress(ch.PortId, ch.ChannelId)) {
				return nil
			}
		}
	}
	return ErrUnsignableRecipient.Wrapf("%s is a 20-byte address, the kind a secp256k1 key makes: Aether accepts only ML-DSA-44 keys, whose addresses are 32 bytes, so nothing sent there could ever move", to)
}

// ibc1Gas runs check on a branch of ctx with its own gas meter and
// returns the gas it used and whether it allowed to.
func ibc1Gas(ctx sdk.Context, check func(sdk.Context, sdk.AccAddress) error, to sdk.AccAddress) (gas uint64, allowed bool) {
	branch, _ := ctx.CacheContext()
	branch = branch.WithGasMeter(storetypes.NewGasMeter(math.MaxUint64 / 2))
	err := check(branch, to)
	return branch.GasMeter().GasConsumed(), err == nil
}

// ibc1SendGas is the gas of a bank send of 1 uaeth to to, through the
// real bank keeper and its send restriction, on a branch of ctx.
func ibc1SendGas(app *App, ctx sdk.Context, from, to sdk.AccAddress) (gas uint64, err error) {
	branch, _ := ctx.CacheContext()
	branch = branch.WithGasMeter(storetypes.NewGasMeter(math.MaxUint64 / 2))
	err = app.BankKeeper.SendCoins(branch, from, to, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)))
	return branch.GasMeter().GasConsumed(), err
}

func ibc1Escrow(channelID string) sdk.AccAddress {
	return ibctransfertypes.GetEscrowAddress(ibctransfertypes.PortID, channelID)
}

// ibc1IndexEntries is every entry of the escrow index in ctx's state.
func ibc1IndexEntries(app *App, ctx sdk.Context) map[string]string {
	out := map[string]string{}
	app.InflowCapKeeper.IterateEscrowChannels(ctx, func(escrow sdk.AccAddress, channelID string) bool {
		out[escrow.String()] = channelID
		return false
	})
	return out
}

// (1) On aether-1 from the height, what the guard costs doesn't depend on
// how many channels strangers opened: not for a real transfer, not for a
// bank send to an escrow, to a 20-byte address it refuses, or the check
// alone.
func TestAudit3_IBC1_GasDoesNotGrowAfterHeight(t *testing.T) {
	path, a, b := ibc1Mainnet(t, 1)
	appA := a.App.(*App)
	from := a.SenderAccount.GetAddress()
	escrow, stranger := ibc1Escrow(path.EndpointA.ChannelID), sdk.AccAddress("a_20_byte_address___")
	require.Len(t, stranger, 20)

	ibc1TransferGas(t, path, a, b) // creates the escrow's account
	type cost struct {
		transfer                               int64
		sendEscrow, checkEscrow, checkStranger uint64
		sendStrangerErr                        error
		sendStranger                           uint64
		escrowAllowed, strangerAllowed         bool
	}
	measure := func() (c cost) {
		c.transfer = ibc1TransferGas(t, path, a, b)
		ctx := a.GetContext()
		var err error
		c.sendEscrow, err = ibc1SendGas(appA, ctx, from, escrow)
		require.NoError(t, err)
		c.sendStranger, c.sendStrangerErr = ibc1SendGas(appA, ctx, from, stranger)
		c.checkEscrow, c.escrowAllowed = ibc1Gas(ctx, appA.checkRecipient, escrow)
		c.checkStranger, c.strangerAllowed = ibc1Gas(ctx, appA.checkRecipient, stranger)
		return c
	}
	none := measure()
	require.True(t, none.escrowAllowed)
	require.False(t, none.strangerAllowed)
	require.ErrorIs(t, none.sendStrangerErr, ErrUnsignableRecipient)

	openGas := ibc1OpenStrangers(t, a, path.EndpointA.ConnectionID, 200)
	many := measure()
	t.Logf("opening 50 channels: %d gas", openGas)
	t.Logf("0 strangers' channels: %+v", none)
	t.Logf("200 strangers' channels: %+v", many)

	require.Equal(t, none.checkEscrow, many.checkEscrow, "the check for an escrow costs the same")
	require.Equal(t, none.checkStranger, many.checkStranger, "the check for a refused address costs the same")
	require.Equal(t, none.sendEscrow, many.sendEscrow, "a bank send to an escrow costs the same")
	require.Equal(t, none.sendStranger, many.sendStranger, "a refused bank send costs the same")
	require.ErrorIs(t, many.sendStrangerErr, ErrUnsignableRecipient)
	require.True(t, many.escrowAllowed)
	require.False(t, many.strangerAllowed)
	// Two signed transfers differ by up to about 1,800 gas with no
	// channel opened between them (their bytes differ), so the bound is
	// the one TestAudit3_IBC1_TransferGasFlat uses; the scan would add
	// about 47,800 for 200 channels.
	require.InDelta(t, none.transfer, many.transfer, 5000, "a real transfer costs the same")
	require.Less(t, many.checkEscrow, uint64(6000), "three reads: the account, the entry, the channel")
	require.NoError(t, appA.CheckInvariants(a.GetContext()))
}

// (2) On aether-1 below the height nothing changes: the guard reads every
// transfer channel, costs exactly what the code before the fix costs,
// answers the same, and nothing is written to the index. On the retired
// testnet's and an unnamed chain's IDs the lookup is never on.
func TestAudit3_IBC1_BelowHeightScansAsBefore(t *testing.T) {
	path, a, b := ibc1Mainnet(t, math.MaxInt64)
	appA := a.App.(*App)
	require.EqualValues(t, gates.ConsensusHardeningHeight, EscrowLookupHeight, "the release's height")
	from := a.SenderAccount.GetAddress()
	ibc1TransferGas(t, path, a, b)

	targets := map[string]sdk.AccAddress{
		"the channel's escrow":     ibc1Escrow(path.EndpointA.ChannelID),
		"a 20-byte address":        sdk.AccAddress("a_20_byte_address___"),
		"a channel that isn't one": ibc1Escrow("channel-99999"),
		"the treasury":             appA.AccountKeeper.GetModuleAddress(treasury.ModuleName),
		"the job board":            jobBoardAddress(),
		"an ML-DSA-44 account":     from,
	}
	type reading struct {
		gas     uint64
		allowed bool
	}
	read := func() map[string]reading {
		ctx := a.GetContext()
		require.False(t, appA.escrowLookupOn(ctx))
		out := map[string]reading{}
		for name, to := range targets {
			gas, ok := ibc1Gas(ctx, appA.checkRecipient, to)
			wantGas, wantOK := ibc1Gas(ctx, func(c sdk.Context, to sdk.AccAddress) error { return ibc1ScanCheckRecipient(appA, c, to) }, to)
			require.Equal(t, wantGas, gas, "%s: the gas of the code before the fix", name)
			require.Equal(t, wantOK, ok, "%s: the answer of the code before the fix", name)
			out[name] = reading{gas, ok}
		}
		return out
	}
	none := read()
	transferNone := ibc1TransferGas(t, path, a, b)
	openGas := ibc1OpenStrangers(t, a, path.EndpointA.ConnectionID, 200)
	many := read()
	transferMany := ibc1TransferGas(t, path, a, b)
	t.Logf("check gas with 0 strangers' channels: %+v", none)
	t.Logf("check gas with 200: %+v", many)
	t.Logf("a transfer: %d gas, then %d; opening 50 channels: %d gas", transferNone, transferMany, openGas)

	// The old cost, growing with strangers' channels, for the escrow and
	// for an address the scan ends up refusing.
	require.Greater(t, many["the channel's escrow"].gas, none["the channel's escrow"].gas)
	require.Greater(t, many["a 20-byte address"].gas, none["a 20-byte address"].gas+200*200)
	require.Greater(t, transferMany, transferNone+200*200)
	// Module accounts, keyless service addresses and 32-byte accounts
	// never reached the scan.
	for _, name := range []string{"the treasury", "the job board", "an ML-DSA-44 account"} {
		require.Equal(t, none[name], many[name], name)
	}

	// Nothing of the index is in state.
	ctx := a.GetContext()
	require.Empty(t, ibc1IndexEntries(appA, ctx))
	require.False(t, appA.InflowCapKeeper.EscrowChannelsIndexed(ctx))

	// Never on the retired testnet or an unnamed chain, whatever the
	// height; on from block 1 on a rehearsal chain.
	defer func(orig int64) { escrowLookupHeight = orig }(escrowLookupHeight)
	escrowLookupHeight = 5
	require.False(t, appA.escrowLookupOn(ctx.WithBlockHeight(4)))
	require.True(t, appA.escrowLookupOn(ctx.WithBlockHeight(5)))
	require.False(t, appA.escrowLookupOn(ctx.WithChainID(gates.TestnetChainID).WithBlockHeight(1<<40)))
	require.False(t, appA.escrowLookupOn(ctx.WithChainID("").WithBlockHeight(1<<40)))
	require.True(t, appA.escrowLookupOn(ctx.WithChainID(gates.RehearsalPrefix+"x").WithBlockHeight(1)))
}

// ibc1Addresses is every kind of address the guard tells apart, with
// whether it is allowed, on chain a whose state has: the path's OPEN
// channel, a stranger's INIT channel, a CLOSED channel, a channel whose
// ID has the largest sequence there is, and channels of the same IDs'
// shape on two other ports ("transferx", which the scan's prefix read
// also returns, and an interchain-accounts controller port).
type ibc1Address struct {
	name    string
	addr    sdk.AccAddress
	allowed bool
}

const (
	ibc1HugeChannel   = "channel-18446744073709551615"
	ibc1ClosedChannel = "channel-4000000"
	ibc1OtherPortA    = "transferx"
	ibc1OtherPortB    = "icacontroller-aether1owner"
	ibc1OtherChannelA = "channel-5000001"
	ibc1OtherChannelB = "channel-5000002"
)

// ibc1WriteOddChannels writes, straight into state, the channels no
// message of this test could: closed, with a huge sequence, and on other
// ports. Below the height that is all a channel is; the backfill at the
// height must find the transfer port's ones.
func ibc1WriteOddChannels(appA *App, ctx sdk.Context, connectionID string) {
	ch := func(state channeltypes.State, port string) channeltypes.Channel {
		return channeltypes.NewChannel(state, channeltypes.UNORDERED, channeltypes.NewCounterparty(port, ""), []string{connectionID}, ibctransfertypes.Version)
	}
	k := appA.IBCKeeper.ChannelKeeper
	k.SetChannel(ctx, ibctransfertypes.PortID, ibc1HugeChannel, ch(channeltypes.OPEN, ibctransfertypes.PortID))
	k.SetChannel(ctx, ibctransfertypes.PortID, ibc1ClosedChannel, ch(channeltypes.CLOSED, ibctransfertypes.PortID))
	k.SetChannel(ctx, ibc1OtherPortA, ibc1OtherChannelA, ch(channeltypes.OPEN, ibc1OtherPortA))
	k.SetChannel(ctx, ibc1OtherPortB, ibc1OtherChannelB, ch(channeltypes.OPEN, ibc1OtherPortB))
}

func ibc1AddressSet(appA *App, a *ibctesting.TestChain, openChannel, initChannel string) []ibc1Address {
	mldsa := sdk.AccAddress(address.Hash("test", []byte("an ML-DSA-44 key")))
	out := []ibc1Address{
		{"escrow of the OPEN transfer channel", ibc1Escrow(openChannel), true},
		{"escrow of a stranger's INIT transfer channel", ibc1Escrow(initChannel), true},
		{"escrow of a CLOSED transfer channel", ibc1Escrow(ibc1ClosedChannel), true},
		{"escrow of the transfer channel with the largest sequence", ibc1Escrow(ibc1HugeChannel), true},
		{"escrow of a transfer channel that doesn't exist", ibc1Escrow("channel-99999"), false},
		{"transfer escrow of a channel ID that exists only on port transferx", ibc1Escrow(ibc1OtherChannelA), false},
		{"port transferx's own escrow address", ibctransfertypes.GetEscrowAddress(ibc1OtherPortA, ibc1OtherChannelA), false},
		{"transfer escrow of a channel ID that exists only on an ICA port", ibc1Escrow(ibc1OtherChannelB), false},
		{"the ICA port's own escrow address", ibctransfertypes.GetEscrowAddress(ibc1OtherPortB, ibc1OtherChannelB), false},
		{"a 20-byte address", sdk.AccAddress("a_20_byte_address___"), false},
		{"a secp256k1 wallet's address", secpAddress(), false},
		{"an ML-DSA-44 account", mldsa, true},
		{"the sender", a.SenderAccount.GetAddress(), true},
	}
	for _, name := range []string{authtypes.FeeCollectorName, treasury.ModuleName, ibctransfertypes.ModuleName, "pow", "governance", "escrow"} {
		out = append(out, ibc1Address{"module account " + name, appA.AccountKeeper.GetModuleAddress(name), true})
	}
	for _, name := range keylessServiceNames {
		out = append(out, ibc1Address{"keyless " + name, sdk.AccAddress(address.Module(name)), true})
	}
	return out
}

// (3) and (4) Crossing the height on aether-1 in one run. Channels that
// existed before the height (opened by messages, and odd ones written
// into state) are recognised after it through the backfill; a channel
// opened after it is recognised at once; which addresses the guard
// allows is the same on both sides, and the same as the code before the
// fix says on both sides; only the cost changes.
func TestAudit3_IBC1_CrossingTheHeight(t *testing.T) {
	path, a, b := ibc1Mainnet(t, math.MaxInt64)
	appA := a.App.(*App)
	from := a.SenderAccount.GetAddress()
	one := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))

	// Before the height: the path's channel is OPEN; a stranger leaves one in INIT.
	res, err := a.SendMsgs(ibc1OpenInit(a, path.EndpointA.ConnectionID))
	require.NoError(t, err)
	initChannel, err := ibctesting.ParseChannelIDFromEvents(res.Events)
	require.NoError(t, err)
	ibc1OpenStrangers(t, a, path.EndpointA.ConnectionID, 60)
	ibc1WriteOddChannels(appA, a.GetContext(), path.EndpointA.ConnectionID)
	a.Coordinator.CommitBlock(a)
	ibc1TransferGas(t, path, a, b)

	set := ibc1AddressSet(appA, a, path.EndpointA.ChannelID, initChannel)
	check := func(side string) (gas map[string]uint64) {
		ctx := a.GetContext()
		gas = map[string]uint64{}
		for _, c := range set {
			g, ok := ibc1Gas(ctx, appA.checkRecipient, c.addr)
			require.Equal(t, c.allowed, ok, "%s the height: %s", side, c.name)
			_, scanOK := ibc1Gas(ctx, func(cc sdk.Context, to sdk.AccAddress) error { return ibc1ScanCheckRecipient(appA, cc, to) }, c.addr)
			require.Equal(t, scanOK, ok, "%s the height: %s: as the scan answers", side, c.name)
			// And through the bank keeper itself.
			_, err := ibc1SendGas(appA, ctx, from, c.addr)
			if c.allowed {
				require.NoError(t, err, "%s the height: %s", side, c.name)
			} else {
				require.ErrorIs(t, err, ErrUnsignableRecipient, "%s the height: %s", side, c.name)
			}
			gas[c.name] = g
		}
		return gas
	}

	below := check("below")
	ctx := a.GetContext()
	require.False(t, appA.escrowLookupOn(ctx))
	require.Empty(t, ibc1IndexEntries(appA, ctx), "nothing written below the height")
	transferBelow := ibc1TransferGas(t, path, a, b)

	// The height: three blocks from here.
	h := a.CurrentHeader.Height + 3
	escrowLookupHeight = h
	for a.CurrentHeader.Height < h {
		ctx = a.GetContext()
		require.False(t, appA.escrowLookupOn(ctx), "height %d", ctx.BlockHeight())
		require.Empty(t, ibc1IndexEntries(appA, ctx))
		a.Coordinator.CommitBlock(a)
	}
	// A context of block h made before the block has begun (as a
	// proposal for it is prepared and checked): the lookup is on, the
	// older channels aren't in the index yet, and the answers are the
	// scan's.
	ctx = a.GetContext()
	require.EqualValues(t, h, ctx.BlockHeight())
	require.True(t, appA.escrowLookupOn(ctx))
	require.False(t, appA.InflowCapKeeper.EscrowChannelsIndexed(ctx))
	check("in a context of the height's block made before it began, at")
	// Block h's BeginBlock runs with its first transaction or its commit.
	transferAt := ibc1TransferGas(t, path, a, b)
	ctx = a.GetContext()
	require.Greater(t, ctx.BlockHeight(), h)
	require.True(t, appA.escrowLookupOn(ctx))
	require.True(t, appA.InflowCapKeeper.EscrowChannelsIndexed(ctx))
	entries := ibc1IndexEntries(appA, ctx)
	require.Len(t, entries, 1+1+60+2, "every transfer channel that existed before the height, and no other port's")
	require.Equal(t, path.EndpointA.ChannelID, entries[ibc1Escrow(path.EndpointA.ChannelID).String()])
	require.Equal(t, initChannel, entries[ibc1Escrow(initChannel).String()])
	require.Equal(t, ibc1HugeChannel, entries[ibc1Escrow(ibc1HugeChannel).String()])
	require.Equal(t, ibc1ClosedChannel, entries[ibc1Escrow(ibc1ClosedChannel).String()])
	require.NoError(t, appA.CheckInvariants(ctx))

	after := check("after")
	t.Logf("a transfer: %d gas below the height, %d in the height's block", transferBelow, transferAt)
	for _, c := range set {
		t.Logf("%-70s allowed=%-5v check gas %6d below, %6d after", c.name, c.allowed, below[c.name], after[c.name])
	}
	require.Less(t, transferAt, transferBelow-60*200, "the transfer no longer pays for 60 strangers' channels")
	require.Less(t, after["a 20-byte address"], below["a 20-byte address"]-60*200)

	// After the height: a new channel is recognised in the transaction that opens it.
	newChannel := channeltypes.FormatChannelIdentifier(appA.IBCKeeper.ChannelKeeper.GetNextChannelSequence(a.GetContext()))
	_, err = ibc1SendGas(appA, a.GetContext(), from, ibc1Escrow(newChannel))
	require.ErrorIs(t, err, ErrUnsignableRecipient, "not before it exists")
	res, err = a.SendMsgs(ibc1OpenInit(a, path.EndpointA.ConnectionID),
		banktypes.NewMsgSend(from, ibc1Escrow(newChannel), one))
	require.NoError(t, err, "opened and credited in one transaction")
	got, err := ibctesting.ParseChannelIDFromEvents(res.Events)
	require.NoError(t, err)
	require.Equal(t, newChannel, got)
	ctx = a.GetContext()
	require.Equal(t, newChannel, ibc1IndexEntries(appA, ctx)[ibc1Escrow(newChannel).String()])
	require.NoError(t, appA.checkRecipient(ctx, ibc1Escrow(newChannel)))

	// A whole new path opened after the height (INIT on one side, TRY
	// were it the other) carries a transfer out and back.
	path2 := ibctesting.NewTransferPath(a, b)
	path2.EndpointA.ClientID, path2.EndpointA.ConnectionID = path.EndpointA.ClientID, path.EndpointA.ConnectionID
	path2.EndpointB.ClientID, path2.EndpointB.ConnectionID = path.EndpointB.ClientID, path.EndpointB.ConnectionID
	a.Coordinator.CreateChannels(path2)
	ibc1TransferGas(t, path2, a, b)
	ctx = a.GetContext()
	require.Equal(t, path2.EndpointA.ChannelID, ibc1IndexEntries(appA, ctx)[ibc1Escrow(path2.EndpointA.ChannelID).String()])
	require.EqualValues(t, 1, appA.BankKeeper.GetBalance(ctx, ibc1Escrow(path2.EndpointA.ChannelID), "uaeth").Amount.Int64())
	require.NoError(t, appA.CheckInvariants(ctx))
	check("after")
}

// (4, the other handshake side) A channel this chain opens with
// MsgChannelOpenTry, after the height, is indexed too.
func TestAudit3_IBC1_ChannelOpenTryIsIndexed(t *testing.T) {
	path, a, b := ibc1Mainnet(t, 1)
	appA := a.App.(*App)
	// The other chain starts the handshake, so aether-1 answers with TRY.
	path2 := ibctesting.NewTransferPath(a, b)
	path2.EndpointA.ClientID, path2.EndpointA.ConnectionID = path.EndpointA.ClientID, path.EndpointA.ConnectionID
	path2.EndpointB.ClientID, path2.EndpointB.ConnectionID = path.EndpointB.ClientID, path.EndpointB.ConnectionID
	require.NoError(t, path2.EndpointB.ChanOpenInit())
	require.NoError(t, path2.EndpointA.ChanOpenTry())
	ctx := a.GetContext()
	ch, found := appA.IBCKeeper.ChannelKeeper.GetChannel(ctx, ibctransfertypes.PortID, path2.EndpointA.ChannelID)
	require.True(t, found)
	require.Equal(t, channeltypes.TRYOPEN, ch.State)
	require.Equal(t, path2.EndpointA.ChannelID, ibc1IndexEntries(appA, ctx)[ibc1Escrow(path2.EndpointA.ChannelID).String()])
	require.NoError(t, appA.checkRecipient(ctx, ibc1Escrow(path2.EndpointA.ChannelID)), "a channel in TRYOPEN, as the scan allowed")
	require.NoError(t, ibc1ScanCheckRecipient(appA, ctx, ibc1Escrow(path2.EndpointA.ChannelID)))
	require.NoError(t, appA.CheckInvariants(ctx))
}

// (5) The lookup keeps nothing in memory, so there is no warm or cold:
// the same check costs the same gas asked twice, asked of a second app
// opened on the same database (a restarted node), and its state after
// the height's block is the same on a node that restarted just before
// that block and one that didn't.
func TestAudit3_IBC1_SameGasAfterRestart(t *testing.T) {
	origGuard, origLookup := recipientGuardHeight, escrowLookupHeight
	t.Cleanup(func() { recipientGuardHeight, escrowLookupHeight = origGuard, origLookup })
	const h = 4
	recipientGuardHeight, escrowLookupHeight = 1, h
	chainID := gates.MainnetChainID

	// Two nodes run the same blocks; one restarts before the height's block.
	run := func(restartBeforeHeight bool) (*App, dbm.DB) {
		db := dbm.NewMemDB()
		node := newChainApp(t, db, chainID)
		genesisOn(t, node, chainID)
		finalizeAndCommit(t, node, 1)
		// Block 2: strangers' channels and the odd ones, below the height.
		require.NoError(t, finalizeBlock(node, 2))
		ctx := node.NewUncachedContext(false, cmtproto.Header{ChainID: chainID, Height: 2, Time: testGenesisTime.Add(2 * time.Minute)})
		for i := 0; i < 150; i++ {
			node.IBCKeeper.ChannelKeeper.SetChannel(ctx, ibctransfertypes.PortID, channeltypes.FormatChannelIdentifier(uint64(i)),
				channeltypes.NewChannel(channeltypes.INIT, channeltypes.UNORDERED, channeltypes.NewCounterparty(ibctransfertypes.PortID, ""), []string{"connection-0"}, ibctransfertypes.Version))
		}
		ibc1WriteOddChannels(node, ctx, "connection-0")
		_, err := node.Commit()
		require.NoError(t, err)
		finalizeAndCommit(t, node, 3)
		if restartBeforeHeight {
			node = newChainApp(t, db, chainID)
		}
		finalizeAndCommit(t, node, h)
		finalizeAndCommit(t, node, h+1)
		return node, db
	}
	steady, db := run(false)
	restarted, _ := run(true)
	require.Equal(t, steady.LastCommitID().Hash, restarted.LastCommitID().Hash, "the same state, restart or not")

	at := func(node *App) sdk.Context {
		return node.NewUncachedContext(false, cmtproto.Header{ChainID: chainID, Height: h + 2, Time: testGenesisTime.Add(10 * time.Minute)})
	}
	require.Len(t, ibc1IndexEntries(steady, at(steady)), 152)
	require.NoError(t, steady.CheckInvariants(at(steady)))

	cold := newChainApp(t, db, chainID) // a node just started: nothing read yet
	targets := []sdk.AccAddress{
		ibc1Escrow("channel-0"), ibc1Escrow("channel-149"), ibc1Escrow(ibc1HugeChannel), ibc1Escrow(ibc1ClosedChannel),
		ibc1Escrow("channel-150"), ibc1Escrow(ibc1OtherChannelA), sdk.AccAddress("a_20_byte_address___"),
		steady.AccountKeeper.GetModuleAddress(treasury.ModuleName), jobBoardAddress(),
	}
	for _, to := range targets {
		coldGas, coldOK := ibc1Gas(at(cold), cold.checkRecipient, to) // the cold node's first read of anything
		warm1, ok1 := ibc1Gas(at(steady), steady.checkRecipient, to)
		warm2, ok2 := ibc1Gas(at(steady), steady.checkRecipient, to)
		again, okAgain := ibc1Gas(at(cold), cold.checkRecipient, to)
		otherGas, otherOK := ibc1Gas(at(restarted), restarted.checkRecipient, to)
		require.Equal(t, []uint64{coldGas, coldGas, coldGas, coldGas}, []uint64{warm1, warm2, again, otherGas}, "%X: the same gas on every node, every time", []byte(to))
		require.Equal(t, []bool{coldOK, coldOK, coldOK, coldOK}, []bool{ok1, ok2, okAgain, otherOK}, "%X", []byte(to))
		_, scanOK := ibc1Gas(at(cold), func(c sdk.Context, to sdk.AccAddress) error { return ibc1ScanCheckRecipient(cold, c, to) }, to)
		require.Equal(t, scanOK, coldOK, "%X: as the scan answers", []byte(to))
	}
}

// (6) A channel open that doesn't stay leaves no entry: one in a
// transaction that fails later, one whose callback refuses it, and one
// that is only simulated. The index after each is exactly what it was.
func TestAudit3_IBC1_RevertedOpenLeavesNothing(t *testing.T) {
	path, a, _ := ibc1Mainnet(t, 1)
	appA := a.App.(*App)
	from := a.SenderAccount.GetAddress()
	before := ibc1IndexEntries(appA, a.GetContext())
	require.Len(t, before, 1)
	nextChannel := func() string {
		return channeltypes.FormatChannelIdentifier(appA.IBCKeeper.ChannelKeeper.GetNextChannelSequence(a.GetContext()))
	}
	unchanged := func(what, channelID string) {
		t.Helper()
		ctx := a.GetContext()
		require.Equal(t, channelID, nextChannel(), "%s: no channel was created", what)
		_, found := appA.IBCKeeper.ChannelKeeper.GetChannel(ctx, ibctransfertypes.PortID, channelID)
		require.False(t, found, what)
		require.Equal(t, before, ibc1IndexEntries(appA, ctx), "%s: the index is what it was", what)
		require.ErrorIs(t, appA.checkRecipient(ctx, ibc1Escrow(channelID)), ErrUnsignableRecipient, what)
		require.NoError(t, appA.CheckInvariants(ctx))
	}

	// The open succeeds, then a later message of the same transaction
	// fails: the escrow of the channel the open made is credited (so the
	// entry was there for the second message), then a send of more than
	// the sender has fails, and everything goes with it.
	would := nextChannel()
	tooMuch := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1<<60))
	res, err := a.SendMsgs(ibc1OpenInit(a, path.EndpointA.ConnectionID),
		banktypes.NewMsgSend(from, ibc1Escrow(would), sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))),
		banktypes.NewMsgSend(from, appA.AccountKeeper.GetModuleAddress(treasury.ModuleName), tooMuch))
	require.Error(t, err)
	require.Contains(t, res.Log, "insufficient funds", "the third message, not the send to the new escrow, failed")
	unchanged("a transaction that failed after the open", would)
	require.True(t, appA.BankKeeper.GetAllBalances(a.GetContext(), ibc1Escrow(would)).IsZero())

	// The transfer module's callback refuses an ordered channel.
	ordered := ibc1OpenInit(a, path.EndpointA.ConnectionID)
	ordered.Channel.Ordering = channeltypes.ORDERED
	_, err = a.SendMsgs(ordered)
	require.Error(t, err)
	unchanged("an open the callback refused", would)

	// A simulation of a good open, as a wallet estimating gas runs it.
	tx, err := simtestutil.GenSignedMockTx(rand.New(rand.NewSource(1)), a.TxConfig,
		[]sdk.Msg{ibc1OpenInit(a, path.EndpointA.ConnectionID), banktypes.NewMsgSend(from, ibc1Escrow(would), sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)))},
		sdk.Coins{sdk.NewInt64Coin("uaeth", 0)}, simtestutil.DefaultGenTxGas, a.ChainID,
		[]uint64{a.SenderAccount.GetAccountNumber()}, []uint64{a.SenderAccount.GetSequence()}, a.SenderPrivKey)
	require.NoError(t, err)
	txBytes, err := a.TxConfig.TxEncoder()(tx)
	require.NoError(t, err)
	_, simRes, err := appA.Simulate(txBytes)
	require.NoError(t, err, "the simulation itself succeeds, entry and all")
	require.NotNil(t, simRes)
	unchanged("a simulated open", would)
	a.Coordinator.CommitBlock(a)
	unchanged("a simulated open, a block later", would)

	// And the same open, for real, stays.
	_, err = a.SendMsgs(ibc1OpenInit(a, path.EndpointA.ConnectionID))
	require.NoError(t, err)
	ctx := a.GetContext()
	require.Equal(t, would, ibc1IndexEntries(appA, ctx)[ibc1Escrow(would).String()])
	require.Len(t, ibc1IndexEntries(appA, ctx), 2)
	require.NoError(t, appA.checkRecipient(ctx, ibc1Escrow(would)))
	require.NoError(t, appA.CheckInvariants(ctx))
}

// (3) and (4) again, at random: on aether-1, a random run of channel
// opens (good ones, ones in transactions that fail, ones the callback
// refuses) and empty blocks, with the height falling somewhere in the
// middle. After every step the guard answers for every escrow address a
// channel has or could soon have exactly as the scan does, on both sides
// of the height, and from the height the index is exactly the channels.
func TestAudit3_IBC1_LookupAnswersAsTheScan_Random(t *testing.T) {
	for seed := int64(1); seed <= 4; seed++ {
		rng := rand.New(rand.NewSource(seed))
		path, a, _ := ibc1Mainnet(t, math.MaxInt64)
		appA := a.App.(*App)
		from := a.SenderAccount.GetAddress()
		const steps = 40
		crossAt := 5 + rng.Intn(25)
		for step := 0; step < steps; step++ {
			if step == crossAt {
				escrowLookupHeight = a.CurrentHeader.Height + 1
			}
			switch rng.Intn(5) {
			case 0, 1:
				_, err := a.SendMsgs(ibc1OpenInit(a, path.EndpointA.ConnectionID))
				require.NoError(t, err)
			case 2: // opened, then the transaction fails
				_, err := a.SendMsgs(ibc1OpenInit(a, path.EndpointA.ConnectionID),
					banktypes.NewMsgSend(from, from, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1<<60))))
				require.Error(t, err)
			case 3: // refused by the transfer module's callback
				ordered := ibc1OpenInit(a, path.EndpointA.ConnectionID)
				ordered.Channel.Ordering = channeltypes.ORDERED
				_, err := a.SendMsgs(ordered)
				require.Error(t, err)
			case 4:
				a.Coordinator.CommitBlock(a)
			}
			ctx := a.GetContext()
			next := appA.IBCKeeper.ChannelKeeper.GetNextChannelSequence(ctx)
			for n := uint64(0); n < next+3; n++ {
				to := ibc1Escrow(channeltypes.FormatChannelIdentifier(n))
				_, got := ibc1Gas(ctx, appA.checkRecipient, to)
				_, want := ibc1Gas(ctx, func(c sdk.Context, to sdk.AccAddress) error { return ibc1ScanCheckRecipient(appA, c, to) }, to)
				require.Equal(t, want, got, "seed %d step %d (height crossed at step %d): channel-%d", seed, step, crossAt, n)
				require.Equal(t, n < next, got, "seed %d step %d: channel-%d of %d", seed, step, n, next)
			}
			if appA.InflowCapKeeper.EscrowChannelsIndexed(ctx) {
				require.True(t, appA.escrowLookupOn(ctx))
				require.Len(t, ibc1IndexEntries(appA, ctx), int(next), "seed %d step %d", seed, step)
			} else {
				require.Empty(t, ibc1IndexEntries(appA, ctx), "seed %d step %d", seed, step)
			}
			require.NoError(t, appA.CheckInvariants(ctx))
		}
		a.Coordinator.CommitBlock(a)
		require.True(t, appA.InflowCapKeeper.EscrowChannelsIndexed(a.GetContext()), "seed %d: the height was crossed", seed)
	}
}
