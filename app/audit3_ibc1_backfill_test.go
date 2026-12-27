package app

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	dbm "github.com/cosmos/cosmos-db"
	sdk "github.com/cosmos/cosmos-sdk/types"
	ibctransfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	ibctesting "github.com/cosmos/ibc-go/v8/testing"
	"github.com/stretchr/testify/require"
)

// What the backfill costs: from the escrow lookup's first block,
// BeginBlock (where no gas is metered) writes one index entry for every
// transfer channel already in state, EscrowBackfillPerBlock a block
// (indexTransferEscrows). This measures those blocks against an ordinary
// one at the channel counts named in AETHER_BACKFILL_CHANNELS
// (comma-separated; the test is skipped without it, since a million
// channels take minutes to write). AETHER_BACKFILL_PER_BLOCK overrides
// the bound; 0 lifts it, which is the whole backfill in block H:
//
//	AETHER_BACKFILL_CHANNELS=1000,10000,100000 go test ./app -run TestAudit3_IBC1_BackfillCost -v -timeout 2h
//
// The chain is aether-1's ID on a goleveldb database on disk, as a node
// has. The channels are written straight into state (a channel end each,
// in INIT, as a stranger's MsgChannelOpenInit leaves them) and committed
// before the height. Block times are FinalizeBlock and Commit together.
func TestAudit3_IBC1_BackfillCost(t *testing.T) {
	spec := os.Getenv("AETHER_BACKFILL_CHANNELS")
	if spec == "" {
		t.Skip("set AETHER_BACKFILL_CHANNELS, e.g. 1000,10000,100000")
	}
	orig, origPer := ibcTestChainDB, escrowBackfillPerBlock
	t.Cleanup(func() { ibcTestChainDB, escrowBackfillPerBlock = orig, origPer })
	if v := os.Getenv("AETHER_BACKFILL_PER_BLOCK"); v != "" {
		per, err := strconv.Atoi(v)
		require.NoError(t, err)
		if per == 0 {
			per = math.MaxInt
		}
		escrowBackfillPerBlock = per
	}
	ibcTestChainDB = func(t *testing.T) dbm.DB {
		db, err := dbm.NewGoLevelDB("application", t.TempDir(), nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}

	for _, f := range strings.Split(spec, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(f))
		require.NoError(t, err)
		t.Run(fmt.Sprintf("%d", n), func(t *testing.T) {
			path, a, _ := ibc1Mainnet(t, math.MaxInt64)
			appA := a.App.(*App)
			// As a node runs: without the invariant check this package's
			// tests add to every block (it reads every channel itself, and
			// is timed on its own below).
			appA.invariants = invariantCheck{}
			k := appA.IBCKeeper.ChannelKeeper
			end := channeltypes.NewChannel(channeltypes.INIT, channeltypes.UNORDERED,
				channeltypes.NewCounterparty(ibctransfertypes.PortID, ""), []string{path.EndpointA.ConnectionID}, ibctransfertypes.Version)

			// n-1 more transfer channels (the path's own is the first), and
			// a tenth as many again on another port, which the backfill
			// must walk past without indexing.
			seedStart := time.Now()
			for i := 1; i < n; i++ {
				k.SetChannel(a.GetContext(), ibctransfertypes.PortID, fmt.Sprintf("channel-%d", i), end)
				if i%10 == 0 {
					k.SetChannel(a.GetContext(), ibc1OtherPortA, fmt.Sprintf("channel-%d", 1_000_000+i), end)
				}
				if i%5000 == 0 {
					a.Coordinator.CommitBlock(a)
				}
			}
			a.Coordinator.CommitBlock(a)
			seed := time.Since(seedStart)

			// An ordinary block, three times.
			var plain time.Duration
			for range 3 {
				start := time.Now()
				a.NextBlock()
				plain += time.Since(start)
			}
			plain /= 3

			// The work alone, on a branch that is thrown away: its time
			// without the commit, and what it would cost if it were metered.
			// (With the per-block bound lifted: all of it in one go.)
			escrowLookupHeight = a.GetContext().BlockHeight()
			perBlock := escrowBackfillPerBlock
			escrowBackfillPerBlock = math.MaxInt
			branch, _ := a.GetContext().CacheContext()
			branch = branch.WithGasMeter(storetypes.NewGasMeter(math.MaxUint64 / 2))
			start := time.Now()
			appA.indexTransferEscrows(branch)
			alone := time.Since(start)
			gas := branch.GasMeter().GasConsumed()
			escrowLookupHeight = math.MaxInt64
			escrowBackfillPerBlock = perBlock

			// The old rule's cost at this count, for comparison: one check
			// of a 20-byte stranger reads every channel.
			scanGas, _ := ibc1Gas(a.GetContext(), appA.checkRecipient, sdk.AccAddress(make([]byte, 20)))

			// The walk itself, from block H until the marker is set: each
			// block's FinalizeBlock (with its share of the backfill) and
			// Commit, the slowest of them, and the heap's peak over all.
			h := a.GetContext().BlockHeight()
			escrowLookupHeight = h
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			peak := make(chan uint64)
			stop := make(chan struct{})
			go func() {
				var m runtime.MemStats
				var top uint64
				for {
					select {
					case <-stop:
						peak <- top
						return
					default:
						runtime.ReadMemStats(&m)
						top = max(top, m.HeapAlloc)
						time.Sleep(2 * time.Millisecond)
					}
				}
			}()
			var walk, slowest time.Duration
			blocks := 0
			for !appA.InflowCapKeeper.EscrowChannelsIndexed(a.GetContext()) {
				start = time.Now()
				a.NextBlock()
				d := time.Since(start)
				walk += d
				slowest = max(slowest, d)
				blocks++
			}
			close(stop)
			top := <-peak
			runtime.ReadMemStats(&after)

			// The block after, and the index.
			start = time.Now()
			a.NextBlock()
			next := time.Since(start)
			ctx := a.GetContext()
			entries := 0
			appA.InflowCapKeeper.IterateEscrowChannels(ctx, func(sdk.AccAddress, string) bool { entries++; return false })
			require.Equal(t, n, entries, "one entry per transfer channel, none for the other port")
			start = time.Now()
			require.Empty(t, invEscrowIndex(appA, ctx))
			inv := time.Since(start)
			lookupGas, _ := ibc1Gas(ctx, appA.checkRecipient, sdk.AccAddress(make([]byte, 20)))

			mb := func(b uint64) float64 { return float64(b) / (1 << 20) }
			t.Logf("BACKFILL channels=%d per_block=%d height=%d seed=%s ordinary_block=%s one_block_unbounded_alone=%s blocks=%d walk=%s slowest_block=%s block_after=%s "+
				"gas_if_metered_unbounded=%d allocated_MB=%.1f heap_before_MB=%.1f heap_peak_MB=%.1f invariant=%s scan_check_gas=%d lookup_check_gas=%d",
				n, escrowBackfillPerBlock, h, seed.Round(time.Millisecond), plain.Round(10*time.Microsecond), alone.Round(10*time.Microsecond),
				blocks, walk.Round(time.Millisecond), slowest.Round(10*time.Microsecond), next.Round(10*time.Microsecond), gas,
				mb(after.TotalAlloc-before.TotalAlloc), mb(before.HeapAlloc), mb(top), inv.Round(10*time.Microsecond), scanGas, lookupGas)
		})
	}
}

