package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	cmtbytes "github.com/cometbft/cometbft/libs/bytes"
	"github.com/cometbft/cometbft/libs/log"
	server "github.com/cometbft/cometbft/rpc/jsonrpc/server"
	types "github.com/cometbft/cometbft/rpc/jsonrpc/types"
)

type answer struct {
	Method string `json:"method"`
}

// node is a real CometBFT JSON-RPC server (the same mux, handlers and
// websocket manager as aetherd's RPC) whose functions count their calls.
type node struct {
	mu    sync.Mutex
	calls map[string]int
	srv   *httptest.Server
}

func (n *node) count(m string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.calls[m]
}

func (n *node) searches() int {
	return n.count("tx_search") + n.count("block_search") + n.count("abci_search")
}

func (n *node) reset() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = map[string]int{}
}

func newNode(t *testing.T) *node {
	t.Helper()
	n := startNode()
	t.Cleanup(n.srv.Close)
	return n
}

func startNode() *node {
	n := &node{calls: map[string]int{}}
	called := func(m string) {
		n.mu.Lock()
		n.calls[m]++
		n.mu.Unlock()
	}
	noArgs := func(m string) *server.RPCFunc {
		return server.NewRPCFunc(func(*types.Context) (*answer, error) { called(m); return &answer{m}, nil }, "")
	}
	search := func(m string) *server.RPCFunc {
		return server.NewRPCFunc(func(_ *types.Context, query string) (*answer, error) { called(m); return &answer{m}, nil }, "query")
	}
	// abci_query as the node has it; the app's router routes a path
	// exactly, so only the exact path runs the search.
	abci := server.NewRPCFunc(func(_ *types.Context, path string, _ cmtbytes.HexBytes, _ int64, _ bool) (*answer, error) {
		if path == "/cosmos.tx.v1beta1.Service/GetTxsEvent" {
			called("abci_search")
		} else {
			called("abci_query")
		}
		return &answer{"abci_query"}, nil
	}, "path,data,height,prove")
	funcs := map[string]*server.RPCFunc{
		"abci_query":   abci,
		"status":       noArgs("status"),
		"health":       noArgs("health"),
		"tx_search":    search("tx_search"),
		"block_search": search("block_search"),
	}
	mux := http.NewServeMux()
	server.RegisterRPCFuncs(mux, funcs, log.NewNopLogger())
	wm := server.NewWebsocketManager(funcs)
	wm.SetLogger(log.NewNopLogger())
	mux.HandleFunc("/websocket", wm.WebsocketHandler)
	n.srv = httptest.NewServer(mux)
	return n
}

func newFront(t *testing.T, n *node) *httptest.Server {
	t.Helper()
	f, err := newFilter(n.srv.URL, []string{"tx_search", "block_search"}, 1_000_000, "/websocket", 4)
	require.NoError(t, err)
	f.logf = func(string, ...any) {}
	front := httptest.NewServer(f)
	t.Cleanup(front.Close)
	return front
}

