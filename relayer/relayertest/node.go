// Package relayertest serves a CometBFT RPC endpoint over one of
// ibc-go's in-process test chains, for tests of the relayer and of
// Helicase: real state, real proofs and real signed headers behind the
// same JSON-RPC a public node speaks, with hooks to make the node lie.
//
// It is test support only; nothing outside tests imports it.
package relayertest

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtbytes "github.com/cometbft/cometbft/libs/bytes"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	cmtlog "github.com/cometbft/cometbft/libs/log"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	rpcserver "github.com/cometbft/cometbft/rpc/jsonrpc/server"
	rpctypes "github.com/cometbft/cometbft/rpc/jsonrpc/types"
	cmttypes "github.com/cometbft/cometbft/types"

	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/client/tx"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	ibctesting "github.com/cosmos/ibc-go/v8/testing"

	"github.com/whoyoujoshin/aether/relayer"
)

// Block is what the node keeps of one block.
type Block struct {
	Txs     [][]byte
	Results []*abci.ExecTxResult
	Events  []abci.Event
}

type indexed struct {
	height int64
	index  uint32
	tx     []byte
	result abci.ExecTxResult
}

// Node is an RPC endpoint over Chain.
type Node struct {
	Chain *ibctesting.TestChain
	URL   string

	mu      sync.Mutex
	headers map[int64]*cmttypes.SignedHeader
	vals    map[int64]*cmttypes.ValidatorSet
	blocks  map[int64]*Block
	index   map[string]indexed // by tx hash, as CometBFT's index: the latest result wins
	calls   map[string]int

	// Raw, if set, may answer a JSON-RPC method itself: it returns the
	// raw JSON of the result. params is the request's params object.
	Raw func(method string, params map[string]json.RawMessage) (result string, ok bool)
	// Query, if set, may answer an abci_query itself.
	Query func(req *abci.RequestQuery) (*abci.ResponseQuery, bool)
	// Broadcast, if set, receives every broadcast transaction and
	// returns the CheckTx code to answer with.
	Broadcast func(tx []byte) uint32
}

// New serves chain over RPC until the test ends.
func New(t testing.TB, chain *ibctesting.TestChain) *Node {
	n := &Node{Chain: chain, headers: map[int64]*cmttypes.SignedHeader{}, vals: map[int64]*cmttypes.ValidatorSet{},
		blocks: map[int64]*Block{}, index: map[string]indexed{}, calls: map[string]int{}}
	chain.App.GetBaseApp().SetStreamingManager(storetypes.StreamingManager{ABCIListeners: []storetypes.ABCIListener{listener{n}}})

	mux := http.NewServeMux()
	rpcserver.RegisterRPCFuncs(mux, map[string]*rpcserver.RPCFunc{
		"abci_info":         rpcserver.NewRPCFunc(n.abciInfo, ""),
		"abci_query":        rpcserver.NewRPCFunc(n.abciQuery, "path,data,height,prove"),
		"commit":            rpcserver.NewRPCFunc(n.commit, "height"),
		"validators":        rpcserver.NewRPCFunc(n.validators, "height,page,per_page"),
		"tx_search":         rpcserver.NewRPCFunc(n.txSearch, "query,prove,page,per_page,order_by"),
		"tx":                rpcserver.NewRPCFunc(n.tx, "hash,prove"),
		"block_results":     rpcserver.NewRPCFunc(n.blockResults, "height"),
		"broadcast_tx_sync": rpcserver.NewRPCFunc(n.broadcast, "tx"),
	}, cmtlog.NewNopLogger())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage            `json:"id"`
			Method string                     `json:"method"`
			Params map[string]json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(body, &req)
		n.mu.Lock()
		n.calls[req.Method]++
		raw := n.Raw
		n.mu.Unlock()
		if raw != nil {
			if result, ok := raw(req.Method, req.Params); ok {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	n.URL = srv.URL
	return n
}

// JSON is v as CometBFT's RPC encodes it, for Raw.
func JSON(v any) string {
	bz, err := cmtjson.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(bz)
}

// Calls is how many times method was asked.
func (n *Node) Calls(method string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.calls[method]
}

// RelayerChain is a relayer.Chain reading this node, read-only, whose
// messages name the test chain's sender account as signer.
func (n *Node) RelayerChain(t testing.TB, name string) *relayer.Chain {
	c, err := relayer.NewReadOnlyChain(name, n.URL, n.Chain.ChainID, n.Chain.Codec, n.Chain.TxConfig)
	if err != nil {
		t.Fatal(err)
	}
	c.Bech32Prefix = "cosmos"
	c.FromAddr = n.Chain.SenderAccount.GetAddress()
	c.FromAddrStr = c.FromAddr.String()
	return c
}

// LoseIndex empties the transaction index, as on a node that pruned it
// or whose entries a later copy of the same transaction replaced. Blocks
// and their results stay.
func (n *Node) LoseIndex() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.index = map[string]indexed{}
}

// LoseIndexWhere drops the indexed transactions keep refuses.
func (n *Node) LoseIndexWhere(drop func(events []abci.Event) bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for k, e := range n.index {
		if drop(e.result.Events) {
			delete(n.index, k)
		}
	}
}

// Tip is the height of the last committed block.
func (n *Node) Tip() int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.sync()
}

