package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/whoyoujoshin/aether/osmo"
)

// audit3 WAL-1: the minimum a Buy or Sell signs must be the one the user
// was shown, not one worked out from whatever the Osmosis REST node says
// at trade time.

// audit3Node is an Osmosis REST node whose swap estimates the test
// scripts, and which records every transaction it is sent.
type audit3Node struct {
	t   *testing.T
	mu  sync.Mutex
	cfg osmo.Config
	// buyEst and sellEst are the estimates served, one per call, the last
	// one repeating: what a buy's USDC gets in uaeth, what a sell's AETH
	// gets in micro USDC.
	buyEst, sellEst []string
	waitingAETH     string // AETH the Osmosis account holds
	swaps           []audit3Swap
	others          int
	events          map[string]string
}

type audit3Swap struct {
	inDenom, inAmount, outDenom, min string
}

func (n *audit3Node) next(list *[]string) string {
	v := (*list)[0]
	if len(*list) > 1 {
		*list = (*list)[1:]
	}
	return v
}

func (n *audit3Node) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/cosmos/auth/v1beta1/account_info/"):
		io.WriteString(w, `{"info":{"account_number":"42","sequence":"7"}}`)
	case strings.HasPrefix(p, "/cosmos/bank/v1beta1/balances/"):
		io.WriteString(w, `{"balances":[{"denom":"`+n.cfg.USDC+`","amount":"9000000"},{"denom":"uosmo","amount":"900000"},{"denom":"`+n.cfg.AETHDenom()+`","amount":"`+n.waitingAETH+`"}]}`)
	case strings.HasPrefix(p, "/osmosis/poolmanager/v1beta1/pools/"):
		io.WriteString(w, `{"pool":{"pool_params":{"swap_fee":"0.003"},"pool_assets":[`+
			`{"token":{"denom":"`+n.cfg.AETHDenom()+`","amount":"200000000"}},{"token":{"denom":"`+n.cfg.USDC+`","amount":"100000000"}}]}}`)
	case strings.Contains(p, "/estimate/single_pool_swap_exact_amount_in"):
		if r.URL.Query().Get("token_out_denom") == n.cfg.USDC {
			io.WriteString(w, `{"token_out_amount":"`+n.next(&n.sellEst)+`"}`)
		} else {
			io.WriteString(w, `{"token_out_amount":"`+n.next(&n.buyEst)+`"}`)
		}
	case p == "/osmosis/txfees/v1beta1/cur_eip_base_fee":
		io.WriteString(w, `{"base_fee":"0.0030"}`)
	case p == "/cosmos/tx/v1beta1/simulate":
		var req struct {
			TxBytes string `json:"tx_bytes"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		b, _ := base64.StdEncoding.DecodeString(req.TxBytes)
		if !strings.Contains(string(b), "MsgSwapExactAmountIn") {
			// Anything but a swap (the send home after a buy) stops here,
			// so a job ends without following a packet.
			w.WriteHeader(400)
			io.WriteString(w, `{"code":3,"message":"this test's node runs only swaps"}`)
			return
		}
		io.WriteString(w, `{"gas_info":{"gas_used":"150000"}}`)
	case p == "/cosmos/tx/v1beta1/txs" && r.Method == http.MethodPost:
		var req struct {
			TxBytes string `json:"tx_bytes"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		b, _ := base64.StdEncoding.DecodeString(req.TxBytes)
		hash := fmt.Sprintf("%064X", len(n.swaps)+n.others+1)
		sw, ok := audit3DecodeSwap(n.t, b)
		if !ok {
			n.others++
			n.events[hash] = `[]`
		} else {
			n.swaps = append(n.swaps, sw)
			n.events[hash] = `[{"type":"token_swapped","attributes":[{"key":"tokens_out","value":"` + sw.min + sw.outDenom + `"}]}]`
		}
		json.NewEncoder(w).Encode(map[string]any{"tx_response": map[string]any{"txhash": hash, "code": 0}})
	case strings.HasPrefix(p, "/cosmos/tx/v1beta1/txs/"):
		hash := strings.TrimPrefix(p, "/cosmos/tx/v1beta1/txs/")
		ev, ok := n.events[hash]
		if !ok {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, `{"tx_response":{"height":"100","txhash":"`+hash+`","code":0,"events":`+ev+`}}`)
	default:
		w.WriteHeader(404)
	}
}

