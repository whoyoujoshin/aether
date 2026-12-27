// Command rpcfilter sits between a public proxy (Caddy) and a CometBFT
// node's RPC and refuses the methods named by -deny however they are
// asked for: as a URI path (/tx_search?...), in a JSON-RPC request posted
// to / (alone or in a batch), and as a message on /websocket. Everything
// else passes through unchanged.
//
// A path rule in Caddy stops only /tx_search and /block_search. The same
// search posted to / as {"method":"tx_search"} reaches the node, and a
// search over the whole history loads every match into memory before it
// pages (CometBFT v0.38's kv indexer). rpcfilter reads each request the
// way CometBFT reads it (the same request type and the same decoding), so
// what it lets through can't name a refused method to the node.
//
// abci_query is checked too. The tx service is on the app's query router
// (app.RegisterTxService), so abci_query with path
// /cosmos.tx.v1beta1.Service/GetTxsEvent runs the same search inside the
// node; the SDK's gRPC ABCIQuery refuses service paths, CometBFT's RPC
// doesn't. To read abci_query's path, and every other argument, exactly
// as the node does, each request is first run through a copy of
// CometBFT's own RPC handlers (RegisterRPCFuncs) whose functions have the
// node's signatures and only record what they were called with.
//
// Paths are an allowlist: CometBFT v0.38's routes, /, and the websocket
// endpoint. Anything else, and any path that isn't already clean or that
// carries escaped characters, is refused before it reaches the node.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	cmtbytes "github.com/cometbft/cometbft/libs/bytes"
	cmtlog "github.com/cometbft/cometbft/libs/log"

	server "github.com/cometbft/cometbft/rpc/jsonrpc/server"
	types "github.com/cometbft/cometbft/rpc/jsonrpc/types"
)

// cometRoutes are the URI routes of CometBFT v0.38's RPC (rpc/core/routes.go),
// without the websocket-only subscribe calls and without the unsafe routes,
// which a public node doesn't enable. A route added by a later CometBFT is
// refused until it is listed here.
var cometRoutes = []string{
	"health", "status", "net_info", "blockchain", "genesis", "genesis_chunked",
	"block", "block_by_hash", "block_results", "commit", "header", "header_by_hash",
	"check_tx", "tx", "tx_search", "block_search", "validators",
	"dump_consensus_state", "consensus_state", "consensus_params",
	"unconfirmed_txs", "num_unconfirmed_txs",
	"broadcast_tx_commit", "broadcast_tx_sync", "broadcast_tx_async",
	"abci_query", "abci_info", "broadcast_evidence",
}

type filter struct {
	shadow    *http.ServeMux
	denyPaths map[string]bool
	upstream  *url.URL
	proxy     *httputil.ReverseProxy
	deny      map[string]bool
	routes    map[string]bool
	maxBody   int64
	wsPath    string
	wsSlots   chan struct{}
	upgrader  websocket.Upgrader
	dialer    *websocket.Dialer
	logf      func(format string, args ...any)
}

// capture is what the shadow handlers saw for one request.
type capture struct {
	mu     sync.Mutex
	denied string
}

func (c *capture) set(what string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.denied == "" {
		c.denied = what
	}
}

type captureKey struct{}

func captured(ctx *types.Context) *capture {
	if ctx == nil || ctx.HTTPReq == nil {
		return nil
	}
	c, _ := ctx.HTTPReq.Context().Value(captureKey{}).(*capture)
	return c
}

var errShadow = errors.New("checked by rpcfilter")

// shadowFuncs have the signatures of CometBFT v0.38's TxSearch, BlockSearch
// and ABCIQuery (rpc/core), so CometBFT's server decodes their arguments
// exactly as it does for the node. They run nothing.
func (f *filter) shadowFuncs() map[string]*server.RPCFunc {
	return map[string]*server.RPCFunc{
		"tx_search": server.NewRPCFunc(func(ctx *types.Context, _ string, _ bool, _, _ *int, _ string) (*struct{}, error) {
			if c := captured(ctx); c != nil && f.deny["tx_search"] {
				c.set("tx_search")
			}
			return nil, errShadow
		}, "query,prove,page,per_page,order_by"),
		"block_search": server.NewRPCFunc(func(ctx *types.Context, _ string, _, _ *int, _ string) (*struct{}, error) {
			if c := captured(ctx); c != nil && f.deny["block_search"] {
				c.set("block_search")
			}
			return nil, errShadow
		}, "query,page,per_page,order_by"),
		"abci_query": server.NewRPCFunc(func(ctx *types.Context, path string, _ cmtbytes.HexBytes, _ int64, _ bool) (*struct{}, error) {
			if c := captured(ctx); c != nil && f.deniedABCIPath(path) {
				c.set("abci_query " + path)
			}
			return nil, errShadow
		}, "path,data,height,prove"),
	}
}

// deniedABCIPath compares without case, so a path that differs from a
// refused one only in case is refused too, though the router wouldn't
// route it.
func (f *filter) deniedABCIPath(p string) bool {
	return f.denyPaths[strings.ToLower(strings.TrimSpace(p))]
}

