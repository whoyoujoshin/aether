package history

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeChain serves the fixture's blocks as a node would.
type fakeChain struct {
	f          *fixture
	tip        int64
	tipTime    time.Time
	catchingUp bool
}

func (c *fakeChain) Status(context.Context) (NodeStatus, error) {
	return NodeStatus{ChainID: testChain, Height: c.tip, Time: c.tipTime, CatchingUp: c.catchingUp}, nil
}

func (c *fakeChain) Blocks(_ context.Context, lo, hi int64) ([]BlockInfo, error) {
	var out []BlockInfo
	for h := lo; h <= hi; h++ {
		out = append(out, BlockInfo{Height: h, Time: c.f.times[h], NumTxs: len(c.f.results[h])})
	}
	return out, nil
}

func (c *fakeChain) BlockTime(_ context.Context, h int64) (time.Time, error) {
	return c.f.times[h], nil
}

func (c *fakeChain) BlockAndResults(_ context.Context, h int64) (*cmttypes.Block, *coretypes.ResultBlockResults, error) {
	res := &coretypes.ResultBlockResults{Height: h}
	for _, r := range c.f.results[h] {
		r := r.Result
		res.TxsResults = append(res.TxsResults, &r)
	}
	return c.f.blocks[h], res, nil
}

// dropTx deletes one transaction's rows, as a failed sink write leaves it.
func dropTx(t *testing.T, s *Store, height int64, index int) {
	t.Helper()
	ctx := context.Background()
	var rowid int64
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT t.rowid FROM tx_results t JOIN blocks b ON b.rowid = t.block_id WHERE b.height = $1 AND t.index = $2`, height, index).Scan(&rowid))
	_, err := s.db.ExecContext(ctx, `DELETE FROM attributes WHERE event_id IN (SELECT rowid FROM events WHERE tx_id = $1)`, rowid)
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `DELETE FROM events WHERE tx_id = $1`, rowid)
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `DELETE FROM tx_results WHERE rowid = $1`, rowid)
	require.NoError(t, err)
}

func dropBlock(t *testing.T, s *Store, height int64) {
	t.Helper()
	for i := range 4 {
		var n int
		require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM tx_results t JOIN blocks b ON b.rowid = t.block_id WHERE b.height = $1 AND t.index = $2`, height, i).Scan(&n))
		if n > 0 {
			dropTx(t, s, height, i)
		}
	}
	_, err := s.db.Exec(`DELETE FROM attributes WHERE event_id IN (SELECT e.rowid FROM events e JOIN blocks b ON b.rowid = e.block_id WHERE b.height = $1)`, height)
	require.NoError(t, err)
	_, err = s.db.Exec(`DELETE FROM events WHERE block_id = (SELECT rowid FROM blocks WHERE height = $1)`, height)
	require.NoError(t, err)
	_, err = s.db.Exec(`DELETE FROM blocks WHERE height = $1`, height)
	require.NoError(t, err)
}

func TestFollower_FindsAndRepairsGaps(t *testing.T) {
	f := newFixture(t, 50)
	ctx := context.Background()
	// The fixture recorded block times already; start the follower from scratch.
	_, err := f.store.db.Exec(`DELETE FROM history_blocks`)
	require.NoError(t, err)
	dropTx(t, f.store, 23, 1)
	dropBlock(t, f.store, 31)

	chain := &fakeChain{f: f, tip: 50, tipTime: time.Now()}
	fol := NewFollower(f.store, chain, failingSink{}, testChain)
	fol.Batch = 1000
	var notes []string
	fol.Notify = func(s string) { notes = append(notes, s) }
	f.server.Ready = fol.Ready
	f.server.Times = chain // the two newest heights aren't checked yet

	require.Error(t, fol.Ready(), "not started")
	// A sink that can't write leaves the gaps in place, and searches refused.
	require.Error(t, fol.Cycle(ctx))
	fol.transition()
	gaps, err := f.store.Gaps(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, []int64{23, 31}, gaps)
	require.ErrorContains(t, fol.Ready(), "2 unrepaired gap(s)")
	_, err = f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "transfer.recipient='aether1busy'"})
	require.Equal(t, codes.Unavailable, status.Code(err))
	require.Equal(t, int64(48), fol.Health().CheckedThrough, "tip 50 less settle 2")

	// With the real sink the next cycle repairs both from the node.
	fol.Sink = f.sink
	require.NoError(t, fol.Cycle(ctx))
	fol.transition()
	require.NoError(t, fol.Ready())
	n, err := f.store.GapCount(ctx)
	require.NoError(t, err)
	require.Zero(t, n)
	require.Equal(t, []string{"historyd stopped serving searches: history has 2 unrepaired gap(s)", "historyd is serving searches again"}, notes)

	// And the repaired history matches the kv index again.
	for _, q := range []string{"transfer.recipient='aether1busy'", "tx.height>=1", "transfer.recipient='aether1rare' AND tx.height>=20 AND tx.height<=35"} {
		want, _ := f.kvSearch(t, q, true, 1, 100)
		resp, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: q, OrderBy: txtypes.OrderBy_ORDER_BY_DESC, Limit: 100})
		require.NoError(t, err, q)
		require.Equal(t, want, resp.TxResponses, q)
	}
}

func TestFollower_NotReadyWhileCatchingUpOrStale(t *testing.T) {
	f := newFixture(t, 10)
	ctx := context.Background()
	_, err := f.store.db.Exec(`DELETE FROM history_blocks`)
	require.NoError(t, err)
	chain := &fakeChain{f: f, tip: 10, tipTime: time.Now(), catchingUp: true}
	fol := NewFollower(f.store, chain, f.sink, testChain)
	require.NoError(t, fol.Cycle(ctx))
	require.ErrorContains(t, fol.Ready(), "catching up")

	chain.catchingUp = false
	chain.tipTime = time.Now().Add(-10 * time.Minute)
	require.NoError(t, fol.Cycle(ctx))
	require.ErrorContains(t, fol.Ready(), "old")

	chain.tipTime = time.Now()
	require.NoError(t, fol.Cycle(ctx))
	require.NoError(t, fol.Ready())
	h := fol.Health()
	require.True(t, h.OK)
	require.Equal(t, int64(8), h.CheckedThrough)

	chain.tip = 100 // the node moved on but nothing was checked past 8
	fol.Batch = 0
	require.NoError(t, fol.Cycle(ctx))
	require.ErrorContains(t, fol.Ready(), "checked through 8")
}

func TestFollower_RefusesAnotherChain(t *testing.T) {
	f := newFixture(t, 3)
	fol := NewFollower(f.store, &fakeChain{f: f, tip: 3, tipTime: time.Now()}, f.sink, "aether-1")
	require.ErrorContains(t, fol.Cycle(context.Background()), "not \"aether-1\"")
}

type failingSink struct{}

func (failingSink) IndexBlockEvents(cmttypes.EventDataNewBlockEvents) error {
	return fmt.Errorf("db down")
}
func (failingSink) IndexTxEvents([]*abci.TxResult) error { return sql.ErrConnDone }
