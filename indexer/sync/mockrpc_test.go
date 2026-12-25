package sync

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/p2p"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/types/tx"
	gogoproto "github.com/cosmos/gogoproto/proto"

	"github.com/whoyoujoshin/aether/app"
)

func TestMain(m *testing.M) {
	app.SetAddressPrefixes()
	m.Run()
}

// mockChain is an in-memory chain served over CometBFT JSON-RPC.
// It records every method so tests can prove tx_search is never called.
type mockChain struct {
	mu      sync.Mutex
	chainID string
	blocks  map[int64]*cmttypes.Block
	results map[int64]*coretypes.ResultBlockResults
	methods []string
	failN   int
}

func newMockChain(chainID string) *mockChain {
	return &mockChain{
		chainID: chainID,
		blocks:  map[int64]*cmttypes.Block{},
		results: map[int64]*coretypes.ResultBlockResults{},
	}
}

func (m *mockChain) add(block *cmttypes.Block, res *coretypes.ResultBlockResults) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.blocks[block.Height] = block
	m.results[block.Height] = res
}

func (m *mockChain) tip() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var tip int64
	for h := range m.blocks {
		if h > tip {
			tip = h
		}
	}
	return tip
}

func (m *mockChain) called() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string{}, m.methods...)
}

func (m *mockChain) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	m.mu.Lock()
	m.methods = append(m.methods, req.Method)
	fail := m.failN > 0
	if fail {
		m.failN--
	}
	chainID := m.chainID
	m.mu.Unlock()
	if fail {
		writeRPCError(w, req.ID, "temporary failure")
		return
	}
	switch req.Method {
	case "status":
		tip := m.tip()
		var t time.Time
		m.mu.Lock()
		if b := m.blocks[tip]; b != nil {
			t = b.Time
		}
		m.mu.Unlock()
		writeRPC(w, req.ID, coretypes.ResultStatus{
			NodeInfo: p2p.DefaultNodeInfo{Network: chainID},
			SyncInfo: coretypes.SyncInfo{LatestBlockHeight: tip, LatestBlockTime: t},
		})
	case "block":
		h := heightParam(req.Params)
		m.mu.Lock()
		b := m.blocks[h]
		m.mu.Unlock()
		if b == nil {
			writeRPCError(w, req.ID, fmt.Sprintf("no block %d", h))
			return
		}
		writeRPC(w, req.ID, coretypes.ResultBlock{Block: b})
	case "block_results":
		h := heightParam(req.Params)
		m.mu.Lock()
		res := m.results[h]
		m.mu.Unlock()
		if res == nil {
			writeRPCError(w, req.ID, fmt.Sprintf("no results %d", h))
			return
		}
		writeRPC(w, req.ID, res)
	default:
		writeRPCError(w, req.ID, "method "+req.Method+" is not served")
	}
}

func heightParam(raw json.RawMessage) int64 {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) == nil {
		switch v := obj["height"].(type) {
		case float64:
			return int64(v)
		case string:
			n, _ := strconv.ParseInt(v, 10, 64)
			return n
		}
	}
	var arr []any
	if json.Unmarshal(raw, &arr) == nil && len(arr) > 0 {
		switch v := arr[0].(type) {
		case float64:
			return int64(v)
		case string:
			n, _ := strconv.ParseInt(v, 10, 64)
			return n
		}
	}
	return 0
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "application/json")
	bz, err := cmtjson.Marshal(result)
	if err != nil {
		writeRPCError(w, id, err.Error())
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": json.RawMessage(bz)})
}

func writeRPCError(w http.ResponseWriter, id json.RawMessage, msg string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": -32603, "message": msg},
	})
}

func startMock(t *testing.T, chain *mockChain) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(chain)
	t.Cleanup(srv.Close)
	return srv
}

func marshalTx(t *testing.T, memo, typeURL string) []byte {
	t.Helper()
	return marshalTxAt(t, memo, typeURL, 0)
}

func marshalTxAt(t *testing.T, memo, typeURL string, timeout uint64) []byte {
	t.Helper()
	body := tx.TxBody{Memo: memo, TimeoutHeight: timeout}
	if typeURL != "" {
		body.Messages = []*codectypes.Any{{TypeUrl: typeURL}}
	}
	bodyBz, err := gogoproto.Marshal(&body)
	if err != nil {
		t.Fatal(err)
	}
	raw := tx.TxRaw{BodyBytes: bodyBz}
	bz, err := gogoproto.Marshal(&raw)
	if err != nil {
		t.Fatal(err)
	}
	return bz
}

func makeBlock(chainID string, height int64, txs ...[]byte) *cmttypes.Block {
	cmtTxs := make([]cmttypes.Tx, len(txs))
	for i, txb := range txs {
		cmtTxs[i] = txb
	}
	b := cmttypes.MakeBlock(height, cmtTxs, nil, nil)
	b.ChainID = chainID
	b.Time = time.Date(2026, 12, 20, 0, 0, int(height), 0, time.UTC)
	b.ProposerAddress = []byte{0x01, 0x02}
	return b
}

func transferEvent(from, to, amount string) abci.Event {
	return abci.Event{Type: "transfer", Attributes: []abci.EventAttribute{
		{Key: "sender", Value: from},
		{Key: "recipient", Value: to},
		{Key: "amount", Value: amount},
	}}
}

func event(typ string, kv ...string) abci.Event {
	ev := abci.Event{Type: typ}
	for i := 0; i+1 < len(kv); i += 2 {
		ev.Attributes = append(ev.Attributes, abci.EventAttribute{Key: kv[i], Value: kv[i+1]})
	}
	return ev
}

func results(height int64, txEvents ...[]abci.Event) *coretypes.ResultBlockResults {
	out := &coretypes.ResultBlockResults{Height: height}
	for _, evs := range txEvents {
		out.TxsResults = append(out.TxsResults, &abci.ExecTxResult{Code: 0, Events: evs})
	}
	return out
}
