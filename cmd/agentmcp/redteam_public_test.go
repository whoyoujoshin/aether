package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/a2a"
	"github.com/whoyoujoshin/aether/jobs"
)

// Security tests for the hosted read-only server (--http).

func redteamPost(t *testing.T, h http.Handler, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// One HTTP request must be one call: a JSON-RPC batch would run every
// call in it for one token of the caller's rate limit.
func TestRedteam_BatchIsNotManyCallsForOneToken(t *testing.T) {
	var ran atomic.Int64
	server := newPublicServer()
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/call" || method == "tools/list" {
				ran.Add(1)
			}
			return next(ctx, method, req)
		}
	})
	h := newPublicLimiter(60, 1, 8).limit(publicMux(server))
	var calls []string
	for i := 0; i < 200; i++ {
		calls = append(calls, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/list"}`, i+1))
	}
	w := redteamPost(t, h, "/mcp", "["+strings.Join(calls, ",")+"]", map[string]string{"X-Forwarded-For": "9.9.9.9"})
	require.LessOrEqual(t, ran.Load(), int64(1), "a batch of 200 ran %d calls for one rate-limit token (HTTP %d)", ran.Load(), w.Code)
	require.Equal(t, http.StatusBadRequest, w.Code)

	// A single call still works.
	h = newPublicLimiter(60, 1, 8).limit(publicMux(server))
	ran.Store(0)
	w = redteamPost(t, h, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, int64(1), ran.Load())
}

// A caller that owns an IPv6 /64 (every home line and every VPS does)
// must not get a fresh bucket per address in it.
func TestRedteam_IPv6PrefixSharesOneBucket(t *testing.T) {
	l := newPublicLimiter(60, 2, 0)
	h := l.limit(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	allowed := 0
	for i := 0; i < 50; i++ {
		w := redteamPost(t, h, "/mcp", "{}", map[string]string{"X-Forwarded-For": fmt.Sprintf("2001:db8:1:2::%x", i+1)})
		if w.Code == http.StatusOK {
			allowed++
		}
	}
	require.LessOrEqual(t, allowed, 2, "50 addresses of one /64 got %d requests through a burst of 2", allowed)

	// Another /64 is another caller, and IPv4 callers stay apart.
	require.Equal(t, http.StatusOK, redteamPost(t, h, "/mcp", "{}", map[string]string{"X-Forwarded-For": "2001:db8:1:3::1"}).Code)
	require.Equal(t, http.StatusOK, redteamPost(t, h, "/mcp", "{}", map[string]string{"X-Forwarded-For": "198.51.100.7"}).Code)
	require.Equal(t, http.StatusOK, redteamPost(t, h, "/mcp", "{}", map[string]string{"X-Forwarded-For": "198.51.100.8"}).Code)
}

// The limiter's own table must not grow with the number of callers
// without bound: each new address is a map entry kept for ten minutes.
func TestRedteam_LimiterTableIsBounded(t *testing.T) {
	l := newPublicLimiter(60, 2, 0)
	for i := 0; i < 3*publicMaxBuckets; i++ {
		l.allow(fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255))
	}
	l.mu.Lock()
	n := len(l.buckets)
	l.mu.Unlock()
	require.LessOrEqual(t, n, publicMaxBuckets+1, "the limiter kept %d buckets", n)
	// Past the cap new callers share one bucket: still limited.
	extra := 0
	for i := 0; i < 20; i++ {
		if l.allow(fmt.Sprintf("11.0.0.%d", i)) {
			extra++
		}
	}
	require.LessOrEqual(t, extra, 2)
}

// One caller must not be able to hold every in-flight slot: the cap is
// shared by all callers, so that would shut everyone else out.
func TestRedteam_OneCallerCannotHoldEverySlot(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	reached := map[string]int{}
	l := newPublicLimiter(6000, 1000, 8)
	h := l.limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached[r.Header.Get("X-Forwarded-For")]++
		mu.Unlock()
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "127.0.0.1:1"
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	do := func(xff string) int {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader("{}"))
		req.Header.Set("X-Forwarded-For", xff)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		res.Body.Close()
		return res.StatusCode
	}
	// The attacker opens as many as there are slots and keeps them open.
	for i := 0; i < 8; i++ {
		go do("203.0.113.5")
	}
	time.Sleep(500 * time.Millisecond)
	mu.Lock()
	held := reached["203.0.113.5"]
	mu.Unlock()
	require.LessOrEqual(t, held, publicPerCallerInFlight(8), "one caller holds %d of the 8 in-flight slots", held)
	// Another caller still gets a slot.
	got := make(chan int, 1)
	go func() { got <- do("198.51.100.1") }()
	select {
	case code := <-got:
		t.Fatalf("another caller was turned away with HTTP %d", code)
	case <-time.After(500 * time.Millisecond):
	}
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, reached["198.51.100.1"])
}