// A backfill that takes several blocks: with more older channels than
// one block writes, the guard goes on answering exactly as the scan at
// every block of the walk, a channel opened in the middle of it is
// indexed at once, transfers work throughout, and the marker is set in
// the block that writes the last channel, not before.
func TestAudit3_IBC1_BackfillOverSeveralBlocks(t *testing.T) {
	orig := escrowBackfillPerBlock
	t.Cleanup(func() { escrowBackfillPerBlock = orig })
	escrowBackfillPerBlock = 7

	path, a, b := ibc1Mainnet(t, math.MaxInt64)
	appA := a.App.(*App)
	from := a.SenderAccount.GetAddress()

	res, err := a.SendMsgs(ibc1OpenInit(a, path.EndpointA.ConnectionID))
	require.NoError(t, err)
	initChannel, err := ibctesting.ParseChannelIDFromEvents(res.Events)
	require.NoError(t, err)
	ibc1OpenStrangers(t, a, path.EndpointA.ConnectionID, 60)
	ibc1WriteOddChannels(appA, a.GetContext(), path.EndpointA.ConnectionID)
	a.Coordinator.CommitBlock(a)
	const older = 1 + 1 + 60 + 2 // the path's, the INIT one, the strangers', the two odd ones on the transfer port

	set := ibc1AddressSet(appA, a, path.EndpointA.ChannelID, initChannel)
	check := func(when string) {
		ctx := a.GetContext()
		for _, c := range set {
			_, ok := ibc1Gas(ctx, appA.checkRecipient, c.addr)
			require.Equal(t, c.allowed, ok, "%s: %s", when, c.name)
			_, scanOK := ibc1Gas(ctx, func(cc sdk.Context, to sdk.AccAddress) error { return ibc1ScanCheckRecipient(appA, cc, to) }, c.addr)
			require.Equal(t, scanOK, ok, "%s: %s: as the scan answers", when, c.name)
			_, err := ibc1SendGas(appA, ctx, from, c.addr)
			require.Equal(t, c.allowed, err == nil, "%s: %s: through the bank keeper", when, c.name)
		}
		require.NoError(t, appA.CheckInvariants(ctx), when)
	}
	check("below the height")

	h := a.CurrentHeader.Height
	escrowLookupHeight = h
	var opened string
	blocks, last := 0, ""
	for !appA.InflowCapKeeper.EscrowChannelsIndexed(a.GetContext()) {
		blocks++
		require.LessOrEqual(t, blocks, 20, "the walk ends")
		switch blocks {
		case 3:
			// In the middle of the walk: a transfer out, and a stranger's new channel.
			ibc1TransferGas(t, path, a, b)
			res, err := a.SendMsgs(ibc1OpenInit(a, path.EndpointA.ConnectionID))
			require.NoError(t, err)
			opened, err = ibctesting.ParseChannelIDFromEvents(res.Events)
			require.NoError(t, err)
			require.Equal(t, opened, ibc1IndexEntries(appA, a.GetContext())[ibc1Escrow(opened).String()], "indexed as it is opened")
			require.NoError(t, appA.checkRecipient(a.GetContext(), ibc1Escrow(opened)))
		default:
			a.Coordinator.CommitBlock(a)
		}
		ctx := a.GetContext()
		if appA.InflowCapKeeper.EscrowChannelsIndexed(ctx) {
			break
		}
		cursor := appA.InflowCapKeeper.EscrowBackfillCursor(ctx)
		require.NotEmpty(t, cursor, "block %d of the walk left a cursor", blocks)
		require.Greater(t, cursor, last, "the cursor moves forward through the keys")
		last = cursor
		check(fmt.Sprintf("after block %d of the walk", blocks))
	}
	ctx := a.GetContext()
	require.Empty(t, appA.InflowCapKeeper.EscrowBackfillCursor(ctx), "the cursor is gone with the marker")
	// 64 older channels at 7 a block: nine full blocks and a tenth for
	// the last one (the blocks of case 3 commit two each, so count by
	// height). The channel opened mid-walk sorts after the cursor and is
	// walked too, harmlessly: 65 keys, still ten blocks.
	require.EqualValues(t, 10, ctx.BlockHeight()-h, "ceil(65/7) blocks from the height to the marker")
	entries := ibc1IndexEntries(appA, ctx)
	require.Len(t, entries, older+1)
	require.Equal(t, opened, entries[ibc1Escrow(opened).String()])
	check("after the walk")
	ibc1TransferGas(t, path, a, b)
	require.NoError(t, appA.CheckInvariants(a.GetContext()))
}
