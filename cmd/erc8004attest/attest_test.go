package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
)

type fakeChain struct {
	uris   map[string]string // agentId -> uri
	owners map[string]bool   // agentId the reporter owns
}

func (f fakeChain) TokenURI(_ context.Context, _ string, id *big.Int) (string, error) {
	if u, ok := f.uris[id.String()]; ok {
		return u, nil
	}
	return "", errors.New("execution reverted: ERC721NonexistentToken")
}

func (f fakeChain) MayGiveFeedback(_ context.Context, _, _ string, id *big.Int) (bool, error) {
	return !f.owners[id.String()], nil
}

func hire(id, poster, seller, arbiter string, escrow uint64, height int64) jobs.Job {
	return jobs.Job{ID: id, Poster: poster, Hire: &jobs.Hire{EscrowID: escrow, Seller: seller, Arbiter: arbiter, Height: height},
		Deliveries: []jobs.Delivery{{Hash: "h"}}}
}

func TestDecide(t *testing.T) {
	board := []jobs.Job{
		hire("j1", "buyer", "seller", "", 1, 10),      // released by buyer: post 100
		hire("j2", "buyer", "seller", "arb", 2, 11),   // arbiter refunded: post 0
		hire("j3", "buyer", "seller", "", 3, 12),      // paid at the deadline: skip
		hire("j4", "seller", "seller", "", 4, 13),     // self-dealing: skip
		hire("j5", "buyer", "seller", "buyer", 5, 14), // arbiter is the buyer: skip
		hire("j6", "buyer", "unlinked", "", 6, 15),    // no link: not listed
		hire("j7", "buyer", "onesided", "", 7, 16),    // registration doesn't name it
		hire("j8", "buyer", "seller", "", 8, 17),      // already posted
		hire("j9", "buyer", "owned", "", 9, 18),       // the reporter owns the agent
		hire("j10", "buyer", "seller", "arb", 10, 19), // still open
		hire("j11", "buyer", "ghost", "", 11, 20),     // agent doesn't exist
		{ID: "j12", Poster: "buyer", Offers: nil},     // no hire
	}
	states := map[uint64]jobs.EscrowState{
		1:  {Status: jobs.EscrowReleased, By: "buyer", TxHash: "AAA"},
		2:  {Status: jobs.EscrowRefunded, By: "arb", TxHash: "BBB"},
		3:  {Status: jobs.EscrowReleased, By: "expiry"},
		4:  {Status: jobs.EscrowReleased, By: "seller", TxHash: "C"},
		5:  {Status: jobs.EscrowRefunded, By: "buyer", TxHash: "D"},
		6:  {Status: jobs.EscrowReleased, By: "buyer", TxHash: "E"},
		7:  {Status: jobs.EscrowReleased, By: "buyer", TxHash: "F"},
		8:  {Status: jobs.EscrowReleased, By: "buyer", TxHash: "G"},
		9:  {Status: jobs.EscrowReleased, By: "buyer", TxHash: "H"},
		10: {Status: jobs.EscrowOpen},
		11: {Status: jobs.EscrowReleased, By: "buyer", TxHash: "I"},
	}
	link := func(acct, agent string) jobs.Link {
		return jobs.Link{Account: acct, ChainID: 8453, AgentID: agent, TxHash: "L-" + acct}
	}
	regs := map[string]*erc8004.Registration{
		"https://a/1": {Services: []erc8004.Service{{Name: "aether", Endpoint: "seller"}}},
		"https://a/2": {Services: []erc8004.Service{{Name: "aether", Endpoint: "someone-else"}}},
		"https://a/3": {Services: []erc8004.Service{{Name: "Aether", Endpoint: "owned"}}},
	}
	in := Inputs{
		AetherChain: "aether-1", Explorer: "https://explorer.aethchain.org", ChainID: 8453,
		Identity: erc8004.IdentityRegistry, Reporter: "0x912d1e390b04ed0bcd1cec59e3935f4169fbb2f7",
		Board: board,
		Links: map[string][]jobs.Link{
			"seller": {link("seller", "1")}, "onesided": {link("onesided", "2")},
			"owned": {link("owned", "3")}, "ghost": {link("ghost", "99")},
			"buyer": {{Account: "buyer", ChainID: 1, AgentID: "5"}}, // a link on another chain is ignored
		},
		Escrow: func(h jobs.Hire) (jobs.EscrowState, error) { return states[h.EscrowID], nil },
		Chain:  fakeChain{uris: map[string]string{"1": "https://a/1", "2": "https://a/2", "3": "https://a/3"}, owners: map[string]bool{"3": true}},
		Registration: func(_ context.Context, uri string) (*erc8004.Registration, error) {
			return regs[uri], nil
		},
		Done: func(job string) bool { return job == "j8" },
	}
	got := map[string]Decision{}
	var order []string
	for _, d := range Decide(context.Background(), in) {
		got[d.Job] = d
		order = append(order, d.Job)
	}
	require.Equal(t, []string{"j1", "j2", "j3", "j4", "j5", "j7", "j9", "j10", "j11"}, order, "oldest hire first; unlinked, posted and unhired jobs absent")

	j1 := got["j1"]
	require.Equal(t, "would-post", j1.Action)
	require.Equal(t, int64(100), *j1.Value)
	require.Equal(t, OutcomeBuyer, j1.Tag2)
	require.Equal(t, "https://explorer.aethchain.org/tx/AAA", j1.FeedbackURI)
	require.Equal(t, "seller", j1.feedback.Endpoint)
	require.Equal(t, "1", j1.feedback.AgentID.String())
	// The hash commits to the evidence, as anyone can recompute it.
	canon := `{"agentChainId":8453,"agentId":"1","chain":"aether-1","delivered":true,"escrowId":1,"job":"j1","linkTx":"L-seller","outcome":"released-by-buyer","poster":"buyer","seller":"seller","settleTx":"AAA","settledBy":"buyer"}`
	require.Equal(t, canon, string(j1.Evidence.Canonical()))
	require.Equal(t, "0x"+hex.EncodeToString(erc8004.Keccak256([]byte(canon))), j1.FeedbackHash)

	require.Equal(t, "would-post", got["j2"].Action)
	require.Equal(t, int64(0), *got["j2"].Value)
	require.Equal(t, OutcomeArbiterNo, got["j2"].Tag2)

	for job, want := range map[string]string{
		"j3": "deadline", "j4": "same account", "j5": "party", "j7": "one-sided",
		"j9": "owns or operates", "j10": "still open", "j11": "registration",
	} {
		require.Equal(t, "skip", got[job].Action, job)
		require.Contains(t, got[job].Reason, want, job)
	}
}