// A slow request body must not hold an in-flight slot while it trickles
// in: the slot is for the work, taken once the body has arrived.
func TestRedteam_SlowBodyHoldsNoSlot(t *testing.T) {
	l := newPublicLimiter(6000, 1000, 1)
	h := l.limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	slow := httptest.NewRequest(http.MethodPost, "/mcp", pr)
	slow.RemoteAddr = "127.0.0.1:1"
	slow.Header.Set("X-Forwarded-For", "203.0.113.5")
	go h.ServeHTTP(httptest.NewRecorder(), slow)
	_, _ = pw.Write([]byte(`{"jsonrpc":`)) // and then nothing
	time.Sleep(100 * time.Millisecond)

	w := redteamPost(t, h, "/mcp", "{}", map[string]string{"X-Forwarded-For": "198.51.100.1"})
	require.Equal(t, http.StatusOK, w.Code, "a request whose body never finished held the only slot")
}

// An oversized body is refused before any handler sees it.
func TestRedteam_OversizedBodyRefused(t *testing.T) {
	var reached atomic.Bool
	h := newPublicLimiter(0, 0, 4).limit(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached.Store(true) }))
	for _, path := range []string{"/mcp", "/a2a", "/.well-known/mcp.json"} {
		w := redteamPost(t, h, path, strings.Repeat("a", publicMaxBody+1), nil)
		require.Equal(t, http.StatusRequestEntityTooLarge, w.Code, path)
	}
	require.False(t, reached.Load())
}

// The task store keeps what callers sent for an hour; it must be
// bounded in bytes, not only in count (1,000 tasks of 64 KB each are
// 64 MB, and results add to it, on a process capped at 300 MB).
func TestRedteam_A2ATaskStoreBoundedInBytes(t *testing.T) {
	s := &a2aTasks{tasks: map[string]a2aKept{}}
	big := strings.Repeat("x", 60<<10)
	for i := 0; i < a2aMaxTasks; i++ {
		s.put(a2a.Task{ID: newA2AID(), History: []a2a.Message{{MessageID: "m", Parts: []a2a.Part{a2a.TextPart(big)}}}})
	}
	total := 0
	s.mu.Lock()
	for _, k := range s.tasks {
		bz, _ := json.Marshal(k.task)
		total += len(bz)
	}
	n, order := len(s.tasks), len(s.order)
	s.mu.Unlock()
	require.LessOrEqual(t, total, a2aMaxBytes, "the task store holds %d MB", total>>20)
	require.Equal(t, n, order)
	// The newest task is still there.
	last := a2a.Task{ID: "last"}
	s.put(last)
	_, ok := s.get("last")
	require.True(t, ok)
}

// The A2A skills are exactly the public MCP tools: no skill reaches a
// handler the MCP allowlist doesn't have.
func TestRedteam_A2ASkillsAreThePublicTools(t *testing.T) {
	var skills []string
	for k := range a2aSkills {
		skills = append(skills, k)
	}
	require.Equal(t, sortedCopy(publicToolNames), sortedCopy(skills))
	var card []string
	for _, s := range a2a.Skills {
		card = append(card, s.ID)
	}
	for _, id := range card {
		require.True(t, slices.Contains(publicToolNames, id), "the card lists %s", id)
	}
}