// audit3DecodeSwap reads a broadcast transaction's MsgSwapExactAmountIn.
func audit3DecodeSwap(t *testing.T, txBytes []byte) (audit3Swap, bool) {
	var raw txtypes.TxRaw
	require.NoError(t, raw.Unmarshal(txBytes))
	var body txtypes.TxBody
	require.NoError(t, body.Unmarshal(raw.BodyBytes))
	require.Len(t, body.Messages, 1)
	if body.Messages[0].TypeUrl != "/osmosis.poolmanager.v1beta1.MsgSwapExactAmountIn" {
		return audit3Swap{}, false
	}
	var sw audit3Swap
	fields := func(b []byte, f func(num protowire.Number, v []byte)) {
		for len(b) > 0 {
			num, typ, n := protowire.ConsumeTag(b)
			require.Greater(t, n, 0)
			b = b[n:]
			if typ == protowire.BytesType {
				v, m := protowire.ConsumeBytes(b)
				require.Greater(t, m, 0)
				f(num, v)
				b = b[m:]
				continue
			}
			m := protowire.ConsumeFieldValue(num, typ, b)
			require.Greater(t, m, 0)
			b = b[m:]
		}
	}
	fields(body.Messages[0].Value, func(num protowire.Number, v []byte) {
		switch num {
		case 2: // route
			fields(v, func(num protowire.Number, v []byte) {
				if num == 2 {
					sw.outDenom = string(v)
				}
			})
		case 3: // token_in
			fields(v, func(num protowire.Number, v []byte) {
				if num == 1 {
					sw.inDenom = string(v)
				} else if num == 2 {
					sw.inAmount = string(v)
				}
			})
		case 4:
			sw.min = string(v)
		}
	})
	return sw, true
}

// audit3Wallet is an unlocked wallet with account "main" and an Osmosis
// account, reading Osmosis from node.
func audit3Wallet(t *testing.T) *audit3Node {
	t.Helper()
	encryptedWallet(t)
	origCfg, origChannel := osmoCfg, osmosisChannel
	osmosisChannel = "channel-0"
	osmoCfg = osmo.Mainnet()
	node := &audit3Node{t: t, cfg: osmoCfg, events: map[string]string{}, buyEst: []string{"4970000"}, sellEst: []string{"31000"}, waitingAETH: "5000000"}
	srv := httptest.NewServer(node)
	osmoCfg.REST = []string{srv.URL}
	t.Cleanup(func() {
		audit3Idle(t)
		srv.Close()
		osmoCfg, osmosisChannel = origCfg, origChannel
	})
	code, _ := call(t, handleUnlock, "POST", "/api/keyring/unlock", `{"password":"correct horse"}`)
	require.Equal(t, http.StatusOK, code)
	code, _ = call(t, handleCreateAccount, "POST", "/api/accounts/create", `{"name":"main"}`)
	require.Equal(t, http.StatusOK, code)
	code, out := call(t, handleOsmosisCreate, "POST", "/api/osmosis/create", "")
	require.Equal(t, http.StatusOK, code, out)
	return node
}

// audit3Idle waits until no buy or sell job is running.
func audit3Idle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		buyMu.Lock()
		busy := buyBusy
		buyMu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a buy or sell job is still running after 30 s")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (n *audit3Node) script(buy, sell []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if buy != nil {
		n.buyEst = buy
	}
	if sell != nil {
		n.sellEst = sell
	}
}

func (n *audit3Node) signedSwaps() []audit3Swap {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]audit3Swap(nil), n.swaps...)
}

// audit3Trade posts a buy or sell, waits for its job to end, and returns
// the HTTP status, the job's last state (nil if none started) and the
// swaps the node was sent because of it.
func audit3Trade(t *testing.T, n *audit3Node, h http.HandlerFunc, path, body string) (int, map[string]any, []audit3Swap) {
	t.Helper()
	before := len(n.signedSwaps())
	code, out := call(t, h, "POST", path, body)
	audit3Idle(t)
	var job map[string]any
	if id, _ := out["id"].(string); id != "" {
		_, job = call(t, handleOsmosisBuyStatus, "GET", "/api/osmosis/buy/status?id="+id, "")
	} else {
		job = out
	}
	return code, job, n.signedSwaps()[before:]
}