// A fake Base node for the publish path: it records the raw transaction
// and mines it at once.
func TestPublish(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string
			Params []json.RawMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		res := map[string]any{"jsonrpc": "2.0", "id": 1}
		switch req.Method {
		case "eth_estimateGas":
			res["result"] = "0x186a0"
		case "eth_getTransactionCount":
			res["result"] = "0x7"
		case "eth_maxPriorityFeePerGas":
			res["result"] = "0xf4240"
		case "eth_getBlockByNumber":
			res["result"] = map[string]string{"baseFeePerGas": "0x3b9aca00"}
		case "eth_sendRawTransaction":
			var raw string
			_ = json.Unmarshal(req.Params[0], &raw)
			mu.Lock()
			sent = append(sent, raw)
			mu.Unlock()
			res["result"] = "0x" + hex.EncodeToString(erc8004.Keccak256(mustHex(raw)))
		case "eth_getTransactionReceipt":
			res["result"] = map[string]string{"status": "0x1"}
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer srv.Close()

	k := secp256k1.PrivKeyFromBytes(mustHex("0x" + strings.Repeat("11", 32)))
	st, err := loadState(filepath.Join(t.TempDir(), "state.json"))
	require.NoError(t, err)
	fb := erc8004.Feedback{AgentID: big.NewInt(1), Value: 100, Tag1: Tag1, Tag2: OutcomeBuyer, Endpoint: "seller", FeedbackURI: "https://x/tx/A"}
	hash, status, err := publish(context.Background(), &erc8004.RPC{URL: srv.URL}, k, 8453, erc8004.ReputationRegistry, st, Decision{Job: "j1", feedback: &fb})
	require.NoError(t, err)
	require.Equal(t, "posted", status)
	require.Len(t, sent, 1)
	require.Equal(t, "0x"+hex.EncodeToString(erc8004.Keccak256(mustHex(sent[0]))), hash)
	require.Equal(t, "posted", st.Entries["j1"].Status)
	require.Empty(t, st.Entries["j1"].Raw, "a mined transaction's bytes aren't kept")
	require.True(t, st.done("j1"))

	// The state survives a restart, so the job isn't posted again.
	again, err := loadState(st.path)
	require.NoError(t, err)
	require.True(t, again.done("j1"))
	require.Equal(t, 1, again.postedSince(time.Now().Add(-time.Hour)))
}

func mustHex(s string) []byte {
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil {
		panic(err)
	}
	return b
}

func TestParseETH(t *testing.T) {
	v, err := parseETH("0.0002")
	require.NoError(t, err)
	require.Equal(t, "200000000000000", v.String())
	_, err = parseETH("-1")
	require.Error(t, err)
}
