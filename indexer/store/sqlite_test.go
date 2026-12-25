package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSQLiteApplyBlockIsIdempotentAndResumes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	st, err := OpenSQLite(path)
	require.NoError(t, err)

	block := IndexedBlock{
		ChainID: "aether-rc-indexer",
		Block:   Block{Height: 1, Hash: "AA", Time: time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC), NumTxs: 1},
		Txs:     []Tx{{Hash: "TX1", Height: 1, Index: 0, Code: 0, Memo: "m"}},
		Payments: []Payment{{
			TxHash: "TX1", Height: 1, Timestamp: time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC),
			Payer: "aether1a", Payee: "aether1b", AmountUaeth: 42, Memo: "m", Scheme: "exact",
		}},
	}
	require.NoError(t, st.ApplyBlock(context.Background(), block))
	require.NoError(t, st.ApplyBlock(context.Background(), block))
	require.NoError(t, st.Close())

	st, err = OpenSQLite(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })

	cur, err := st.SyncState(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(1), cur.Height)
	require.Equal(t, "aether-rc-indexer", cur.ChainID)

	page, err := st.Payments(context.Background(), PaymentQuery{Payer: "aether1a", Limit: 10})
	require.NoError(t, err)
	require.Len(t, page.Payments, 1)
	require.Equal(t, int64(42), page.Payments[0].AmountUaeth)

	stats, err := st.Stats(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(1), stats.Blocks)
	require.Equal(t, int64(1), stats.Payments)

	rolls, err := st.DailyRollups(context.Background(), "2026-12-20", "2026-12-20", 10)
	require.NoError(t, err)
	require.Len(t, rolls, 1)
	require.Equal(t, int64(1), rolls[0].Payments)
}

func TestSQLiteRejectsSkippedHeight(t *testing.T) {
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "b.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	err = st.ApplyBlock(context.Background(), IndexedBlock{
		ChainID: "c",
		Block:   Block{Height: 3, Hash: "CC", Time: time.Now().UTC()},
	})
	require.NoError(t, err) // empty cursor may start above 1
	err = st.ApplyBlock(context.Background(), IndexedBlock{
		ChainID: "c",
		Block:   Block{Height: 5, Hash: "EE", Time: time.Now().UTC()},
	})
	require.Error(t, err)
}