// shadowCheck runs a request through the shadow handlers and returns what
// it would have run that is refused, or "".
//
// CometBFT's handlers panic on some malformed calls (abci_query with no
// params: reflect.Call with too few arguments) and the node's server
// recovers, having run nothing. Here a panic refuses the request.
func (f *filter) shadowCheck(method, target string, body []byte) (denied string) {
	defer func() {
		if recover() != nil {
			denied = "malformed request"
		}
	}()
	c := &capture{}
	req, err := http.NewRequestWithContext(context.WithValue(context.Background(), captureKey{}, c),
		method, target, bytes.NewReader(body))
	if err != nil {
		return "unreadable request"
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	f.shadow.ServeHTTP(discard{}, req)
	return c.denied
}

type discard struct{}

func (discard) Header() http.Header         { return http.Header{} }
func (discard) Write(b []byte) (int, error) { return len(b), nil }
func (discard) WriteHeader(int)             {}

func newFilter(upstream string, deny []string, maxBody int64, wsPath string, maxWS int) (*filter, error) {
	return newFilterPaths(upstream, deny, []string{"/cosmos.tx.v1beta1.Service/GetTxsEvent"}, maxBody, wsPath, maxWS)
}

func newFilterPaths(upstream string, deny, denyPaths []string, maxBody int64, wsPath string, maxWS int) (*filter, error) {
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, fmt.Errorf("upstream: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("upstream must be http(s)://host:port, got %q", upstream)
	}
	if maxBody <= 0 {
		return nil, errors.New("max body must be positive")
	}
	if maxWS <= 0 {
		return nil, errors.New("max websockets must be positive")
	}
	f := &filter{
		upstream: u,
		proxy:    httputil.NewSingleHostReverseProxy(u),
		deny:     map[string]bool{},
		routes:   map[string]bool{},
		maxBody:  maxBody,
		wsPath:   wsPath,
		wsSlots:  make(chan struct{}, maxWS),
		upgrader: websocket.Upgrader{
			// CometBFT's own websocket manager accepts every origin.
			CheckOrigin:     func(*http.Request) bool { return true },
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
		},
		dialer: &websocket.Dialer{HandshakeTimeout: 10 * time.Second},
		logf:   log.Printf,
	}
	for _, m := range deny {
		if m = strings.TrimSpace(m); m != "" {
			f.deny[m] = true
		}
	}
	for _, r := range cometRoutes {
		f.routes[r] = true
	}
	f.denyPaths = map[string]bool{}
	for _, p := range denyPaths {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			f.denyPaths[p] = true
		}
	}
	f.shadow = http.NewServeMux()
	server.RegisterRPCFuncs(f.shadow, f.shadowFuncs(), cmtlog.NewNopLogger())
	return f, nil
}