func post(t *testing.T, base, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(base+"/", "application/json", strings.NewReader(body))
	require.NoError(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func get(t *testing.T, base, p string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base, nil)
	require.NoError(t, err)
	req.URL.Opaque = p // send the path exactly as written
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	return resp.StatusCode
}

// Bodies that make the node run a search when posted to it directly.
var searchBodies = map[string]string{
	"single":                     `{"jsonrpc":"2.0","id":1,"method":"tx_search","params":{"query":"tx.height>0"}}`,
	"block search":               `{"jsonrpc":"2.0","id":1,"method":"block_search","params":{"query":"block.height>0"}}`,
	"in a batch":                 `[{"jsonrpc":"2.0","id":1,"method":"status","params":{}},{"jsonrpc":"2.0","id":2,"method":"tx_search","params":{"query":"tx.height>0"}}]`,
	"upper-case key":             `{"jsonrpc":"2.0","id":1,"METHOD":"tx_search","params":{"query":"tx.height>0"}}`,
	"duplicate key":              `{"jsonrpc":"2.0","id":1,"method":"status","method":"tx_search","params":{"query":"tx.height>0"}}`,
	"string id":                  `{"jsonrpc":"2.0","id":"x","method":"tx_search","params":["tx.height>0"]}`,
	"escaped name":               `{"jsonrpc":"2.0","id":1,"method":"tx\u005fsearch","params":{"query":"tx.height>0"}}`,
	"abci_query, map params":     `{"jsonrpc":"2.0","id":1,"method":"abci_query","params":{"path":"/cosmos.tx.v1beta1.Service/GetTxsEvent","data":"0A00"}}`,
	"abci_query, array params":   `{"jsonrpc":"2.0","id":1,"method":"abci_query","params":["/cosmos.tx.v1beta1.Service/GetTxsEvent","0A00","0",false]}`,
	"abci_query, escaped path":   `{"jsonrpc":"2.0","id":1,"method":"abci_query","params":{"path":"\u002fcosmos.tx.v1beta1.Service\u002fGetTxsEvent"}}`,
	"abci_query, duplicate path": `{"jsonrpc":"2.0","id":1,"method":"abci_query","params":{"path":"/store/bank/key","path":"/cosmos.tx.v1beta1.Service/GetTxsEvent"}}`,
	"abci_query in a batch":      `[{"jsonrpc":"2.0","id":1,"method":"health"},{"jsonrpc":"2.0","id":2,"method":"abci_query","params":{"path":"/cosmos.tx.v1beta1.Service/GetTxsEvent"}}]`,
	"padded with space":          " \n\t" + `{"jsonrpc":"2.0","id":1,"method":"tx_search","params":{"query":"tx.height>0"}}` + " \n",
}

func TestEverySearchBodyReachesTheNodeWithoutTheFilter(t *testing.T) {
	n := newNode(t)
	for name, body := range searchBodies {
		n.reset()
		code, out := post(t, n.srv.URL, body)
		require.Equal(t, http.StatusOK, code, name)
		require.Equal(t, 1, n.searches(), "%s: %s", name, out)
	}
}

func TestTheFilterRefusesEverySearchBody(t *testing.T) {
	n := newNode(t)
	front := newFront(t, n)
	for name, body := range searchBodies {
		n.reset()
		code, out := post(t, front.URL, body)
		require.Equal(t, http.StatusForbidden, code, "%s: %s", name, out)
		require.Contains(t, out, "not served on this endpoint", name)
		require.Zero(t, n.searches()+n.count("status")+n.count("health"), name)
	}
}

func TestOtherRequestsPassUnchanged(t *testing.T) {
	n := newNode(t)
	front := newFront(t, n)

	code, out := post(t, front.URL, `{"jsonrpc":"2.0","id":7,"method":"status","params":{}}`)
	require.Equal(t, http.StatusOK, code)
	direct, _ := post(t, n.srv.URL, `{"jsonrpc":"2.0","id":7,"method":"status","params":{}}`)
	require.Equal(t, http.StatusOK, direct)
	require.JSONEq(t, `{"jsonrpc":"2.0","id":7,"result":{"method":"status"}}`, out)

	code, _ = post(t, front.URL, `[{"jsonrpc":"2.0","id":1,"method":"status"},{"jsonrpc":"2.0","id":2,"method":"health"}]`)
	require.Equal(t, http.StatusOK, code)

	// A notification (no id) runs nothing on the node, so it passes.
	n.reset()
	code, _ = post(t, front.URL, `{"jsonrpc":"2.0","method":"tx_search","params":{"query":"tx.height>0"}}`)
	require.Less(t, code, 500)
	require.Zero(t, n.count("tx_search"))

	// An empty POST lists the endpoints, as the node does.
	code, _ = post(t, front.URL, "")
	require.Equal(t, http.StatusOK, code)

	// Other abci queries pass.
	n.reset()
	code, _ = post(t, front.URL, `{"jsonrpc":"2.0","id":3,"method":"abci_query","params":{"path":"/cosmos.bank.v1beta1.Query/Balance","data":"0A00"}}`)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, 1, n.count("abci_query"))
	require.Equal(t, http.StatusOK, get(t, front.URL, `/abci_query?path=%22/cosmos.bank.v1beta1.Query/Balance%22`))

	require.Equal(t, http.StatusOK, get(t, front.URL, "/status"))
	require.Equal(t, http.StatusOK, get(t, front.URL, "/health"))
}

func TestPathsAreAnAllowlist(t *testing.T) {
	n := newNode(t)
	front := newFront(t, n)
	for p, want := range map[string]int{
		"/tx_search?query=%22tx.height%3E0%22":       http.StatusForbidden,
		"/block_search?query=%22block.height%3E0%22": http.StatusForbidden,
		"//tx_search":           http.StatusBadRequest,
		"/./tx_search":          http.StatusBadRequest,
		"/x/../tx_search":       http.StatusBadRequest,
		"/tx_search/":           http.StatusBadRequest,
		"/tx%5Fsearch":          http.StatusBadRequest,
		"/TX_SEARCH":            http.StatusNotFound,
		"/unsafe_flush_mempool": http.StatusNotFound,
		"/debug/pprof/":         http.StatusBadRequest,
		"/debug/pprof":          http.StatusNotFound,
		`/abci_query?path=%22/cosmos.tx.v1beta1.Service/GetTxsEvent%22`:               http.StatusForbidden,
		`/abci_query?path=%22%5Cu002fcosmos.tx.v1beta1.Service/GetTxsEvent%22`:        http.StatusForbidden,
		`/abci_query?path=%22/cosmos.tx.v1beta1.Service/GetTxsEvent%22&path=%22/x%22`: http.StatusForbidden,
	} {
		n.reset()
		require.Equal(t, want, get(t, front.URL, p), p)
		require.Zero(t, n.searches(), p)
	}
}