// The report's case: the window shows "at least 4.9203 AETH" for 2.5
// USDC; at trade time the node says 2.5 USDC buys 2 uaeth.
func TestAudit3_Buy_SignsTheMinimumTheUserWasShown(t *testing.T) {
	node := audit3Wallet(t)
	code, q := call(t, handleOsmosisQuote, "GET", "/api/osmosis/quote?usdc=2500000", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "4920300", q["min"], "what the window shows as the minimum")
	shown := q["min"].(string)
	if got, ok := q["minAeth"]; ok {
		require.Equal(t, shown, got, "the quote names the floor the buy request takes")
	}

	// The node lies from here on.
	node.script([]string{"2"}, nil)
	code, job, swaps := audit3Trade(t, node, handleOsmosisBuy, "/api/osmosis/buy", `{"usdc":"2500000","to":"main","minAeth":"`+shown+`"}`)
	for _, s := range swaps {
		t.Fatalf("the wallet signed a swap of 2.5 USDC with token_out_min_amount=%s uaeth; the user was shown at least %s uaeth", s.min, shown)
	}
	require.NotEqual(t, http.StatusOK, code, "refused at once: %v", job)
	require.Contains(t, fmt.Sprint(job["error"]), "nothing was signed")

	// The node is honest when the request arrives and lies a moment
	// later, inside the job: still nothing signed.
	node.script([]string{"4970000", "2"}, nil)
	code, job, swaps = audit3Trade(t, node, handleOsmosisBuy, "/api/osmosis/buy", `{"usdc":"2500000","to":"main","minAeth":"`+shown+`"}`)
	require.Equal(t, http.StatusOK, code, job)
	require.Empty(t, swaps, "signed under the floor inside the job")
	require.Equal(t, "failed", job["status"])
	require.Contains(t, fmt.Sprint(job["error"]), "nothing was signed")
}

// The pool moved a little against the user between quote and trade, but
// not below the floor: 99% of the fresh estimate would be under what was
// shown, so the floor itself is signed.
func TestAudit3_Buy_NeverSignsUnderTheFloor(t *testing.T) {
	node := audit3Wallet(t)
	const shown = "4920300"
	node.script([]string{"4930000"}, nil) // 1% under it is 4,880,700
	_, job, swaps := audit3Trade(t, node, handleOsmosisBuy, "/api/osmosis/buy", `{"usdc":"2500000","to":"main","minAeth":"`+shown+`"}`)
	require.Len(t, swaps, 1, job)
	if swaps[0].min != shown {
		t.Fatalf("the wallet signed token_out_min_amount=%s uaeth; the user was shown at least %s uaeth", swaps[0].min, shown)
	}
	require.Equal(t, "2500000", swaps[0].inAmount)
	require.Equal(t, node.cfg.AETHDenom(), swaps[0].outDenom)

	// The pool moved the user's way: the tighter minimum is signed.
	node.script([]string{"6000000"}, nil)
	_, job, swaps = audit3Trade(t, node, handleOsmosisBuy, "/api/osmosis/buy", `{"usdc":"2500000","to":"main","minAeth":"`+shown+`"}`)
	require.Len(t, swaps, 1, job)
	require.Equal(t, "5940000", swaps[0].min)
}

// A request that doesn't carry a usable floor signs nothing: there is no
// falling back to the node's own estimate.
func TestAudit3_Buy_RefusesWithoutAFloor(t *testing.T) {
	node := audit3Wallet(t)
	for _, body := range []string{
		`{"usdc":"2500000","to":"main"}`,
		`{"usdc":"2500000","to":"main","minAeth":""}`,
		`{"usdc":"2500000","to":"main","minAeth":"0"}`,
		`{"usdc":"2500000","to":"main","minAeth":"000"}`,
		`{"usdc":"2500000","to":"main","minAeth":"-4920300"}`,
		`{"usdc":"2500000","to":"main","minAeth":"4.9203"}`,
		`{"usdc":"2500000","to":"main","minAeth":"0x10"}`,
		`{"usdc":"2500000","to":"main","minAeth":"1e6"}`,
		`{"usdc":"2500000","to":"main","minAeth":" 4920300"}`,
		`{"usdc":"2500000","to":"main","minAeth":"lots"}`,
		`{"usdc":"2500000","to":"main","minAeth":4920300}`,
		`{"usdc":"2500000","to":"main","minAeth":null}`,
		`{"usdc":"2500000","to":"main","minAeth":"` + strings.Repeat("9", 60) + `"}`,
	} {
		code, job, swaps := audit3Trade(t, node, handleOsmosisBuy, "/api/osmosis/buy", body)
		for _, s := range swaps {
			t.Fatalf("%s: the wallet signed a swap with token_out_min_amount=%s uaeth, taken from the node: the request named no usable minimum", body, s.min)
		}
		require.Equal(t, http.StatusBadRequest, code, "%s: %v", body, job)
	}
	// A floor far above anything the pool pays: refused, nothing signed.
	code, job, swaps := audit3Trade(t, node, handleOsmosisBuy, "/api/osmosis/buy", `{"usdc":"2500000","to":"main","minAeth":"999999999999999999999999"}`)
	require.Empty(t, swaps)
	require.Equal(t, http.StatusConflict, code, job)
}