type listener struct{ n *Node }

func (l listener) ListenFinalizeBlock(_ context.Context, req abci.RequestFinalizeBlock, res abci.ResponseFinalizeBlock) error {
	n := l.n
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sync() // the header of the block before
	n.blocks[req.Height] = &Block{Txs: req.Txs, Results: res.TxResults, Events: res.Events}
	for i, tx := range req.Txs {
		if i < len(res.TxResults) && res.TxResults[i] != nil {
			n.index[string(cmttypes.Tx(tx).Hash())] = indexed{height: req.Height, index: uint32(i), tx: tx, result: *res.TxResults[i]}
		}
	}
	return nil
}

func (listener) ListenCommit(context.Context, abci.ResponseCommit, []*storetypes.StoreKVPair) error {
	return nil
}

// sync records the chain's last header and returns its height.
func (n *Node) sync() int64 {
	h := n.Chain.LastHeader
	if h == nil || h.SignedHeader == nil {
		return 0
	}
	height := h.SignedHeader.Header.Height
	if _, ok := n.headers[height]; !ok {
		sh, err := cmttypes.SignedHeaderFromProto(h.SignedHeader)
		if err != nil {
			panic(err)
		}
		vals, err := cmttypes.ValidatorSetFromProto(h.ValidatorSet)
		if err != nil {
			panic(err)
		}
		n.headers[height], n.vals[height] = sh, vals
	}
	return height
}

func (n *Node) abciInfo(*rpctypes.Context) (*ctypes.ResultABCIInfo, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return &ctypes.ResultABCIInfo{Response: abci.ResponseInfo{LastBlockHeight: n.sync()}}, nil
}

func (n *Node) abciQuery(_ *rpctypes.Context, path string, data cmtbytes.HexBytes, height int64, prove bool) (*ctypes.ResultABCIQuery, error) {
	req := &abci.RequestQuery{Path: path, Data: data, Height: height, Prove: prove}
	n.mu.Lock()
	q := n.Query
	n.mu.Unlock()
	if q != nil {
		if res, ok := q(req); ok {
			return &ctypes.ResultABCIQuery{Response: *res}, nil
		}
	}
	// A node serves the tx service's Simulate on its query router; the
	// test chains don't register it.
	if path == "/cosmos.tx.v1beta1.Service/Simulate" {
		var sim txtypes.SimulateRequest
		if err := sim.Unmarshal(data); err != nil {
			return nil, err
		}
		gas, result, err := n.Chain.App.GetBaseApp().Simulate(sim.TxBytes)
		if err != nil {
			return &ctypes.ResultABCIQuery{Response: abci.ResponseQuery{Code: 1, Codespace: "sdk", Log: err.Error()}}, nil
		}
		bz, err := (&txtypes.SimulateResponse{GasInfo: &gas, Result: result}).Marshal()
		if err != nil {
			return nil, err
		}
		return &ctypes.ResultABCIQuery{Response: abci.ResponseQuery{Value: bz, Height: height}}, nil
	}
	res, err := n.Chain.App.Query(context.Background(), req)
	if err != nil {
		return nil, err
	}
	return &ctypes.ResultABCIQuery{Response: *res}, nil
}

func (n *Node) at(height *int64) int64 {
	tip := n.sync()
	if height == nil || *height == 0 {
		return tip
	}
	return *height
}

func (n *Node) commit(_ *rpctypes.Context, height *int64) (*ctypes.ResultCommit, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	h := n.at(height)
	sh, ok := n.headers[h]
	if !ok {
		return nil, fmt.Errorf("height %d is not available", h)
	}
	return &ctypes.ResultCommit{SignedHeader: *sh, CanonicalCommit: true}, nil
}