func (f *filter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	// CometBFT's mux matches the decoded path, and redirects a path that
	// isn't clean. Neither has a legitimate use here: refuse both, so the
	// path checked is exactly the path the node routes.
	if r.URL.RawPath != "" || p == "" || path.Clean(p) != p {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	switch {
	case p == f.wsPath:
		f.serveWS(w, r)
	case p == "/":
		f.serveJSONRPC(w, r)
	default:
		name := p[1:]
		if f.deny[name] {
			f.refuseHTTP(w, types.RPCRequest{ID: types.JSONRPCIntID(-1), Method: name})
			return
		}
		if !f.routes[name] {
			http.NotFound(w, r)
			return
		}
		// URI routes take their arguments from the query; the node
		// ignores a body, so none is sent.
		if d := f.shadowCheck(http.MethodGet, r.URL.RequestURI(), nil); d != "" {
			f.refuseHTTP(w, types.RPCRequest{ID: types.JSONRPCIntID(-1), Method: d})
			return
		}
		r.Body = http.NoBody
		r.ContentLength = 0
		f.proxy.ServeHTTP(w, r)
	}
}

func (f *filter) serveJSONRPC(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, f.maxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "error reading request body", http.StatusBadRequest)
		return
	}
	if len(b) > 0 {
		reqs, err := decodeHTTPBody(b)
		if err != nil {
			// The node would answer the same parse error; answer it here
			// instead of sending it bytes we can't read.
			_ = server.WriteRPCResponseHTTPError(w, http.StatusInternalServerError,
				types.RPCParseError(fmt.Errorf("error unmarshaling request: %w", err)))
			return
		}
		for _, q := range reqs {
			if q.ID != nil && f.deny[q.Method] {
				f.refuseHTTP(w, q)
				return
			}
		}
		if d := f.shadowCheck(http.MethodPost, "/", b); d != "" {
			f.refuseHTTP(w, types.RPCRequest{ID: types.JSONRPCIntID(-1), Method: d})
			return
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	r.ContentLength = int64(len(b))
	r.Header.Set("Content-Length", fmt.Sprint(len(b)))
	f.proxy.ServeHTTP(w, r)
}

// decodeHTTPBody reads a JSON-RPC body exactly as CometBFT v0.38's
// makeJSONRPCHandler does: as a batch first, then as one request.
func decodeHTTPBody(b []byte) ([]types.RPCRequest, error) {
	var reqs []types.RPCRequest
	if err := json.Unmarshal(b, &reqs); err == nil {
		return reqs, nil
	}
	var req types.RPCRequest
	if err := json.Unmarshal(b, &req); err != nil {
		return nil, err
	}
	return []types.RPCRequest{req}, nil
}

// decodeWSMessage reads a websocket message exactly as CometBFT v0.38's
// readRoutine does: the first JSON value, by a decoder.
func decodeWSMessage(b []byte) (types.RPCRequest, error) {
	var req types.RPCRequest
	err := json.NewDecoder(bytes.NewReader(b)).Decode(&req)
	return req, err
}

// refusal answers req (whose ID the node would have answered) with an
// error naming the refused method.
func refusal(req types.RPCRequest) types.RPCResponse {
	return types.RPCInvalidRequestError(req.ID,
		fmt.Errorf("%s is not served on this endpoint; search a node of your own", req.Method))
}

func (f *filter) refuseHTTP(w http.ResponseWriter, req types.RPCRequest) {
	f.logf("refused %s", req.Method)
	_ = server.WriteRPCResponseHTTPError(w, http.StatusForbidden, refusal(req))
}

func (f *filter) serveWS(w http.ResponseWriter, r *http.Request) {
	select {
	case f.wsSlots <- struct{}{}:
		defer func() { <-f.wsSlots }()
	default:
		http.Error(w, "too many websocket connections", http.StatusServiceUnavailable)
		return
	}
	up := *f.upstream
	if up.Scheme == "https" {
		up.Scheme = "wss"
	} else {
		up.Scheme = "ws"
	}
	up.Path = f.wsPath
	up.RawQuery = ""
	upConn, resp, err := f.dialer.Dial(up.String(), nil)
	if err != nil {
		if resp != nil {
			resp.Body.Close()
		}
		http.Error(w, "upstream websocket unavailable", http.StatusBadGateway)
		return
	}
	defer upConn.Close()
	client, err := f.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade has answered the client
	}
	defer client.Close()
	client.SetReadLimit(f.maxBody)

	var clientMu sync.Mutex // the two pumps both write to the client
	writeClient := func(kind int, data []byte) error {
		clientMu.Lock()
		defer clientMu.Unlock()
		_ = client.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return client.WriteMessage(kind, data)
	}

	done := make(chan struct{}, 2)
	go func() { // node to client: unchanged
		defer func() { done <- struct{}{} }()
		for {
			kind, data, err := upConn.ReadMessage()
			if err != nil {
				return
			}
			if err := writeClient(kind, data); err != nil {
				return
			}
		}
	}()
	go func() { // client to node: each message checked
		defer func() { done <- struct{}{} }()
		for {
			kind, data, err := client.ReadMessage()
			if err != nil {
				return
			}
			if req, err := decodeWSMessage(data); err == nil && req.ID != nil {
				what := ""
				if f.deny[req.Method] {
					what = req.Method
				} else if one, err := json.Marshal(req); err != nil {
					what = "unreadable request"
				} else {
					// The node decodes a websocket call's arguments as it
					// does an HTTP one's (jsonParamsToArgs).
					what = f.shadowCheck(http.MethodPost, "/", one)
				}
				if what != "" {
					f.logf("refused %s (websocket)", what)
					out, _ := json.Marshal(refusal(types.RPCRequest{ID: req.ID, Method: what}))
					if err := writeClient(websocket.TextMessage, out); err != nil {
						return
					}
					continue
				}
			}
			// A message we can't decode can't be decoded by the node
			// either (same decoder); it answers a parse error.
			_ = upConn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := upConn.WriteMessage(kind, data); err != nil {
				return
			}
		}
	}()
	<-done
}

func main() {
	listen := flag.String("listen", "127.0.0.1:26780", "address to serve on (Caddy proxies the public RPC hostname here)")
	upstream := flag.String("upstream", "http://127.0.0.1:26757", "the CometBFT RPC this filter guards")
	deny := flag.String("deny", "tx_search,block_search", "comma-separated methods refused however they are asked for")
	denyPaths := flag.String("deny-abci-paths", "/cosmos.tx.v1beta1.Service/GetTxsEvent", "comma-separated abci_query paths refused (compared without case)")
	maxBody := flag.Int64("max-body", 1_000_000, "largest request body and websocket message, in bytes (CometBFT's default max_body_bytes)")
	wsPath := flag.String("ws-path", "/websocket", "the node's websocket endpoint")
	maxWS := flag.Int("max-websockets", 200, "websocket connections served at once")
	flag.Parse()

	f, err := newFilterPaths(*upstream, strings.Split(*deny, ","), strings.Split(*denyPaths, ","), *maxBody, *wsPath, *maxWS)
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{
		Addr:              *listen,
		Handler:           f,
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	log.Printf("rpcfilter: %s -> %s, refusing %s", *listen, *upstream, *deny)
	log.Fatal(srv.ListenAndServe())
}
