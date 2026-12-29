package history

import (
	"context"
	"fmt"
	"math"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/app"
)

// Security review tests for historyd. Each asserts the secure behaviour.

// hostileValues are attribute values an outside caller may put in a query.
var hostileValues = []string{
	`x' OR '1'='1`,
	`x'; DROP TABLE tx_results; --`,
	`\'; DROP TABLE attributes; --`,
	`$1`, `$2::text`, `%`, `_`, `\`, `\\%`, `%%%`,
	`") OR 1=1 --`,
	"line\nbreak", "tab\there",
	"ünïcödé ' \u2028 \u202e",
	`/* comment */`, `aether1busy' --`,
}

var sqlShape = regexp.MustCompile(`^[A-Za-z0-9_.,=<>()$ ]+$`)

// (1) SQL injection: whatever the query says, the SQL text is built only from
// fixed fragments and $n placeholders, and every value travels as an argument.
func TestRedteam_SQLTextCarriesNoCallerBytes(t *testing.T) {
	keys := map[string]bool{"escrow_created.terms": true}
	n := 0
	for _, v := range hostileValues {
		if strings.Contains(v, "'") {
			// CometBFT's grammar has no escape for a quote inside a string: the
			// query either fails to parse or the value ends at the quote.
			continue
		}
		for _, q := range []string{
			"transfer.recipient='" + v + "'",
			"escrow_created.terms CONTAINS '" + v + "'",
			"message.sender='" + v + "' AND tx.height>=5 AND tx.hash='" + v + "'",
		} {
			p, err := Parse(q, keys)
			if err != nil {
				continue
			}
			n++
			text, args := sqlFor(p, "chain'; DROP TABLE blocks; --", true, 100, 0)
			require.Regexp(t, sqlShape, text, q)
			require.NotContains(t, text, "'", q)
			require.Equal(t, strings.Count(text, "$"), countPlaceholders(text), q)
			require.Equal(t, "chain'; DROP TABLE blocks; --", args[0])
		}
	}
	require.Greater(t, n, 20)

	// Hostile attribute keys: the grammar allows only a narrow tag alphabet,
	// and the key is an argument anyway.
	for _, q := range []string{
		"a.b;DROP='x'", "a.b'='x'", `a."b"='x'`, "a.b--='x'", "a b='x'", "a.b)='x'",
	} {
		p, err := Parse(q, keys)
		if err != nil {
			continue
		}
		text, _ := sqlFor(p, "c", false, 1, 0)
		require.Regexp(t, sqlShape, text, q)
	}
}

func countPlaceholders(s string) int {
	return len(regexp.MustCompile(`\$[0-9]+`).FindAllString(s, -1))
}

// (1) The same against a real database: hostile queries return what the kv
// index returns (nothing), never an error from the database, and the tables
// are still there afterwards.
func TestRedteam_HostileQueriesAgainstPostgres(t *testing.T) {
	f := newFixture(t, 12)
	ctx := context.Background()
	for _, v := range hostileValues {
		for _, q := range []string{
			"transfer.recipient='" + v + "'",
			"escrow_created.terms CONTAINS '" + v + "'",
			"tx.hash='" + v + "'",
		} {
			resp, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: q})
			if err != nil {
				require.Equal(t, codes.InvalidArgument, status.Code(err), "%q: %v", q, err)
				continue
			}
			require.Empty(t, resp.TxResponses, q)
		}
	}
	// LIKE wildcards in a CONTAINS value are literal.
	for _, v := range []string{"%", "_", "job:%", "job:____"} {
		resp, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "escrow_created.terms CONTAINS '" + v + "'"})
		require.NoError(t, err)
		require.Empty(t, resp.TxResponses, v)
	}
	resp, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "tx.height>=1"})
	require.NoError(t, err)
	require.NotEmpty(t, resp.TxResponses)
}

