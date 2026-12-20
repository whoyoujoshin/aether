package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

func TestDeadlineInterceptor_BoundsCallsWithoutADeadline(t *testing.T) {
	var got time.Time
	var had bool
	invoker := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		got, had = ctx.Deadline()
		return nil
	}
	require.NoError(t, deadlineInterceptor(context.Background(), "/m", nil, nil, nil, invoker))
	require.True(t, had, "a call without a deadline gets one")
	require.WithinDuration(t, time.Now().Add(nodeCallTimeout), got, time.Second)

	mine, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	want, _ := mine.Deadline()
	require.NoError(t, deadlineInterceptor(mine, "/m", nil, nil, nil, invoker))
	require.Equal(t, want, got, "a caller's own deadline is kept")
}

// stalledNode accepts connections and never answers, as Tokyo's main node
// did on 2026-12-20. It reports the most connections open at once.
type stalledNode struct {
	ln       net.Listener
	open     atomic.Int64
	maxOpen  atomic.Int64
	accepted atomic.Int64
}

func newStalledNode(t *testing.T) *stalledNode {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	n := &stalledNode{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.accepted.Add(1)
			now := n.open.Add(1)
			for {
				m := n.maxOpen.Load()
				if now <= m || n.maxOpen.CompareAndSwap(m, now) {
					break
				}
			}
			go func() {
				buf := make([]byte, 4096)
				for {
					if _, err := c.Read(buf); err != nil { // until the client hangs up
						break
					}
				}
				c.Close()
				n.open.Add(-1)
			}()
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return n
}

// burst sends n requests to h at once and returns their status codes.
func burst(h http.HandlerFunc, n int) []int {
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h(rec, httptest.NewRequest(http.MethodGet, "/api/validators", nil))
			codes[i] = rec.Code
		}(i)
	}
	wg.Wait()
	return codes
}

func TestStalledNode_ExplorerHoldsBoundedConnections(t *testing.T) {
	node := newStalledNode(t)
	oldGRPC, oldTimeout, oldWait := grpcEndpoint, nodeCallTimeout, nodeBusyWait
	grpcEndpoint, nodeCallTimeout, nodeBusyWait = node.ln.Addr().String(), time.Second, 200*time.Millisecond
	t.Cleanup(func() { grpcEndpoint, nodeCallTimeout, nodeBusyWait = oldGRPC, oldTimeout, oldWait })

	const visitors = 200
	start := time.Now()
	codes := burst(withNodeLimit(handleValidators), visitors)
	elapsed := time.Since(start)

	busy, failed := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusServiceUnavailable:
			busy++
		case http.StatusBadGateway:
			failed++
		default:
			t.Fatalf("unexpected status %d", c)
		}
	}
	require.Equal(t, visitors, busy+failed)
	require.Positive(t, busy, "requests past the limit are told the node is busy")
	require.LessOrEqual(t, node.maxOpen.Load(), int64(maxNodeRequests),
		"the explorer never holds more than maxNodeRequests connections to a stalled node")
	require.Less(t, elapsed, 10*time.Second, "every request ends: the deadline cuts each call")
	require.Eventually(t, func() bool { return node.open.Load() == 0 }, 5*time.Second, 20*time.Millisecond,
		"every connection is closed once its request ends")
}

func TestStalledNode_WithoutTheLimitConnectionsPileUp(t *testing.T) {
	// The same burst straight at the handler: what the explorer did before.
	node := newStalledNode(t)
	oldGRPC, oldTimeout := grpcEndpoint, nodeCallTimeout
	grpcEndpoint, nodeCallTimeout = node.ln.Addr().String(), time.Second
	t.Cleanup(func() { grpcEndpoint, nodeCallTimeout = oldGRPC, oldTimeout })

	burst(handleValidators, 200)
	require.Greater(t, node.maxOpen.Load(), int64(maxNodeRequests),
		"without withNodeLimit each visitor holds its own connection")
}

func TestStalledRPC_SharedClientCapsConnectionsAndTimesOut(t *testing.T) {
	var open, maxOpen atomic.Int64
	release := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			now := open.Add(1)
			for {
				m := maxOpen.Load()
				if now <= m || maxOpen.CompareAndSwap(m, now) {
					break
				}
			}
		case http.StateClosed, http.StateHijacked:
			open.Add(-1)
		}
	}
	srv.Start()
	t.Cleanup(func() { close(release); srv.Close() })

	old := nodeHTTP.Timeout
	nodeHTTP.Timeout = time.Second
	t.Cleanup(func() { nodeHTTP.Timeout = old })

	var wg sync.WaitGroup
	var errs atomic.Int64
	// Read the server's count while every request is still waiting: once
	// the first ones time out, the client may dial again before the server
	// has seen the old connections close.
	var inFlight atomic.Int64
	sampled := make(chan struct{})
	time.AfterFunc(500*time.Millisecond, func() { inFlight.Store(maxOpen.Load()); close(sampled) })
	start := time.Now()
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := fetchLatestHeight(srv.URL); err != nil {
				errs.Add(1)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 100, errs.Load(), "a node that doesn't answer is an error, not a hang")
	require.Less(t, time.Since(start), 10*time.Second)
	<-sampled
	require.Positive(t, inFlight.Load())
	require.LessOrEqual(t, inFlight.Load(), int64(maxNodeConnsPerHost), "RPC connections to one host are capped")

	rpc, err := newRPCAt(srv.URL)
	require.NoError(t, err)
	_, err = rpc.Status(context.Background())
	require.Error(t, err, "CometBFT RPC clients go through the same capped, timed client")
}

func TestWithinTimeout_GivesUpOnAReadThatNeverEnds(t *testing.T) {
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	start := time.Now()
	_, err := withinTimeout(100*time.Millisecond, func() (int, error) {
		<-never
		return 1, nil
	})
	require.ErrorContains(t, err, "didn't answer within 100ms")
	require.Less(t, time.Since(start), 2*time.Second)

	v, err := withinTimeout(time.Second, func() (int, error) { return 7, nil })
	require.NoError(t, err)
	require.Equal(t, 7, v)
}

func TestNewRPCAt_ReadsAHealthyNode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		require.Equal(t, "status", req.Method)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"sync_info":{"latest_block_height":"42","latest_block_time":"2026-12-20T11:35:17Z"}}}`, req.ID)
	}))
	t.Cleanup(srv.Close)

	rpc, err := newRPCAt(srv.URL)
	require.NoError(t, err)
	st, err := rpc.Status(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 42, st.SyncInfo.LatestBlockHeight)
}