func TestOversizedBodyRefused(t *testing.T) {
	n := newNode(t)
	front := newFront(t, n)
	big := `{"jsonrpc":"2.0","id":1,"method":"status","params":{"pad":"` + strings.Repeat("a", 1_000_001) + `"}}`
	code, _ := post(t, front.URL, big)
	require.Equal(t, http.StatusRequestEntityTooLarge, code)
	require.Zero(t, n.count("status"))
}

func wsDial(t *testing.T, base string) *websocket.Conn {
	t.Helper()
	c, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(base, "http")+"/websocket", nil)
	require.NoError(t, err)
	if resp != nil {
		resp.Body.Close()
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func wsCall(t *testing.T, c *websocket.Conn, msg string) types.RPCResponse {
	t.Helper()
	require.NoError(t, c.WriteMessage(websocket.TextMessage, []byte(msg)))
	require.NoError(t, c.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, data, err := c.ReadMessage()
	require.NoError(t, err)
	var r types.RPCResponse
	require.NoError(t, json.Unmarshal(data, &r), string(data))
	return r
}

func TestWebsocketSearchesRefusedOthersPass(t *testing.T) {
	n := newNode(t)

	// Without the filter the node runs a search sent on its websocket.
	direct := wsDial(t, n.srv.URL)
	r := wsCall(t, direct, `{"jsonrpc":"2.0","id":1,"METHOD":"tx_search","params":{"query":"tx.height>0"}}`)
	require.Nil(t, r.Error)
	require.Equal(t, 1, n.count("tx_search"))

	front := newFront(t, n)
	c := wsDial(t, front.URL)
	for _, msg := range []string{
		`{"jsonrpc":"2.0","id":2,"method":"tx_search","params":{"query":"tx.height>0"}}`,
		`{"jsonrpc":"2.0","id":3,"METHOD":"tx_search","params":{"query":"tx.height>0"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"block_search","params":{"query":"block.height>0"}} trailing`,
		`{"jsonrpc":"2.0","id":5,"method":"status","method":"tx_search","params":{"query":"tx.height>0"}}`,
		`{"jsonrpc":"2.0","id":6,"method":"abci_query","params":{"path":"/cosmos.tx.v1beta1.Service/GetTxsEvent"}}`,
		`{"jsonrpc":"2.0","id":7,"METHOD":"abci_query","PARAMS":["\u002fcosmos.tx.v1beta1.Service/GetTxsEvent","","0",false]}`,
	} {
		n.reset()
		r := wsCall(t, c, msg)
		require.NotNil(t, r.Error, msg)
		require.Contains(t, r.Error.Data, "not served on this endpoint", msg)
		require.Zero(t, n.searches(), msg)
	}
	r = wsCall(t, c, `{"jsonrpc":"2.0","id":9,"method":"status","params":{}}`)
	require.Nil(t, r.Error)
	require.Equal(t, 1, n.count("status"))
}

func TestWebsocketConnectionsAreCapped(t *testing.T) {
	n := newNode(t)
	front := newFront(t, n) // 4 slots
	for i := 0; i < 4; i++ {
		wsDial(t, front.URL)
	}
	_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(front.URL, "http")+"/websocket", nil)
	require.Error(t, err)
	require.NotNil(t, resp)
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	resp.Body.Close()
}

// FuzzNoSearchGetsThrough posts arbitrary bodies through the filter to a
// real CometBFT JSON-RPC server: whatever the body, the node never runs a
// refused method.
func FuzzNoSearchGetsThrough(f *testing.F) {
	for _, b := range searchBodies {
		f.Add([]byte(b))
	}
	f.Add([]byte(`[{"id":1,"method":"health"},{"id":{"x":1},"method":"tx_search"}]`))
	f.Add([]byte(`{"id":1.5,"method":"tx_search"}`))
	f.Add([]byte(`{"id":null,"method":"tx_search"}`))
	n := startNode()
	defer n.srv.Close()
	fl, _ := newFilter(n.srv.URL, []string{"tx_search", "block_search"}, 1_000_000, "/websocket", 4)
	fl.logf = func(string, ...any) {}
	front := httptest.NewServer(fl)
	defer front.Close()
	f.Fuzz(func(t *testing.T, body []byte) {
		resp, err := http.Post(front.URL+"/", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if c := n.count("tx_search") + n.count("block_search"); c != 0 {
			t.Fatalf("a search reached the node: %q", body)
		}
	})
}