// tools/call for a wallet tool that exists in the binary, but not on
// the public server, is refused over HTTP; so is the same name as an
// A2A skill.
func TestRedteam_WalletToolsUnreachable(t *testing.T) {
	kr := t.TempDir() + "/keyring"
	prev := keyringDir
	keyringDir = kr
	t.Cleanup(func() { keyringDir = prev })
	h := publicMux(newPublicServer())
	for _, name := range []string{"send_aeth", "get_agent_address", "prove_identity", "create_escrow", "open_account", "start_mining", "job_inbox_private", "find_jobs\u0000", "GET_BALANCE"} {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": map[string]any{"to": "aether1x", "amount": "1 AETH", "nonce": "12345678"}}})
		w := redteamPost(t, h, "/mcp", string(body), nil)
		out := w.Body.String()
		require.NotContains(t, out, `"structuredContent"`, name)
		require.True(t, strings.Contains(out, "unknown tool") || strings.Contains(out, `"error"`) || w.Code >= 400, "%s: %d %s", name, w.Code, out)

		msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "SendMessage", "params": map[string]any{"message": map[string]any{"messageId": "m", "role": "ROLE_USER",
			"parts": []any{map[string]any{"data": map[string]any{"skill": name, "input": map[string]any{}}}}}}})
		w = redteamPost(t, h, "/a2a", string(msg), nil)
		require.Contains(t, w.Body.String(), string(a2a.StateRejected), name)
	}
	_, err := http.Dir(kr).Open("/")
	require.Error(t, err, "a keyring was created")
}

// Malformed input never takes the process down, on either endpoint.
func TestRedteam_MalformedInputNoPanic(t *testing.T) {
	prevDial := dialChain
	dialChain = func() (chain, error) { return nil, newError(codeNodeUnreachable, "no node in this test") }
	prevGRPC := grpcEndpoint
	grpcEndpoint = "127.0.0.1:1"
	t.Cleanup(func() { dialChain, grpcEndpoint = prevDial, prevGRPC })
	h := newPublicLimiter(0, 0, 0).limit(publicMux(newPublicServer()))

	deep := strings.Repeat("[", 20000) + strings.Repeat("]", 20000)
	args := []string{
		`null`, `{}`, `[]`, `"x"`, `1`, `{"address":null}`, `{"address":1}`, `{"address":["a"]}`, `{"address":"` + strings.Repeat("a", 5000) + `"}`,
		`{"limit":-1}`, `{"limit":-9223372036854775808}`, `{"limit":1e99}`, `{"limit":"5"}`, `{"limit":2147483648}`,
		`{"jobId":""}`, `{"jobId":"../../../../etc/passwd"}`, `{"jobId":"0000000000000000/../x"}`, `{"jobId":null}`,
		`{"hash":"` + strings.Repeat("F", 64) + `"}`, `{"hash":"../x"}`, `{"hash":"\u0000\r\n\r\nevent: x"}`,
		`{"receipt":null}`, `{"receipt":{}}`, `{"receipt":{"path":null,"index":-1,"treeSize":-1}}`, `{"receipt":{"path":["zz"],"index":18446744073709551615,"treeSize":1}}`,
		`{"receiptJson":"{\"receipt\":null}"}`, `{"receiptJson":"[[[[[[[[[["}`, `{"receiptJson":"null"}`, `{"receipt":{"hash":"` + strings.Repeat("0", 64) + `","leaf":"x","root":"y","txHash":"../a","height":-5}}`,
		`{"proof":""}`, `{"proof":"aid1"}`, `{"proof":"aid1` + strings.Repeat("A", 4000) + `","maxAgeSeconds":-1}`, `{"proof":"aid1!!!!","maxAgeSeconds":99999999}`,
		`{"query":"` + strings.Repeat("a ", 2000) + `","state":"all","limit":50}`, `{"state":"nope"}`, `{"maxPrice":"-1 AETH"}`, `{"maxPrice":"1e999 AETH"}`, `{"maxPrice":"99999999999999999999999999999999999999999999 USDC","orderBy":"trusted"}`,
		`{"name":"x","acceptsArbiter":"known","limit":-3}`, `{"name":"x","limit":101}`,
		`{"x":` + deep + `}`,
	}
	for _, tool := range publicToolNames {
		for _, a := range args {
			body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + a + `}}`
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("%s %s: panic: %v", tool, a[:min(len(a), 60)], r)
					}
				}()
				w := redteamPost(t, h, "/mcp", body, nil)
				require.Less(t, w.Code, 500, "%s %s", tool, a[:min(len(a), 60)])
				msg := `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m","role":"ROLE_USER","parts":[{"data":{"skill":"` + tool + `","input":` + a + `}}]}}}`
				w = redteamPost(t, h, "/a2a", msg, nil)
				require.Equal(t, http.StatusOK, w.Code)
				var resp map[string]any
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp), "%s %s: the A2A answer isn't one JSON object", tool, a[:min(len(a), 60)])
			}()
		}
	}
	// JSON-RPC envelopes.
	for _, body := range []string{
		``, `null`, `[]`, `[null]`, `{}`, `{"jsonrpc":"2.0"}`, `{"jsonrpc":"2.0","id":{},"method":"tools/call"}`, `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":null}`, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":[]}`, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":null}}`,
		`{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":null}`, `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"parts":[{}]}}}`,
		`{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"parts":[{"data":null}],"metadata":[1]}}}`,
		`{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"parts":[{"text":"job ` + strings.Repeat("a", 30000) + `"}]},"configuration":{"historyLength":-2147483648}}}`,
		`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"x","historyLength":-1}}`, `{"jsonrpc":"2.0","id":1,"method":"CancelTask","params":{}}`,
		`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"file:///etc/passwd"}}`, `{"jsonrpc":"2.0","id":1,"method":"completion/complete","params":{}}`,
		`{"jsonrpc":"2.0","id":1,"method":"logging/setLevel","params":{"level":"debug"}}`, `{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"x"}}`,
		deep,
	} {
		for _, path := range []string{"/mcp", "/a2a"} {
			w := redteamPost(t, h, path, body, nil)
			require.Less(t, w.Code, 500, "%s %s", path, body[:min(len(body), 60)])
			require.NotContains(t, w.Body.String(), "root:x:", path)
		}
	}
}

