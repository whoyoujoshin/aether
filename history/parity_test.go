package history

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/libs/pubsub/query"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/state/indexer/sink/psql"
	"github.com/cometbft/cometbft/state/txindex"
	"github.com/cometbft/cometbft/state/txindex/kv"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/app"
)

const testChain = "aether-rc-history"

// fixture is a small chain written both to CometBFT's kv index and, through
// the real psql sink, to Postgres.
type fixture struct {
	kv      *kv.TxIndex
	store   *Store
	sink    *psql.EventSink
	server  *Server
	times   map[int64]time.Time
	results map[int64][]*abci.TxResult
	blocks  map[int64]*cmttypes.Block
}

func attr(k, v string) abci.EventAttribute { return abci.EventAttribute{Key: k, Value: v, Index: true} }

// eventsFor gives transaction i a mix of the events our services search on.
// "aether1busy" appears in every transaction (a validator); "aether1rare" in
// every seventh; job terms in every fifth.
func eventsFor(h int64, i int) []abci.Event {
	n := int(h)*10 + i
	ev := []abci.Event{
		{Type: "message", Attributes: []abci.EventAttribute{attr("action", "/cosmos.bank.v1beta1.MsgSend"), attr("sender", fmt.Sprintf("aether1s%d", n%3))}},
		{Type: "transfer", Attributes: []abci.EventAttribute{attr("recipient", "aether1busy"), attr("amount", "1uaeth")}},
		{Type: "tx", Attributes: []abci.EventAttribute{attr("fee_payer", fmt.Sprintf("aether1s%d", n%3)),
			// An ML-DSA-44 signature in base64: past a B-tree entry's limit.
			attr("signature", fmt.Sprintf("%04d", n)+strings.Repeat("S", 3224))}},
	}
	if n%7 == 0 {
		ev = append(ev, abci.Event{Type: "transfer", Attributes: []abci.EventAttribute{attr("recipient", "aether1rare"), attr("amount", "2uaeth")}})
	}
	if n%5 == 0 {
		ev = append(ev, abci.Event{Type: "escrow_created", Attributes: []abci.EventAttribute{attr("id", fmt.Sprint(n)), attr("terms", fmt.Sprintf("job:%04x", n))}})
	}
	if n%11 == 0 { // the same key twice in one event: the stock schema's UNIQUE would drop this tx
		ev = append(ev, abci.Event{Type: "pow_payout", Attributes: []abci.EventAttribute{attr("recipient", "aether1dup"), attr("recipient", "aether1dup2")}})
	}
	// An attribute not marked for indexing must not be searchable.
	ev = append(ev, abci.Event{Type: "secret", Attributes: []abci.EventAttribute{{Key: "k", Value: "hidden", Index: false}}})
	return ev
}

