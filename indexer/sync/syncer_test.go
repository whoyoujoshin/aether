package sync

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"encoding/hex"

	abci "github.com/cometbft/cometbft/abci/types"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/indexer/store"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
)

const (
	testChain = "aether-rc-indexer"
	payer     = "aether1payerxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	payee     = "aether1payeexxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	seller    = "aether1sellerxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	buyer     = "aether1buyerxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
)

func openStore(t *testing.T) *store.SQLite {
	t.Helper()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "indexer.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestRPCChainReadsStatusBlockAndResults(t *testing.T) {
	chain := newMockChain(testChain)
	txb := marshalTx(t, "", "/cosmos.bank.v1beta1.MsgSend")
	b := makeBlock(testChain, 1, txb)
	chain.add(b, results(1, []abci.Event{transferEvent(payer, payee, "1000uaeth")}))
	srv := startMock(t, chain)

	rpc, err := NewRPCChain(srv.URL)
	require.NoError(t, err)
	ctx := context.Background()
	st, err := rpc.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, testChain, st.ChainID)
	require.Equal(t, int64(1), st.Height)
	got, err := rpc.Block(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, int64(1), got.Height)
	res, err := rpc.BlockResults(ctx, 1)
	require.NoError(t, err)
	require.Len(t, res.TxsResults, 1)
}

func TestSyncerBackfillExtractsPaymentsJobsBondsAndDirectory(t *testing.T) {
	chain := newMockChain(testChain)
	memoHash := paywall.MemoFor("invoice-1")

	// Height 1: aether-memo payment.
	tx1 := marshalTxAt(t, memoHash, "/cosmos.bank.v1beta1.MsgSend", 1)
	chain.add(makeBlock(testChain, 1, tx1), results(1, []abci.Event{transferEvent(payer, payee, "500uaeth")}))

	// Height 2: prepaid deposit.
	tx2 := marshalTxAt(t, "prepaid:hello:"+payer, "/cosmos.bank.v1beta1.MsgSend", 2)
	chain.add(makeBlock(testChain, 2, tx2), results(2, []abci.Event{transferEvent(payer, payee, "2000uaeth")}))

	// Height 3: exact send.
	tx3 := marshalTxAt(t, "", "/cosmos.bank.v1beta1.MsgSend", 3)
	chain.add(makeBlock(testChain, 3, tx3), results(3, []abci.Event{transferEvent(payer, payee, "750uaeth")}))

	// Height 4: job post + directory announce.
	post := marshalTxAt(t, jobs.PostMemo(strings.Repeat("ab", 32)), "/cosmos.bank.v1beta1.MsgSend", 4)
	announce := marshalTxAt(t, directory.AnnouncePrefix+"https://pay.example/hello", "/cosmos.bank.v1beta1.MsgSend", 4)
	chain.add(makeBlock(testChain, 4, post, announce), results(4,
		[]abci.Event{transferEvent(buyer, jobs.Address(), "1uaeth")},
		[]abci.Event{transferEvent(payee, directory.Address(), "1uaeth")},
	))
	jobID := jobs.IDOf(hex.EncodeToString(cmtTxHash(post)))

	// Height 5: hire escrow + seller bond.
	hire := marshalTxAt(t, "hire", "/aether.escrow.MsgCreateEscrow", 5)
	bondTx := marshalTxAt(t, "bond", "/aether.escrow.MsgCreateEscrow", 5)
	chain.add(makeBlock(testChain, 5, hire, bondTx), results(5,
		[]abci.Event{event("escrow_created", "id", "7", "payer", buyer, "payee", seller, "amount", "3000uaeth", "terms", "job:"+jobID)},
		[]abci.Event{event("escrow_created", "id", "8", "payer", seller, "payee", jobs.Address(), "amount", "2000uaeth", "terms", "bond:"+seller+":"+buyer)},
	))

	// Height 6: bond take after a refund, plus job deliver.
	deliver := marshalTxAt(t, jobs.DeliverMemo(jobID, strings.Repeat("cd", 32)), "/cosmos.bank.v1beta1.MsgSend", 6)
	refund := marshalTxAt(t, "refund", "/aether.escrow.MsgRefundEscrow", 6)
	chain.add(makeBlock(testChain, 6, deliver, refund), results(6,
		[]abci.Event{transferEvent(seller, jobs.Address(), "1uaeth")},
		[]abci.Event{
			event("escrow_refunded", "id", "7", "payer", buyer, "payee", seller, "amount", "3000uaeth", "by", buyer),
			event("escrow_bond_taken", "id", "8", "hire_id", "7", "seller", seller, "buyer", buyer, "arbiter", buyer, "amount", "2000uaeth"),
		},
	))

	srv := startMock(t, chain)
	rpc, err := NewRPCChain(srv.URL)
	require.NoError(t, err)
	st := openStore(t)
	syncer := New(st, rpc, testChain)
	syncer.Batch = 10
	require.NoError(t, syncer.Cycle(context.Background()))

	cur, err := st.SyncState(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(6), cur.Height)
	require.Equal(t, testChain, cur.ChainID)

	page, err := st.Payments(context.Background(), store.PaymentQuery{Payee: payee, Limit: 10})
	require.NoError(t, err)
	require.Len(t, page.Payments, 3)
	schemes := map[string]int64{}
	for _, p := range page.Payments {
		schemes[p.Scheme] += p.AmountUaeth
	}
	require.Equal(t, int64(500), schemes[paywall.Scheme])
	require.Equal(t, int64(2000), schemes[paywall.SchemePrepaid])
	require.Equal(t, int64(750), schemes["exact"])

	hist, err := st.JobHistory(context.Background(), jobID)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(hist), 3)
	types := []string{}
	for _, e := range hist {
		types = append(types, e.EventType)
	}
	require.Contains(t, types, "job_post")
	require.Contains(t, types, "escrow_created")
	require.Contains(t, types, "job_deliver")

	bonds, err := st.Bonds(context.Background(), seller)
	require.NoError(t, err)
	require.Len(t, bonds, 1)
	require.Equal(t, uint64(8), bonds[0].EscrowID)
	require.Equal(t, int64(0), bonds[0].BondUaeth)
	require.Equal(t, "taken", bonds[0].Status)

	stats, err := st.Stats(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(6), stats.Blocks)
	require.Equal(t, int64(3), stats.Payments)
	require.Equal(t, int64(1), stats.JobsPosted)
	require.Equal(t, int64(1), stats.DirectoryListed)

	for _, m := range chain.called() {
		require.NotEqual(t, "tx_search", m)
		require.Contains(t, []string{"status", "block", "block_results"}, m)
	}
}