// (3) Equality on a long value compares the whole value, not the 256-character
// prefix the index holds: a transaction whose attribute shares the prefix with
// another's is not returned for it.
func TestRedteam_LongValueEqualityIsWhole(t *testing.T) {
	f := newFixture(t, 4)
	ctx := context.Background()
	prefix := strings.Repeat("P", 300)
	bz := sendTx(t, "a", 1)
	require.NoError(t, f.sink.IndexBlockEvents(cmttypes.EventDataNewBlockEvents{Height: 100, NumTxs: 2}))
	require.NoError(t, f.sink.IndexTxEvents([]*abci.TxResult{
		{Height: 100, Index: 0, Tx: bz, Result: abci.ExecTxResult{Events: []abci.Event{{Type: "escrow_created", Attributes: []abci.EventAttribute{attr("terms", prefix+"-victim")}}}}},
		{Height: 100, Index: 1, Tx: sendTx(t, "b", 1), Result: abci.ExecTxResult{Events: []abci.Event{{Type: "escrow_created", Attributes: []abci.EventAttribute{attr("terms", prefix+"-attacker")}}}}},
	}))
	require.NoError(t, f.store.PutBlocks(ctx, []BlockInfo{{Height: 100, Time: time.Now(), NumTxs: 2}}))
	resp, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "escrow_created.terms='" + prefix + "-victim'"})
	require.NoError(t, err)
	require.Len(t, resp.TxResponses, 1)
	require.Equal(t, fmt.Sprintf("%X", cmttypes.Tx(bz).Hash()), resp.TxResponses[0].TxHash)
	resp, err = f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "escrow_created.terms='" + prefix + "'"})
	require.NoError(t, err)
	require.Empty(t, resp.TxResponses)
}

func sendTx(t *testing.T, memo string, amount int64) []byte {
	t.Helper()
	enc := app.MakeEncodingConfig()
	b := enc.TxConfig.NewTxBuilder()
	require.NoError(t, b.SetMsgs(&banktypes.MsgSend{FromAddress: "aether1from", ToAddress: "aether1to", Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", amount))}))
	b.SetMemo(memo)
	bz, err := enc.TxConfig.TxEncoder()(b.GetTx())
	require.NoError(t, err)
	return bz
}

// (2) A query may not carry thousands of conditions (each is a join), a NUL
// byte or broken UTF-8 (the database refuses those, which used to come back
// as Unavailable with the database's own error text).
func TestRedteam_QueryShapeIsBounded(t *testing.T) {
	keys := map[string]bool{}
	var parts []string
	for i := 0; i < 2000; i++ {
		parts = append(parts, fmt.Sprintf("a.b%d='v'", i))
	}
	_, err := Parse(strings.Join(parts, " AND "), keys)
	require.ErrorIs(t, err, ErrQuery, "2,000 conditions")

	_, err = Parse("transfer.recipient='a\x00b'", keys)
	require.ErrorIs(t, err, ErrQuery, "NUL byte")
	_, err = Parse("transfer.recipient='a\xffb'", keys)
	require.ErrorIs(t, err, ErrQuery, "invalid UTF-8")

	_, err = Parse("transfer.recipient='"+strings.Repeat("x", 20000)+"'", keys)
	require.ErrorIs(t, err, ErrQuery, "20 kB value")

	// What our services send still parses.
	_, err = Parse("message.action='/cosmos.bank.v1beta1.MsgSend' AND message.sender='aether1s0' AND tx.height>=5 AND tx.height<=900", keys)
	require.NoError(t, err)
	_, err = Parse("tx.signature='"+strings.Repeat("S", 3228)+"'", keys)
	require.NoError(t, err)
}

// (6) A page number chosen so (page-1)*limit wraps around must be refused, not
// served as some other page (2^62+1 wrapped to offset 0) or handed to the
// database as a negative offset.
func TestRedteam_PageOverflowRefused(t *testing.T) {
	f := newFixture(t, 8)
	ctx := context.Background()
	for _, page := range []uint64{1<<62 + 1, math.MaxUint64/100 + 2, math.MaxInt64, 1 << 63, 3_000_000} {
		_, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "tx.height>=1", Page: page, Limit: 100})
		require.Equal(t, codes.InvalidArgument, status.Code(err), "page %d: %v", page, err)
	}
	// Limits past the cap and "negative" pages keep working as page 1.
	resp, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "tx.height>=1", Page: 1, Limit: math.MaxUint64})
	require.NoError(t, err)
	require.NotEmpty(t, resp.TxResponses)
}