// Sell: the same floor, on the path that sells AETH already waiting in
// the Osmosis account (the one a test can run without an Aether node; the
// path that first sends AETH over shares everything after the transfer).
func TestAudit3_Sell_SignsTheMinimumTheUserWasShown(t *testing.T) {
	node := audit3Wallet(t)
	code, q := call(t, handleOsmosisQuote, "GET", "/api/osmosis/quote?aeth=5000000", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "30690", q["min"])
	shown := q["min"].(string)

	node.script(nil, []string{"3"})
	code, job, swaps := audit3Trade(t, node, handleOsmosisSell, "/api/osmosis/sell", `{"waiting":true,"aeth":"5000000","minUsdc":"`+shown+`"}`)
	for _, s := range swaps {
		t.Fatalf("the wallet signed a sale of 5 AETH with token_out_min_amount=%s (millionths of a USDC); the user was shown at least %s", s.min, shown)
	}
	require.Equal(t, http.StatusConflict, code, job)

	// Honest at the request, lying inside the job.
	node.script(nil, []string{"31000", "3"})
	code, job, swaps = audit3Trade(t, node, handleOsmosisSell, "/api/osmosis/sell", `{"waiting":true,"aeth":"5000000","minUsdc":"`+shown+`"}`)
	require.Equal(t, http.StatusOK, code, job)
	require.Empty(t, swaps)
	require.Equal(t, "failed", job["status"])

	// A little worse than quoted, above the floor: the floor is signed.
	node.script(nil, []string{"30800"})
	_, job, swaps = audit3Trade(t, node, handleOsmosisSell, "/api/osmosis/sell", `{"waiting":true,"aeth":"5000000","minUsdc":"`+shown+`"}`)
	require.Len(t, swaps, 1, job)
	require.Equal(t, shown, swaps[0].min)
	require.Equal(t, "5000000", swaps[0].inAmount)
	require.Equal(t, node.cfg.USDC, swaps[0].outDenom)
	require.Equal(t, "sold", job["status"])
}

// "Sell waiting AETH" used to take no amount and no minimum at all.
func TestAudit3_SellWaiting_NeedsAnAmountAndAFloor(t *testing.T) {
	node := audit3Wallet(t)
	for _, body := range []string{
		`{"waiting":true}`,
		`{"waiting":true,"aeth":"5000000"}`,
		`{"waiting":true,"minUsdc":"30690"}`,
		`{"waiting":true,"aeth":"5000000","minUsdc":"0"}`,
		`{"waiting":true,"aeth":"5000000","minUsdc":"-1"}`,
		`{"waiting":true,"aeth":"5000000","minUsdc":"30690.5"}`,
		`{"aeth":"5000000","from":"main"}`,
		`{"aeth":"5000000","from":"main","minUsdc":"abc"}`,
	} {
		code, job, swaps := audit3Trade(t, node, handleOsmosisSell, "/api/osmosis/sell", body)
		for _, s := range swaps {
			t.Fatalf("%s: the wallet signed a sale with token_out_min_amount=%s, taken from the node: the request named no usable minimum", body, s.min)
		}
		require.Equal(t, http.StatusBadRequest, code, "%s: %v", body, job)
	}
	// More than is waiting: nothing signed.
	code, job, swaps := audit3Trade(t, node, handleOsmosisSell, "/api/osmosis/sell", `{"waiting":true,"aeth":"6000000","minUsdc":"30690"}`)
	require.Empty(t, swaps)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "failed", job["status"], job)
}