func TestSyncerCrashRestartDoesNotDuplicate(t *testing.T) {
	chain := newMockChain(testChain)
	for h := int64(1); h <= 5; h++ {
		txb := marshalTxAt(t, paywall.MemoFor("inv"), "/cosmos.bank.v1beta1.MsgSend", uint64(h))
		chain.add(makeBlock(testChain, h, txb), results(h, []abci.Event{transferEvent(payer, payee, "100uaeth")}))
	}
	srv := startMock(t, chain)
	rpc, err := NewRPCChain(srv.URL)
	require.NoError(t, err)

	db := filepath.Join(t.TempDir(), "indexer.db")
	st, err := store.OpenSQLite(db)
	require.NoError(t, err)
	syncer := New(st, rpc, testChain)
	syncer.Batch = 3
	require.NoError(t, syncer.Cycle(context.Background()))
	cur, err := st.SyncState(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(3), cur.Height)
	require.NoError(t, st.Close())

	st, err = store.OpenSQLite(db)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	syncer = New(st, rpc, testChain)
	syncer.Batch = 10
	require.NoError(t, syncer.Cycle(context.Background()))
	require.NoError(t, syncer.Cycle(context.Background())) // replay at tip is a no-op

	page, err := st.Payments(context.Background(), store.PaymentQuery{Limit: 20})
	require.NoError(t, err)
	require.Len(t, page.Payments, 5)
	stats, err := st.Stats(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(5), stats.Blocks)
	require.Equal(t, int64(5), stats.Payments)
	require.Equal(t, int64(500), stats.PaymentVolumeUaeth)
}

func TestSyncerBackoffOnRPCFailure(t *testing.T) {
	chain := newMockChain(testChain)
	chain.add(makeBlock(testChain, 1), results(1))
	chain.failN = 1
	srv := startMock(t, chain)
	rpc, err := NewRPCChain(srv.URL)
	require.NoError(t, err)
	st := openStore(t)
	syncer := New(st, rpc, testChain)
	err = syncer.Cycle(context.Background())
	require.Error(t, err)
	require.NoError(t, syncer.Cycle(context.Background()))
	cur, err := st.SyncState(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(1), cur.Height)
}

func TestSyncerRefusesWrongChain(t *testing.T) {
	chain := newMockChain("other-chain")
	chain.add(makeBlock("other-chain", 1), results(1))
	srv := startMock(t, chain)
	rpc, err := NewRPCChain(srv.URL)
	require.NoError(t, err)
	syncer := New(openStore(t), rpc, testChain)
	err = syncer.Cycle(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "not")
}

func TestSyncerGracefulShutdown(t *testing.T) {
	chain := newMockChain(testChain)
	chain.add(makeBlock(testChain, 1), results(1))
	srv := startMock(t, chain)
	rpc, err := NewRPCChain(srv.URL)
	require.NoError(t, err)
	syncer := New(openStore(t), rpc, testChain)
	syncer.Poll = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		syncer.Run(ctx)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("syncer did not stop")
	}
}

func TestExtractExpiryFromFinalizeEvents(t *testing.T) {
	st := openStore(t)
	create := makeBlock(testChain, 1, marshalTxAt(t, "bond-create", "/aether.escrow.MsgCreateEscrow", 1))
	_, err := Extract(context.Background(), st, testChain, create, results(1,
		[]abci.Event{event("escrow_created", "id", "3", "payer", seller, "payee", jobs.Address(), "amount", "1500uaeth", "terms", "bond:"+seller)},
	))
	require.NoError(t, err)
	indexed, err := Extract(context.Background(), st, testChain, create, results(1,
		[]abci.Event{event("escrow_created", "id", "3", "payer", seller, "payee", jobs.Address(), "amount", "1500uaeth", "terms", "bond:"+seller)},
	))
	require.NoError(t, err)
	require.NoError(t, st.ApplyBlock(context.Background(), indexed))

	expire := makeBlock(testChain, 2)
	res := &coretypes.ResultBlockResults{
		Height: 2,
		FinalizeBlockEvents: []abci.Event{
			event("escrow_refunded", "id", "3", "payer", seller, "payee", jobs.Address(), "amount", "1500uaeth", "by", "expiry"),
		},
	}
	out, err := Extract(context.Background(), st, testChain, expire, res)
	require.NoError(t, err)
	require.Len(t, out.Bonds, 1)
	require.Equal(t, "refunded", out.Bonds[0].Status)
}

func cmtTxHash(tx []byte) []byte {
	return makeBlock(testChain, 1, tx).Txs[0].Hash()
}