// (2) A page whose stored results are very large is refused instead of built
// in memory: anyone can put megabyte transactions on the chain for a small
// fee, and twelve searches at once each building hundreds of megabytes would
// exhaust the server.
func TestRedteam_HugePageRefused(t *testing.T) {
	f := newFixture(t, 2)
	ctx := context.Background()
	big := strings.Repeat("m", 700<<10)
	var txrs []*abci.TxResult
	for i := 0; i < 30; i++ { // 21 MB of transactions in one page
		txrs = append(txrs, &abci.TxResult{Height: 200, Index: uint32(i), Tx: sendTx(t, big, int64(i+1)),
			Result: abci.ExecTxResult{Events: []abci.Event{{Type: "transfer", Attributes: []abci.EventAttribute{attr("recipient", "aether1fat")}}}}})
	}
	require.NoError(t, f.sink.IndexBlockEvents(cmttypes.EventDataNewBlockEvents{Height: 200, NumTxs: 30}))
	require.NoError(t, f.sink.IndexTxEvents(txrs))
	require.NoError(t, f.store.PutBlocks(ctx, []BlockInfo{{Height: 200, Time: time.Now(), NumTxs: 30}}))

	_, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "transfer.recipient='aether1fat'", Limit: 100})
	require.Equal(t, codes.ResourceExhausted, status.Code(err), "%v", err)
	// A smaller page still gets through, so nothing is unreachable.
	resp, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "transfer.recipient='aether1fat'", Limit: 5})
	require.NoError(t, err)
	require.Len(t, resp.TxResponses, 5)
}

// (4) An event attribute holding a NUL byte (escrow terms and IBC transfer
// memos are checked for length only) makes the PostgreSQL sink refuse the
// transaction, and every later one in the block. The follower must be able to
// repair that, or one cheap transaction keeps historyd Unavailable for good.
func TestRedteam_NULInAnEventIsRepaired(t *testing.T) {
	f := newFixture(t, 20)
	ctx := context.Background()
	h := int64(21)
	evil := []abci.Event{
		{Type: "escrow_created", Attributes: []abci.EventAttribute{attr("id", "7"), attr("terms", "job:\x00\xff")}},
		{Type: "transfer", Attributes: []abci.EventAttribute{attr("recipient", "aether1evil"), attr("amount", "1uaeth")}},
	}
	victim := []abci.Event{{Type: "transfer", Attributes: []abci.EventAttribute{attr("recipient", "aether1shop"), attr("amount", "5uaeth")}}}
	txrs := []*abci.TxResult{
		{Height: h, Index: 0, Tx: sendTx(t, "evil", 1), Result: abci.ExecTxResult{Events: evil}},
		{Height: h, Index: 1, Tx: sendTx(t, "victim", 5), Result: abci.ExecTxResult{Events: victim}},
	}
	require.NoError(t, f.sink.IndexBlockEvents(cmttypes.EventDataNewBlockEvents{Height: h, NumTxs: 2}))
	// The node's own sink: the write fails, as on a live indexer node.
	require.Error(t, f.sink.IndexTxEvents(txrs), "the sink can't store a NUL byte")
	f.times[h] = time.Now().UTC().Truncate(time.Second)
	f.results[h] = txrs
	f.blocks[h] = &cmttypes.Block{Header: cmttypes.Header{Height: h, Time: f.times[h], ChainID: testChain},
		Data: cmttypes.Data{Txs: cmttypes.Txs{txrs[0].Tx, txrs[1].Tx}}}
	for _, x := range []int64{22, 23} { // two empty blocks so 21 is past the settle distance
		require.NoError(t, f.sink.IndexBlockEvents(cmttypes.EventDataNewBlockEvents{Height: x}))
		f.times[x] = f.times[h]
		f.blocks[x] = &cmttypes.Block{Header: cmttypes.Header{Height: x, Time: f.times[x], ChainID: testChain}}
	}

	chain := &fakeChain{f: f, tip: 23, tipTime: time.Now()}
	fol := NewFollower(f.store, chain, f.sink, testChain)
	f.server.Ready = fol.Ready
	f.server.Times = chain
	for i := 0; i < 3; i++ {
		_ = fol.Cycle(ctx)
	}
	require.NoError(t, fol.Ready(), "the gap must be repairable")
	n, err := f.store.GapCount(ctx)
	require.NoError(t, err)
	require.Zero(t, n)

	// The victim's payment is found, and the hostile transaction is served
	// with its result exactly as the chain has it.
	resp, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "transfer.recipient='aether1shop'"})
	require.NoError(t, err)
	require.Len(t, resp.TxResponses, 1)
	resp, err = f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "transfer.recipient='aether1evil'"})
	require.NoError(t, err)
	require.Len(t, resp.TxResponses, 1)
	require.Equal(t, evil, resp.TxResponses[0].Events, "the stored result keeps the chain's bytes")
}