func (n *Node) validators(_ *rpctypes.Context, height *int64, page, perPage *int) (*ctypes.ResultValidators, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	h := n.at(height)
	vals, ok := n.vals[h]
	if !ok {
		// The test chains' sets don't change: the nearest one kept.
		var best int64 = -1
		for k := range n.vals {
			if best < 0 || abs(k-h) < abs(best-h) {
				best = k
			}
		}
		if best < 0 {
			return nil, fmt.Errorf("height %d is not available", h)
		}
		vals = n.vals[best]
	}
	p, pp := 1, 30
	if page != nil {
		p = *page
	}
	if perPage != nil {
		pp = *perPage
	}
	lo := (p - 1) * pp
	if lo > len(vals.Validators) {
		lo = len(vals.Validators)
	}
	hi := min(lo+pp, len(vals.Validators))
	return &ctypes.ResultValidators{BlockHeight: h, Validators: vals.Validators[lo:hi], Count: hi - lo, Total: len(vals.Validators)}, nil
}

func abs(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

type cond struct{ typ, key, value string }

func parseQuery(q string) ([]cond, error) {
	var out []cond
	for _, part := range strings.Split(q, " AND ") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			return nil, fmt.Errorf("unsupported query %q", q)
		}
		tk := strings.SplitN(kv[0], ".", 2)
		if len(tk) != 2 {
			return nil, fmt.Errorf("unsupported query %q", q)
		}
		out = append(out, cond{tk[0], tk[1], strings.Trim(kv[1], "'")})
	}
	return out, nil
}

func matches(events []abci.Event, conds []cond) bool {
	for _, c := range conds {
		found := false
		for _, ev := range events {
			if ev.Type != c.typ {
				continue
			}
			for _, a := range ev.Attributes {
				if a.Key == c.key && a.Value == c.value {
					found = true
				}
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (n *Node) txSearch(_ *rpctypes.Context, query string, _ bool, _, _ *int, orderBy string) (*ctypes.ResultTxSearch, error) {
	conds, err := parseQuery(query)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	var txs []*ctypes.ResultTx
	for hash, e := range n.index {
		if matches(e.result.Events, conds) {
			txs = append(txs, &ctypes.ResultTx{Hash: []byte(hash), Height: e.height, Index: e.index, TxResult: e.result, Tx: e.tx})
		}
	}
	sort.Slice(txs, func(i, j int) bool {
		if orderBy == "asc" {
			return txs[i].Height < txs[j].Height
		}
		return txs[i].Height > txs[j].Height
	})
	return &ctypes.ResultTxSearch{Txs: txs, TotalCount: len(txs)}, nil
}

func (n *Node) tx(_ *rpctypes.Context, hash []byte, _ bool) (*ctypes.ResultTx, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	e, ok := n.index[string(hash)]
	if !ok {
		return nil, fmt.Errorf("tx (%X) not found", hash)
	}
	return &ctypes.ResultTx{Hash: hash, Height: e.height, Index: e.index, TxResult: e.result, Tx: e.tx}, nil
}

func (n *Node) blockResults(_ *rpctypes.Context, height *int64) (*ctypes.ResultBlockResults, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	h := n.at(height)
	b, ok := n.blocks[h]
	if !ok {
		return nil, fmt.Errorf("height %d is not available", h)
	}
	return &ctypes.ResultBlockResults{Height: h, TxsResults: b.Results, FinalizeBlockEvents: b.Events}, nil
}

func (n *Node) broadcast(_ *rpctypes.Context, tx cmttypes.Tx) (*ctypes.ResultBroadcastTx, error) {
	n.mu.Lock()
	b := n.Broadcast
	n.mu.Unlock()
	var code uint32
	if b != nil {
		code = b(tx)
	}
	return &ctypes.ResultBroadcastTx{Hash: tx.Hash(), Code: code}, nil
}

// SigningChain is a relayer.Chain on this node that signs as the test
// chain's sender account: gas from simulation, a gas price of
// 0.025stake.
func (n *Node) SigningChain(t testing.TB, name string) *relayer.Chain {
	c := n.RelayerChain(t, name)
	kr := keyring.NewInMemory(n.Chain.Codec)
	if err := kr.ImportPrivKeyHex("relayer", hex.EncodeToString(n.Chain.SenderPrivKey.Bytes()), "secp256k1"); err != nil {
		t.Fatal(err)
	}
	c.ClientCtx = c.ClientCtx.WithKeyring(kr).WithFromName("relayer").WithFromAddress(c.FromAddr).
		WithAccountRetriever(authtypes.AccountRetriever{}).WithBroadcastMode("sync")
	c.Factory = tx.Factory{}.WithChainID(n.Chain.ChainID).WithKeybase(kr).WithFromName("relayer").WithTxConfig(n.Chain.TxConfig).
		WithAccountRetriever(authtypes.AccountRetriever{}).WithGasPrices("0.025stake").WithGasAdjustment(1.3).
		WithSimulateAndExecute(true).WithSignMode(signing.SignMode_SIGN_MODE_DIRECT)
	return c
}