func newFixture(t *testing.T, heights int64) *fixture {
	t.Helper()
	conn := newTestDB(t)
	store, err := Open(conn, testChain)
	require.NoError(t, err)
	t.Cleanup(func() { store.Close() })
	sink, err := psql.NewEventSink(conn, testChain)
	require.NoError(t, err)
	t.Cleanup(func() { sink.Stop() })

	enc := app.MakeEncodingConfig()
	f := &fixture{kv: kv.NewTxIndex(dbm.NewMemDB()), store: store, sink: sink,
		times: map[int64]time.Time{}, results: map[int64][]*abci.TxResult{}, blocks: map[int64]*cmttypes.Block{}}
	start := time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	var infos []BlockInfo
	for h := int64(1); h <= heights; h++ {
		ntx := int(h % 4) // some empty blocks
		batch := txindex.NewBatch(int64(ntx))
		var txrs []*abci.TxResult
		var raw cmttypes.Txs
		for i := 0; i < ntx; i++ {
			b := enc.TxConfig.NewTxBuilder()
			require.NoError(t, b.SetMsgs(&banktypes.MsgSend{FromAddress: "aether1from", ToAddress: "aether1to", Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", int64(h)))}))
			b.SetMemo(fmt.Sprintf("tx %d/%d", h, i))
			b.SetGasLimit(200000)
			bz, err := enc.TxConfig.TxEncoder()(b.GetTx())
			require.NoError(t, err)
			txr := &abci.TxResult{Height: h, Index: uint32(i), Tx: bz, Result: abci.ExecTxResult{
				Code: uint32(i % 2), Log: "ok", GasWanted: 200000, GasUsed: int64(100000 + i), Events: eventsFor(h, i)}}
			require.NoError(t, batch.Add(txr))
			txrs = append(txrs, txr)
			raw = append(raw, bz)
		}
		require.NoError(t, f.kv.AddBatch(batch))
		require.NoError(t, sink.IndexBlockEvents(cmttypes.EventDataNewBlockEvents{Height: h, NumTxs: int64(ntx)}))
		require.NoError(t, sink.IndexTxEvents(txrs))
		f.times[h] = start.Add(time.Duration(h) * 5 * time.Second)
		f.results[h] = txrs
		f.blocks[h] = &cmttypes.Block{Header: cmttypes.Header{Height: h, Time: f.times[h], ChainID: testChain}, Data: cmttypes.Data{Txs: raw}}
		infos = append(infos, BlockInfo{Height: h, Time: f.times[h], NumTxs: ntx})
	}
	require.NoError(t, store.PutBlocks(context.Background(), infos))
	f.server = NewServer(store, enc.TxConfig, nil)
	return f
}

// kvSearch is what a kv node's GetTxsEvent returns: CometBFT's search, sorted
// as rpc/core/tx.go sorts, paged, each built by x/auth/tx's mkTxResult.
func (f *fixture) kvSearch(t *testing.T, q string, desc bool, page, limit int) ([]*sdk.TxResponse, int) {
	t.Helper()
	res, err := f.kv.Search(context.Background(), query.MustCompile(q))
	require.NoError(t, err)
	sort.Slice(res, func(i, j int) bool {
		if res[i].Height == res[j].Height {
			if desc {
				return res[i].Index > res[j].Index
			}
			return res[i].Index < res[j].Index
		}
		if desc {
			return res[i].Height > res[j].Height
		}
		return res[i].Height < res[j].Height
	})
	total := len(res)
	lo := (page - 1) * limit
	if lo > len(res) {
		lo = len(res)
	}
	hi := lo + limit
	if hi > len(res) {
		hi = len(res)
	}
	enc := app.MakeEncodingConfig()
	var out []*sdk.TxResponse
	for _, r := range res[lo:hi] {
		decoded, err := enc.TxConfig.TxDecoder()(r.Tx)
		require.NoError(t, err)
		anyTx := decoded.(interface{ AsAny() *codectypes.Any }).AsAny()
		out = append(out, sdk.NewResponseResultTx(&coretypes.ResultTx{
			Hash: cmttypes.Tx(r.Tx).Hash(), Height: r.Height, Index: r.Index, TxResult: r.Result, Tx: r.Tx,
		}, anyTx, f.times[r.Height].Format(time.RFC3339)))
	}
	return out, total
}

var parityQueries = []string{
	"transfer.recipient='aether1busy'",
	"transfer.recipient='aether1rare'",
	"transfer.recipient='aether1nobody'",
	"message.sender='aether1s1'",
	"tx.fee_payer='aether1s2'",
	"message.action='/cosmos.bank.v1beta1.MsgSend' AND transfer.recipient='aether1rare'", // two events: nothing, as kv
	"transfer.recipient='aether1rare' AND transfer.amount='2uaeth'",                      // one event
	"transfer.recipient='aether1busy' AND transfer.amount='2uaeth'",                      // different events: nothing
	"message.action='/cosmos.bank.v1beta1.MsgSend' AND message.sender='aether1s0'",
	"transfer.recipient='aether1busy' AND tx.height>=40 AND tx.height<=55",
	"transfer.recipient='aether1busy' AND tx.height>30 AND tx.height<33",
	"transfer.recipient='aether1rare' AND tx.height=42",
	"escrow_created.terms CONTAINS 'job:'",
	"escrow_created.terms CONTAINS 'job:00' AND tx.height>=3",
	"pow_payout.recipient='aether1dup2'",
	"pow_payout.recipient='aether1dup'",
	"secret.k='hidden'",
	"tx.height>=1",
	"tx.height=7",
	"tx.height>=59",
	"tx.signature='0130" + strings.Repeat("S", 3224) + "'", // a whole long value
}

func TestParity_SameTransactionsSameOrder(t *testing.T) {
	f := newFixture(t, 60)
	ctx := context.Background()
	for _, q := range parityQueries {
		for _, desc := range []bool{false, true} {
			order := txtypes.OrderBy_ORDER_BY_ASC
			if desc {
				order = txtypes.OrderBy_ORDER_BY_DESC
			}
			want, total := f.kvSearch(t, q, desc, 1, 1000)
			// Page through historyd with the stop rule our callers use.
			var got []*sdk.TxResponse
			for page := 1; ; page++ {
				resp, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: q, OrderBy: order, Page: uint64(page), Limit: 7})
				require.NoError(t, err, q)
				require.Len(t, resp.Txs, len(resp.TxResponses))
				got = append(got, resp.TxResponses...)
				if len(resp.TxResponses) < 7 || uint64(page*7) >= resp.Total {
					break
				}
			}
			require.Equal(t, total, len(got), "%s desc=%v", q, desc)
			require.Equal(t, want, got, "%s desc=%v", q, desc)
		}
	}
}

func TestParity_NewestFirstOnePage(t *testing.T) {
	f := newFixture(t, 60)
	want, _ := f.kvSearch(t, "transfer.recipient='aether1busy'", true, 1, 20)
	resp, err := f.server.GetTxsEvent(context.Background(), &txtypes.GetTxsEventRequest{
		Query: "transfer.recipient='aether1busy'", OrderBy: txtypes.OrderBy_ORDER_BY_DESC, Page: 1, Limit: 20})
	require.NoError(t, err)
	require.Equal(t, want, resp.TxResponses)
	require.Equal(t, uint64(21), resp.Total, "a lower bound: 20 plus one more")
	require.Equal(t, int64(59), resp.TxResponses[0].Height, "60 is an empty block")
}

func TestGetTx(t *testing.T) {
	f := newFixture(t, 10)
	r := f.results[6][1]
	hash := fmt.Sprintf("%X", cmttypes.Tx(r.Tx).Hash())
	for _, h := range []string{hash, toLower(hash)} {
		resp, err := f.server.GetTx(context.Background(), &txtypes.GetTxRequest{Hash: h})
		require.NoError(t, err)
		require.Equal(t, int64(6), resp.TxResponse.Height)
		require.Equal(t, hash, resp.TxResponse.TxHash)
		require.Equal(t, "tx 6/1", resp.Tx.Body.Memo)
		require.Equal(t, f.times[6].Format(time.RFC3339), resp.TxResponse.Timestamp)
	}
	_, err := f.server.GetTx(context.Background(), &txtypes.GetTxRequest{Hash: "00" + hash[2:]})
	require.Equal(t, codes.NotFound, status.Code(err))
}

func toLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func TestRefusedQueries(t *testing.T) {
	f := newFixture(t, 3)
	for _, q := range []string{
		"",
		"transfer.recipient EXISTS",
		"transfer.amount > 5",
		"message.sender CONTAINS 'aether1'",
		"tx.height > 'abc'",
		"tx.time > TIME 2026-01-01T00:00:00Z",
	} {
		_, err := f.server.GetTxsEvent(context.Background(), &txtypes.GetTxsEventRequest{Query: q})
		require.Equal(t, codes.InvalidArgument, status.Code(err), q)
	}
	_, err := f.server.GetTxsEvent(context.Background(), &txtypes.GetTxsEventRequest{Query: "tx.height>=1", Page: 100000, Limit: 100})
	require.Equal(t, codes.InvalidArgument, status.Code(err), "past MaxOffset")
}

func TestNotReadyIsUnavailable(t *testing.T) {
	f := newFixture(t, 3)
	f.server.Ready = func() error { return fmt.Errorf("history has 1 unrepaired gap(s)") }
	_, err := f.server.GetTxsEvent(context.Background(), &txtypes.GetTxsEventRequest{Query: "tx.height>=1"})
	require.Equal(t, codes.Unavailable, status.Code(err))
}

// Over the wire, through the SDK's gRPC codec, as our services call it.
func TestOverGRPC(t *testing.T) {
	f := newFixture(t, 20)
	enc := app.MakeEncodingConfig()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.ForceServerCodec(codec.NewProtoCodec(enc.InterfaceRegistry).GRPCCodec()))
	txtypes.RegisterServiceServer(srv, f.server)
	go srv.Serve(lis) //nolint:errcheck // stopped below
	defer srv.Stop()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()
	resp, err := txtypes.NewServiceClient(conn).GetTxsEvent(context.Background(), &txtypes.GetTxsEventRequest{
		Query: "transfer.recipient='aether1rare'", OrderBy: txtypes.OrderBy_ORDER_BY_DESC, Limit: 5})
	require.NoError(t, err)
	want, _ := f.kvSearch(t, "transfer.recipient='aether1rare'", true, 1, 5)
	require.Len(t, resp.TxResponses, len(want))
	for i := range want {
		require.Equal(t, want[i].TxHash, resp.TxResponses[i].TxHash)
		require.Equal(t, want[i].Events, resp.TxResponses[i].Events)
		require.Equal(t, want[i].Timestamp, resp.TxResponses[i].Timestamp)
		require.NotNil(t, resp.Txs[i].Body)
	}
	_, err = txtypes.NewServiceClient(conn).Simulate(context.Background(), &txtypes.SimulateRequest{})
	require.Equal(t, codes.Unimplemented, status.Code(err))
}