// (3) The same transaction bytes can be in two blocks: refused in the first
// (a fee it couldn't pay yet), accepted in a later one. A kv node answers
// GetTx with the accepted one; so must historyd, or a payment that went
// through reads as failed.
func TestRedteam_GetTxPrefersTheAcceptedInclusion(t *testing.T) {
	f := newFixture(t, 4)
	ctx := context.Background()
	bz := sendTx(t, "twice", 9)
	for i, code := range []uint32{5, 0, 32} { // failed, accepted, replay refused
		h := int64(300 + i)
		require.NoError(t, f.sink.IndexBlockEvents(cmttypes.EventDataNewBlockEvents{Height: h, NumTxs: 1}))
		require.NoError(t, f.sink.IndexTxEvents([]*abci.TxResult{{Height: h, Index: 0, Tx: bz, Result: abci.ExecTxResult{Code: code}}}))
		require.NoError(t, f.store.PutBlocks(ctx, []BlockInfo{{Height: h, Time: time.Now(), NumTxs: 1}}))
	}
	resp, err := f.server.GetTx(ctx, &txtypes.GetTxRequest{Hash: fmt.Sprintf("%x", cmttypes.Tx(bz).Hash())})
	require.NoError(t, err)
	require.Equal(t, uint32(0), resp.TxResponse.Code)
	require.Equal(t, int64(301), resp.TxResponse.Height)
}

// (4) The sink writes each block on its own, so a block can lose a transaction
// while the next block is written whole. Until the follower has checked a
// height, a search must not answer from it or from anything above it: a
// caller that scans on from the newest result it holds (wallet's scan cache)
// would never see the missing payment.
func TestRedteam_UncheckedBlocksNotServed(t *testing.T) {
	f := newFixture(t, 50)
	ctx := context.Background()
	_, err := f.store.db.Exec(`DELETE FROM history_blocks`)
	require.NoError(t, err)
	chain := &fakeChain{f: f, tip: 50, tipTime: time.Now()}
	fol := NewFollower(f.store, chain, f.sink, testChain)
	f.server.Ready = fol.Ready
	f.server.Through = fol.Checked
	f.server.Times = chain
	require.NoError(t, fol.Cycle(ctx))
	require.NoError(t, fol.Ready())
	require.Equal(t, int64(48), fol.Checked())

	// Block 49's only transaction is lost by the sink; block 50 is whole.
	dropTx(t, f.store, 49, 0)
	resp, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "transfer.recipient='aether1busy' AND tx.height>=40", OrderBy: txtypes.OrderBy_ORDER_BY_ASC})
	require.NoError(t, err)
	require.NotEmpty(t, resp.TxResponses)
	for _, r := range resp.TxResponses {
		require.LessOrEqual(t, r.Height, int64(48), "height %d served before it was checked, while 49 is missing a transaction", r.Height)
	}

	// Once the chain moves on, the follower finds and repairs 49, and both
	// blocks are served.
	for h := int64(51); h <= 52; h++ {
		require.NoError(t, f.sink.IndexBlockEvents(cmttypes.EventDataNewBlockEvents{Height: h}))
		f.times[h] = time.Now().UTC()
		f.blocks[h] = &cmttypes.Block{Header: cmttypes.Header{Height: h, Time: f.times[h], ChainID: testChain}}
	}
	chain.tip = 52
	require.NoError(t, fol.Cycle(ctx))
	require.NoError(t, fol.Ready())
	want, _ := f.kvSearch(t, "transfer.recipient='aether1busy' AND tx.height>=40", false, 1, 100)
	resp, err = f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "transfer.recipient='aether1busy' AND tx.height>=40", OrderBy: txtypes.OrderBy_ORDER_BY_ASC})
	require.NoError(t, err)
	require.Equal(t, want, resp.TxResponses)
}

