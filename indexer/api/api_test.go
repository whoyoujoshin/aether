package api

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/indexer/store"
	indexersync "github.com/whoyoujoshin/aether/indexer/sync"
)

func TestMain(m *testing.M) {
	app.SetAddressPrefixes()
	m.Run()
}

func testServer(t *testing.T) (*Server, store.Store, *Hub) {
	t.Helper()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "api.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	require.NoError(t, st.ApplyBlock(context.Background(), store.IndexedBlock{
		ChainID: "aether-rc-indexer",
		Block:   store.Block{Height: 1, Hash: "AA", Time: now, NumTxs: 1},
		Txs:     []store.Tx{{Hash: "TXPAY", Height: 1, Index: 0}},
		Payments: []store.Payment{{
			TxHash: "TXPAY", Height: 1, Timestamp: now,
			Payer: "aether1payer", Payee: "aether1payee", AmountUaeth: 900, Memo: "abcd", Scheme: "aether-memo",
		}},
		Jobs: []store.JobEvent{{
			JobID: "0123456789abcdef", EventType: "job_post", Actor: "aether1payer",
			Height: 1, TxHash: "TXPAY", Timestamp: now,
		}},
		Bonds: []store.BondUpdate{{
			Seller: "aether1seller", EscrowID: 4, BondUaeth: 1000, Status: "open", UpdatedHeight: 1,
		}},
	}))
	hub := NewHub()
	syncer := indexersync.New(st, nil, "aether-rc-indexer")
	srv := New(st, syncer, hub, "aether-rc-indexer")
	srv.Limit = NewLimiter(1000, 1000)
	return srv, st, hub
}

func TestAPIEndpoints(t *testing.T) {
	srv, _, _ := testServer(t)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	get := func(path string) (int, []byte) {
		t.Helper()
		res, err := http.Get(ts.URL + path)
		require.NoError(t, err)
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equal(t, "*", res.Header.Get("Access-Control-Allow-Origin"))
		return res.StatusCode, body
	}

	code, body := get("/healthz")
	require.Equal(t, 200, code)
	require.Contains(t, string(body), `"indexed_height":1`)
	require.Contains(t, string(body), `"chain_id":"aether-rc-indexer"`)

	code, body = get("/v1/stats")
	require.Equal(t, 200, code)
	require.Contains(t, string(body), `"payments":1`)

	code, body = get("/v1/payments?payer=aether1payer&payee=aether1payee&since=1&until=1&limit=10")
	require.Equal(t, 200, code)
	var page store.PaymentPage
	require.NoError(t, json.Unmarshal(body, &page))
	require.Len(t, page.Payments, 1)
	require.Equal(t, int64(900), page.Payments[0].AmountUaeth)

	code, body = get("/v1/payments?limit=9223372036854775807&offset=9223372036854775807")
	require.Equal(t, 200, code)
	require.NoError(t, json.Unmarshal(body, &page))
	require.Equal(t, 100, page.Limit)

	code, body = get("/v1/jobs/0123456789abcdef/history")
	require.Equal(t, 200, code)
	require.Contains(t, string(body), `"job_post"`)

	code, body = get("/v1/bonds/aether1seller")
	require.Equal(t, 200, code)
	require.Contains(t, string(body), `"bond_uaeth":1000`)

	code, body = get("/v1/rollups/daily")
	require.Equal(t, 200, code)
	require.Contains(t, string(body), `"day":"2026-12-21"`)

	res, err := http.Post(ts.URL+"/v1/stats", "application/json", strings.NewReader("{}"))
	require.NoError(t, err)
	res.Body.Close()
	require.Equal(t, http.StatusMethodNotAllowed, res.StatusCode)
}

func TestAPIRateLimit(t *testing.T) {
	srv, _, _ := testServer(t)
	srv.Limit = NewLimiter(1, 1)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	res, err := http.Get(ts.URL + "/v1/stats")
	require.NoError(t, err)
	res.Body.Close()
	require.Equal(t, 200, res.StatusCode)
	res, err = http.Get(ts.URL + "/v1/stats")
	require.NoError(t, err)
	res.Body.Close()
	require.Equal(t, http.StatusTooManyRequests, res.StatusCode)
}

func TestSSEStreamReceivesPublishedEvents(t *testing.T) {
	srv, _, hub := testServer(t)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/stream/events", nil)
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, "text/event-stream", res.Header.Get("Content-Type"))

	done := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(res.Body)
		var buf strings.Builder
		for sc.Scan() {
			buf.WriteString(sc.Text())
			buf.WriteByte('\n')
			if strings.Contains(buf.String(), `"type":"payment"`) {
				done <- buf.String()
				return
			}
		}
	}()

	time.Sleep(50 * time.Millisecond)
	hub.Publish(indexersync.Event{Type: "payment", Height: 2, TxHash: "LIVE", Timestamp: time.Now().UTC()})

	select {
	case got := <-done:
		require.Contains(t, got, "LIVE")
	case <-ctx.Done():
		t.Fatal("timed out waiting for SSE payment event")
	}
}
