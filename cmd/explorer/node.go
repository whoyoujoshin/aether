package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	cometrpchttp "github.com/cometbft/cometbft/rpc/client/http"
	"google.golang.org/grpc"

	"github.com/whoyoujoshin/aether/wallet"
)

// How the explorer talks to its node.
//
// On 2026-12-20 Tokyo's main node stalled for six hours and the explorer
// held 2,952 connections to it: every page view opened one, nothing timed
// out, and each stayed open while the node didn't answer, filling the
// node's accept queues (4,096 on both gRPC and RPC). So RPC goes through
// one HTTP client with a deadline and a cap on connections, gRPC calls get
// a deadline (wallet's, which can't take one, are bounded as newWalletClient
// says), the service directory's reads have a time limit, and no more than
// maxNodeRequests API requests wait on the node at once; the rest are told
// it's busy.

// nodeCallTimeout bounds one call to the node (a gRPC call without its own
// deadline, or one RPC request). A variable for tests.
var nodeCallTimeout = 20 * time.Second

// deadlineInterceptor gives a gRPC call without a deadline nodeCallTimeout.
func deadlineInterceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, nodeCallTimeout)
		defer cancel()
	}
	return invoker(ctx, method, req, reply, cc, opts...)
}

// nodeDialOptions are the options for every gRPC connection to the node.
func nodeDialOptions() []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithTransportCredentials(wallet.GRPCCredentials(grpcEndpoint)),
		grpc.WithUnaryInterceptor(deadlineInterceptor),
	}
}

// newGRPC is a connection to the node; the caller closes it.
func newGRPC() (*grpc.ClientConn, error) {
	return grpc.NewClient(grpcEndpoint, nodeDialOptions()...)
}

// newWalletClient is a wallet client on the node; the caller closes it.
// wallet's reads take no context, so these calls carry no deadline of
// their own (adding a constructor with dial options to wallet would change
// aetherd's bytes, which links that package). They're bounded instead by
// withNodeLimit, by gRPC's own connect timeout when the node can't finish
// a connection (about 20 s), and, for the directory, by withinTimeout.
func newWalletClient() (*wallet.Client, error) {
	return wallet.NewClient(grpcEndpoint)
}

// directoryReadTimeout bounds one read the service directory makes.
var directoryReadTimeout = 60 * time.Second

// withinTimeout returns f's result, or an error once d has passed. f keeps
// running after that (wallet's reads can't be cancelled) and its result is
// dropped; the caller is free to try again.
func withinTimeout[T any](d time.Duration, f func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := f()
		ch <- result{v, err}
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-t.C:
		var zero T
		return zero, fmt.Errorf("the node didn't answer within %s", d)
	}
}

// maxNodeConnsPerHost caps the explorer's HTTP connections to one RPC
// endpoint (its node, or a counterparty chain's).
const maxNodeConnsPerHost = 32

// nodeHTTP is the one HTTP client for RPC: shared connections, a cap per
// host and a deadline on every request.
var nodeHTTP = &http.Client{
	Timeout: nodeCallTimeout,
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxConnsPerHost:       maxNodeConnsPerHost,
		MaxIdleConnsPerHost:   maxNodeConnsPerHost,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: nodeCallTimeout,
		DisableCompression:    true,
	},
}

// newRPC is a CometBFT RPC client on the node.
func newRPC() (*cometrpchttp.HTTP, error) {
	return newRPCAt(rpcEndpoint)
}

// newRPCAt is a CometBFT RPC client on endpoint, through nodeHTTP.
func newRPCAt(endpoint string) (*cometrpchttp.HTTP, error) {
	return cometrpchttp.NewWithClient(endpoint, "/websocket", nodeHTTP)
}

// maxNodeRequests is how many API requests may wait on the node at once;
// nodeBusyWait is how long one more waits for a turn before it's refused
// (a variable for tests).
const maxNodeRequests = 64

var nodeBusyWait = 2 * time.Second

var nodeRequests = make(chan struct{}, maxNodeRequests)

// withNodeLimit runs h only while fewer than maxNodeRequests API requests
// are running, and answers 503 when no turn comes within nodeBusyWait. A
// stalled node then costs at most maxNodeRequests waiting requests, each
// ended by nodeCallTimeout, not one more connection per visitor.
func withNodeLimit(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			h(w, r)
			return
		}
		t := time.NewTimer(nodeBusyWait)
		defer t.Stop()
		select {
		case nodeRequests <- struct{}{}:
		case <-t.C:
			logNodeBusy()
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusServiceUnavailable, errNodeBusy)
			return
		case <-r.Context().Done():
			return
		}
		defer func() { <-nodeRequests }()
		h(w, r)
	}
}

type nodeBusyError struct{}

func (nodeBusyError) Error() string {
	return "the explorer's node is busy or not answering; try again shortly"
}

var errNodeBusy error = nodeBusyError{}

// throttledLog logs at most once per interval, counting what it skipped.
type throttledLog struct {
	mu       sync.Mutex
	interval time.Duration
	last     time.Time
	skipped  int
}

func (t *throttledLog) printf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.last.IsZero() && time.Since(t.last) < t.interval {
		t.skipped++
		return
	}
	if t.skipped > 0 {
		format += " (and %d more since the last)"
		args = append(args, t.skipped)
	}
	log.Printf(format, args...)
	t.last, t.skipped = time.Now(), 0
}

var (
	nodeBusyLog  = &throttledLog{interval: time.Minute}
	directoryLog = &throttledLog{interval: time.Minute}
)

func logNodeBusy() {
	nodeBusyLog.printf("node busy: %d API requests already waiting on the node; answered 503", maxNodeRequests)
}

// warmDirectory reads the service directory once at start, so the first
// /openapi.json and /api/services after a restart don't wait on it.
func warmDirectory() {
	start := time.Now()
	listings, err := serviceDirectory().Listings(context.Background())
	if err != nil {
		directoryLog.printf("service directory: first read failed after %s: %v", time.Since(start).Round(time.Millisecond), err)
		return
	}
	log.Printf("service directory: %d listings read in %s", len(listings), time.Since(start).Round(time.Millisecond))
}