// (2)(5) Searches from the public endpoint get their own slots: with every
// public slot taken, our services' searches are still served.
func TestRedteam_PublicSearchesDontStarveServices(t *testing.T) {
	f := newFixture(t, 8)
	ctx := context.Background()
	f.server.Limit(12)
	public := f.server.Separate(4)
	var held []func()
	for i := 0; i < 4; i++ {
		release, err := public.acquire()
		require.NoError(t, err)
		held = append(held, release)
	}
	_, err := public.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "tx.height>=1"})
	require.Equal(t, codes.Unavailable, status.Code(err), "the public listener is full")
	resp, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "tx.height>=1"})
	require.NoError(t, err, "the services' listener must not be")
	require.NotEmpty(t, resp.TxResponses)
	for _, r := range held {
		r()
	}
	_, err = public.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "tx.height>=1"})
	require.NoError(t, err)
}

// (2) Over gRPC a search's slot is kept until the call has ended, not only
// until the handler returns: otherwise slow readers hold built answers in
// memory with no slot, as many as they open streams.
func TestRedteam_SlotHeldUntilTheCallEnds(t *testing.T) {
	f := newFixture(t, 8)
	f.server.Limit(1)
	h := SlotStats()
	ctx := h.TagRPC(context.Background(), nil)
	_, err := f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "tx.height>=1"})
	require.NoError(t, err)
	require.Len(t, f.server.slots, 1, "the answer isn't written yet: the slot is still taken")
	_, err = f.server.GetTxsEvent(h.TagRPC(context.Background(), nil), &txtypes.GetTxsEventRequest{Query: "tx.height>=1"})
	require.Equal(t, codes.Unavailable, status.Code(err))
	h.HandleRPC(ctx, &stats.End{})
	require.Empty(t, f.server.slots)
	// A call refused before it took a slot, and one whose end came first,
	// leave nothing behind.
	ctx = h.TagRPC(context.Background(), nil)
	_, err = f.server.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "bad"})
	require.Error(t, err)
	h.HandleRPC(ctx, &stats.End{})
	require.Empty(t, f.server.slots)
}

// The same over a real gRPC server: every call's slot comes back when the
// call ends, whether it was answered, refused or cancelled.
func TestRedteam_SlotsComeBackOverGRPC(t *testing.T) {
	f := newFixture(t, 8)
	f.server.Limit(1)
	enc := app.MakeEncodingConfig()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.ForceServerCodec(codec.NewProtoCodec(enc.InterfaceRegistry).GRPCCodec()), grpc.StatsHandler(SlotStats()))
	txtypes.RegisterServiceServer(srv, f.server)
	go srv.Serve(lis) //nolint:errcheck // stopped below
	defer srv.Stop()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()
	c := txtypes.NewServiceClient(conn)
	for i := 0; i < 20; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		if i%3 == 2 {
			cancel()
		}
		q := "tx.height>=1"
		if i%3 == 1 {
			q = "nonsense"
		}
		_, _ = c.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: q})
		cancel()
	}
	require.Eventually(t, func() bool { return len(f.server.slots) == 0 }, 5*time.Second, 10*time.Millisecond)
	resp, err := c.GetTxsEvent(context.Background(), &txtypes.GetTxsEventRequest{Query: "tx.height>=1"})
	require.NoError(t, err)
	require.NotEmpty(t, resp.TxResponses)
}
