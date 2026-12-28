package erc8004

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testToken = "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
	testPayee = "0x224F319286af68cb958918CA423f6A7a76c77302"
)

// fakeChain is a JSON-RPC node with a block height, logs, and a cap on
// eth_getLogs ranges.
type fakeChain struct {
	mu       sync.Mutex
	latest   uint64
	maxRange uint64 // 0: none
	logs     []fakeLog
	down     bool
	calls    int
	getLogs  int
	ranges   [][2]uint64
}

type fakeLog struct {
	block  uint64
	from   string
	to     string
	amount int64
	token  string
}

func (f *fakeChain) add(block uint64, from string, amount int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs = append(f.logs, fakeLog{block: block, from: from, to: testPayee, amount: amount, token: testToken})
}

func topicAddr(a string) string { return "0x" + strings.Repeat("0", 24) + strings.ToLower(a[2:]) }

func payer(n int) string { return fmt.Sprintf("0x%040x", n) }

func (f *fakeChain) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64             `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls++
		reply := func(result any, rpcErr *rpcError) {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result, "error": rpcErr})
		}
		if f.down {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		switch req.Method {
		case "eth_blockNumber":
			reply(fmt.Sprintf("0x%x", f.latest), nil)
		case "eth_getLogs":
			f.getLogs++
			var filter struct {
				Address   string `json:"address"`
				FromBlock string `json:"fromBlock"`
				ToBlock   string `json:"toBlock"`
				Topics    []any  `json:"topics"`
			}
			_ = json.Unmarshal(req.Params[0], &filter)
			from, _ := hexBig(filter.FromBlock)
			to, _ := hexBig(filter.ToBlock)
			f.ranges = append(f.ranges, [2]uint64{from.Uint64(), to.Uint64()})
			if f.maxRange > 0 && to.Uint64()-from.Uint64()+1 > f.maxRange {
				reply(nil, &rpcError{Code: -32614, Message: "eth_getLogs is limited to a 10,000 range"})
				return
			}
			out := []map[string]any{}
			for i, l := range f.logs {
				if l.block < from.Uint64() || l.block > to.Uint64() || !strings.EqualFold(l.token, filter.Address) ||
					topicAddr(l.to) != filter.Topics[2] {
					continue
				}
				out = append(out, map[string]any{
					"address": l.token, "topics": []string{transferTopic, topicAddr(l.from), topicAddr(l.to)},
					"data":        fmt.Sprintf("0x%064x", l.amount),
					"blockNumber": fmt.Sprintf("0x%x", l.block), "transactionHash": fmt.Sprintf("0x%064x", i+1), "logIndex": "0x0",
				})
			}
			reply(out, nil)
		default:
			reply(nil, &rpcError{Code: -32601, Message: "no such method"})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeChain) counts() (calls, getLogs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.getLogs
}

func reader(srv *httptest.Server) *TransferReader {
	return &TransferReader{RPC: &RPC{URL: srv.URL}, Token: testToken, Window: 1000, Chunk: 400, Budget: 20}
}

func amounts(ts []Transfer) []int64 {
	out := []int64{}
	for _, t := range ts {
		out = append(out, t.Amount.Int64())
	}
	return out
}

func eq(a, b []int64) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

// The window is read in chunks, newest first, and comes back oldest first
// with only what's inside it.
func TestTransferReader_ReadsTheWindowInChunks(t *testing.T) {
	f := &fakeChain{latest: 5000}
	f.add(3999, payer(1), 1) // before the window (4001..5000)
	f.add(4001, payer(1), 2)
	f.add(4500, payer(2), 3)
	f.add(5000, payer(3), 4)
	r := reader(f.server(t))
	got, err := r.To(context.Background(), testPayee)
	if err != nil {
		t.Fatal(err)
	}
	if got.FromBlock != 4001 || got.ToBlock != 5000 || got.Partial {
		t.Fatalf("window %d..%d partial=%v", got.FromBlock, got.ToBlock, got.Partial)
	}
	if !eq(amounts(got.Transfers), []int64{2, 3, 4}) {
		t.Fatalf("transfers %v", amounts(got.Transfers))
	}
	if got.Transfers[0].From != payer(1) {
		t.Fatalf("from %s", got.Transfers[0].From)
	}
	if calls, logs := f.counts(); calls != 4 || logs != 3 { // 1 height + 400+400+200
		t.Fatalf("%d calls, %d eth_getLogs", calls, logs)
	}
	if f.ranges[0] != [2]uint64{4601, 5000} || f.ranges[2] != [2]uint64{4001, 4200} {
		t.Fatalf("ranges %v", f.ranges)
	}
}

// A node that refuses a range gets half of it, and the smaller chunk is
// remembered.
func TestTransferReader_HalvesARangeTheNodeRefuses(t *testing.T) {
	f := &fakeChain{latest: 5000, maxRange: 100}
	f.add(4002, payer(1), 7)
	f.add(4999, payer(2), 8)
	r := reader(f.server(t))
	r.Budget = 40
	got, err := r.To(context.Background(), testPayee)
	if err != nil {
		t.Fatal(err)
	}
	if got.Partial || !eq(amounts(got.Transfers), []int64{7, 8}) {
		t.Fatalf("partial=%v transfers %v", got.Partial, amounts(got.Transfers))
	}
	// 400 and 200 refused, then ten 100-block reads.
	if _, logs := f.counts(); logs != 12 {
		t.Fatalf("%d eth_getLogs, want 12", logs)
	}
	if r.chunkSize() != 100 {
		t.Fatalf("chunk %d", r.chunkSize())
	}
}

// A node that refuses every range is an error, not an endless halving.
func TestTransferReader_GivesUpBelowTheSmallestChunk(t *testing.T) {
	f := &fakeChain{latest: 5000, maxRange: 1}
	r := reader(f.server(t))
	if _, err := r.To(context.Background(), testPayee); err == nil || !strings.Contains(err.Error(), "refuses") {
		t.Fatalf("err = %v", err)
	}
	if calls, _ := f.counts(); calls > 8 {
		t.Fatalf("%d calls", calls)
	}
}

// The budget is hard: when it runs out the answer is the recent end of
// the window, marked partial, and the next refresh goes on from there.
func TestTransferReader_StopsAtTheBudget(t *testing.T) {
	f := &fakeChain{latest: 5000}
	f.add(4100, payer(1), 1)
	f.add(4900, payer(2), 2)
	r := reader(f.server(t))
	r.Chunk, r.Budget, r.TTL = 100, 4, time.Nanosecond
	got, err := r.To(context.Background(), testPayee)
	if err != nil {
		t.Fatal(err)
	}
	if calls, _ := f.counts(); calls != 4 {
		t.Fatalf("%d calls, budget 4", calls)
	}
	if !got.Partial || got.FromBlock != 4701 || got.ToBlock != 5000 || !eq(amounts(got.Transfers), []int64{2}) {
		t.Fatalf("%d..%d partial=%v %v", got.FromBlock, got.ToBlock, got.Partial, amounts(got.Transfers))
	}
	// Later refreshes reach further back, four requests at a time.
	for i := 0; i < 3 && got.Partial; i++ {
		time.Sleep(time.Millisecond)
		if got, err = r.To(context.Background(), testPayee); err != nil {
			t.Fatal(err)
		}
	}
	if got.Partial || got.FromBlock != 4001 || !eq(amounts(got.Transfers), []int64{1, 2}) {
		t.Fatalf("%d..%d partial=%v %v", got.FromBlock, got.ToBlock, got.Partial, amounts(got.Transfers))
	}
	if calls, _ := f.counts(); calls > 16 {
		t.Fatalf("%d calls over four refreshes", calls)
	}
}

// A fresh answer is served from the cache; a stale one reads only the new
// blocks and drops what left the window.
func TestTransferReader_CachesAndReadsOnlyNewBlocks(t *testing.T) {
	f := &fakeChain{latest: 5000}
	f.add(4050, payer(1), 1)
	f.add(4800, payer(2), 2)
	r := reader(f.server(t))
	r.TTL = time.Hour
	if _, err := r.To(context.Background(), testPayee); err != nil {
		t.Fatal(err)
	}
	before, _ := f.counts()
	for i := 0; i < 5; i++ {
		if _, err := r.To(context.Background(), strings.ToLower(testPayee)); err != nil {
			t.Fatal(err)
		}
	}
	if after, _ := f.counts(); after != before {
		t.Fatalf("cache made %d requests", after-before)
	}

	f.mu.Lock()
	f.latest = 5100
	f.ranges = nil
	f.mu.Unlock()
	f.add(5050, payer(3), 3)
	r.mu.Lock()
	r.entries[strings.ToLower(testPayee)].at = time.Now().Add(-2 * time.Hour)
	r.mu.Unlock()
	got, err := r.To(context.Background(), testPayee)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.ranges) != 1 || f.ranges[0] != [2]uint64{5001, 5100} {
		t.Fatalf("ranges %v", f.ranges)
	}
	// 4050 is now before the window (4101..5100).
	if got.FromBlock != 4101 || got.ToBlock != 5100 || !eq(amounts(got.Transfers), []int64{2, 3}) {
		t.Fatalf("%d..%d %v", got.FromBlock, got.ToBlock, amounts(got.Transfers))
	}
}

// A node that's down is an error, never an empty answer, and it isn't
// asked again for a minute.
func TestTransferReader_ANodeThatIsDownIsAnError(t *testing.T) {
	f := &fakeChain{latest: 5000, down: true}
	r := reader(f.server(t))
	if _, err := r.To(context.Background(), testPayee); err == nil {
		t.Fatal("no error")
	}
	if _, err := r.To(context.Background(), testPayee); err == nil {
		t.Fatal("no error")
	}
	if calls, _ := f.counts(); calls != 1 {
		t.Fatalf("%d calls", calls)
	}
	// Once it's back, and the minute has passed, the read succeeds.
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	r.mu.Lock()
	r.entries[strings.ToLower(testPayee)].errAt = time.Now().Add(-2 * time.Minute)
	r.mu.Unlock()
	if _, err := r.To(context.Background(), testPayee); err != nil {
		t.Fatal(err)
	}
}

// A caller that gives up gets ErrStillReading; the read finishes without
// it and the next caller has the answer.
func TestTransferReader_ACallerThatGivesUpDoesNotStopTheRead(t *testing.T) {
	f := &fakeChain{latest: 5000}
	f.add(4500, payer(1), 5)
	r := reader(f.server(t))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.To(ctx, testPayee); err != ErrStillReading {
		t.Fatalf("err = %v", err)
	}
	got, err := r.To(context.Background(), testPayee)
	if err != nil || !eq(amounts(got.Transfers), []int64{5}) {
		t.Fatalf("%v %v", err, got)
	}
	if calls, _ := f.counts(); calls != 4 {
		t.Fatalf("%d calls: the read ran more than once", calls)
	}
}

// Logs the node shouldn't have returned are dropped.
func TestTransfersTo_ChecksWhatTheNodeReturns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		good := map[string]any{"address": testToken, "topics": []string{transferTopic, topicAddr(payer(9)), topicAddr(testPayee)},
			"data": "0x05", "blockNumber": "0x10", "transactionHash": "0xAA", "logIndex": "0x1"}
		otherToken := map[string]any{"address": payer(77), "topics": good["topics"], "data": "0x05", "blockNumber": "0x10", "transactionHash": "0xbb", "logIndex": "0x2"}
		otherPayee := map[string]any{"address": testToken, "topics": []string{transferTopic, topicAddr(payer(9)), topicAddr(payer(8))}, "data": "0x05", "blockNumber": "0x10", "transactionHash": "0xcc", "logIndex": "0x3"}
		outside := map[string]any{"address": testToken, "topics": good["topics"], "data": "0x05", "blockNumber": "0x99", "transactionHash": "0xdd", "logIndex": "0x4"}
		removed := map[string]any{"address": testToken, "topics": good["topics"], "data": "0x05", "blockNumber": "0x10", "transactionHash": "0xee", "logIndex": "0x5", "removed": true}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": []any{otherToken, good, otherPayee, outside, removed}})
	}))
	defer srv.Close()
	got, err := (&RPC{URL: srv.URL}).TransfersTo(context.Background(), testToken, testPayee, 1, 0x20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].TxHash != "0xaa" || got[0].Amount.Cmp(big.NewInt(5)) != 0 || got[0].From != payer(9) {
		t.Fatalf("%+v", got)
	}
}

// At most MaxAddresses are followed.
func TestTransferReader_FollowsABoundedNumberOfAddresses(t *testing.T) {
	f := &fakeChain{latest: 5000}
	r := reader(f.server(t))
	r.MaxAddresses = 2
	for i := 1; i <= 2; i++ {
		if _, err := r.To(context.Background(), payer(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.To(context.Background(), payer(3)); err == nil {
		t.Fatal("a third address was followed")
	}
}