// A job post whose spec the host doesn't have must not cost one request
// to the host on every later call: anyone can post such jobs for a fee
// of 41 uaeth each, and find_jobs walks the whole board.
func TestRedteam_MissingSpecIsNotRefetchedEveryCall(t *testing.T) {
	var hits atomic.Int64
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(host.Close)
	prev := jobBoardURL
	jobBoardURL = host.URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prev })

	hash := jobs.Hash([]byte("a spec nobody uploaded"))
	for i := 0; i < 25; i++ {
		require.Nil(t, jobSpec(context.Background(), hash))
	}
	require.LessOrEqual(t, hits.Load(), int64(1), "25 reads of one missing spec made %d requests to the job board host", hits.Load())

	hits.Store(0)
	about := jobs.Hash([]byte("an about text nobody uploaded"))
	for i := 0; i < 25; i++ {
		a, err := aboutText(about)
		require.NoError(t, err)
		require.Nil(t, a)
	}
	require.LessOrEqual(t, hits.Load(), int64(1), "25 reads of one missing about text made %d requests to the job board host", hits.Load())
}

// Every tool call on the public server runs under a deadline.
func TestRedteam_PublicCallsHaveADeadline(t *testing.T) {
	var had bool
	h := publicCallDeadline(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		_, had = ctx.Deadline()
		return nil, nil
	})
	_, _ = h(context.Background(), "tools/call", nil)
	require.True(t, had)
}

// What the public server tells callers must not name the host's own
// loopback services: the job board is read at 127.0.0.1 there.
func TestRedteam_PublicJobURLsAreNotLoopback(t *testing.T) {
	prev, prevChain := jobBoardURL, chainID
	t.Cleanup(func() { jobBoardURL, chainID = prev, prevChain })
	hash := strings.Repeat("ab", 32)
	jobBoardURL, chainID = "http://127.0.0.1:8404/jobs", "aether-1"
	require.Equal(t, "https://explorer.aethchain.org/jobs/blobs/"+hash, publicBlobURL(hash))
	jobBoardURL = "http://localhost:8404/jobs"
	require.NotContains(t, publicBlobURL(hash), "localhost")
	jobBoardURL = "http://10.0.0.5:8404/jobs"
	require.NotContains(t, publicBlobURL(hash), "10.0.0.5")
	jobBoardURL = "https://jobs.example.org/jobs"
	require.Equal(t, "https://jobs.example.org/jobs/blobs/"+hash, publicBlobURL(hash))
	jobBoardURL, chainID = "http://127.0.0.1:8404/jobs", "aether-rc-dev"
	require.Empty(t, publicBlobURL(hash))
}
