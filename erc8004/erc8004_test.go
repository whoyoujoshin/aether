package erc8004

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

// testdata/vectors.json comes from Python's eth_abi and eth_account
// (eth-account 0.14.0): the encodings and the signed type-2 transaction
// wallets and nodes produce.
type vectors struct {
	Feedback, Negative, TokenURI, IsAuthorizedOrOwner string
	From, Raw, Hash, StringReturn                     string
}

func loadVectors(t *testing.T) vectors {
	bz, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(bz, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func hash11() (h [32]byte) {
	for i := range h {
		h[i] = 0x11
	}
	return
}

func vectorFeedback() Feedback {
	return Feedback{AgentID: big.NewInt(1237117), Value: 100, Tag1: "aether-job", Tag2: "released-by-buyer",
		Endpoint: "aether-1", FeedbackURI: "https://explorer.aethchain.org/tx/ABC", Hash: hash11()}
}

func TestEncodingMatchesEthABI(t *testing.T) {
	v := loadVectors(t)
	if got := hex.EncodeToString(vectorFeedback().Calldata()); got != v.Feedback {
		t.Fatalf("giveFeedback calldata\n got %s\nwant %s", got, v.Feedback)
	}
	neg := Feedback{AgentID: big.NewInt(7), Value: -5, Decimals: 2, Tag2: strings.Repeat("x", 40)}
	if got := hex.EncodeToString(neg.Calldata()); got != v.Negative {
		t.Fatalf("negative value, long string\n got %s\nwant %s", got, v.Negative)
	}
	if got := hex.EncodeToString(TokenURICall(big.NewInt(1237117))); got != v.TokenURI {
		t.Fatalf("tokenURI %s, want %s", got, v.TokenURI)
	}
	iao, err := IsAuthorizedOrOwnerCall("0x912D1E390B04Ed0bCD1CEc59E3935F4169fbb2f7", big.NewInt(1237117))
	if err != nil || hex.EncodeToString(iao) != v.IsAuthorizedOrOwner {
		t.Fatalf("isAuthorizedOrOwner %x (%v), want %s", iao, err, v.IsAuthorizedOrOwner)
	}
	ret, _ := hex.DecodeString(v.StringReturn)
	if s, err := decodeString(ret); err != nil || s != "https://explorer.aethchain.org/.well-known/agent-registration.json" {
		t.Fatalf("decodeString %q %v", s, err)
	}
}

func TestSignMatchesEthAccount(t *testing.T) {
	v := loadVectors(t)
	b, _ := hex.DecodeString(strings.Repeat("11", 32))
	k := secp256k1.PrivKeyFromBytes(b)
	if !strings.EqualFold(Address(k), v.From) {
		t.Fatalf("address %s, want %s", Address(k), v.From)
	}
	tx := Tx{ChainID: 8453, Nonce: 5, MaxPriorityFeePerGas: big.NewInt(1000000), MaxFeePerGas: big.NewInt(2000000000),
		Gas: 150000, To: ReputationRegistry, Data: vectorFeedback().Calldata()}
	raw, hash, err := tx.Sign(k)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(raw) != v.Raw {
		t.Fatalf("raw tx\n got %x\nwant %s", raw, v.Raw)
	}
	if hash != "0x"+v.Hash {
		t.Fatalf("hash %s, want 0x%s", hash, v.Hash)
	}
}

func TestLoadKey(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "k")
	_ = os.WriteFile(p, []byte("0x"+strings.Repeat("11", 32)+"\n"), 0o400)
	k, err := LoadKey(p)
	if err != nil || !strings.EqualFold(Address(k), "0x19E7E376E7C213B7E7e7e46cc70A5dD086DAff2A") {
		t.Fatalf("%v %v", k, err)
	}
	for name, content := range map[string]string{"no 0x": strings.Repeat("11", 32), "short": "0x1111", "zero": "0x" + strings.Repeat("00", 32)} {
		_ = os.WriteFile(filepath.Join(dir, "bad"), []byte(content), 0o600)
		if _, err := LoadKey(filepath.Join(dir, "bad")); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	_ = os.Chmod(p, 0o644)
	if _, err := LoadKey(p); err == nil {
		t.Error("a world-readable key should be refused")
	}
}

func TestRegistrationLinks(t *testing.T) {
	file := `{"name":"Seller","services":[{"name":"MCP","endpoint":"https://x/mcp"},{"name":"aether","endpoint":"aether1seller","version":"aether-1"}]}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(file)) }))
	defer srv.Close()
	r, err := FetchRegistration(context.Background(), srv.Client(), srv.URL+"/reg.json")
	if err != nil {
		t.Fatal(err)
	}
	if !r.ListsAetherAccount("aether1seller") || r.ListsAetherAccount("aether1other") {
		t.Fatal("link check wrong")
	}
	data := "data:application/json;base64," + base64.StdEncoding.EncodeToString([]byte(file))
	if r, err := FetchRegistration(context.Background(), nil, data); err != nil || !r.ListsAetherAccount("aether1seller") {
		t.Fatalf("data URI: %v", err)
	}
	for _, uri := range []string{"ipfs://bafy...", "http://example.com/reg.json", "data:text/plain,hi"} {
		if _, err := FetchRegistration(context.Background(), nil, uri); err == nil {
			t.Errorf("%s accepted", uri)
		}
	}
}

func TestRPC(t *testing.T) {
	v := loadVectors(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
			Params []json.RawMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		res := map[string]any{"jsonrpc": "2.0", "id": 1}
		switch req.Method {
		case "eth_chainId":
			res["result"] = "0x2105"
		case "eth_call":
			var call struct{ Data string }
			_ = json.Unmarshal(req.Params[0], &call)
			if strings.HasPrefix(call.Data, "0xc87b56dd") {
				res["result"] = "0x" + v.StringReturn
			} else {
				res["result"] = "0x" + strings.Repeat("0", 63) + "1" // owner
			}
		case "eth_estimateGas":
			res["error"] = map[string]any{"code": 3, "message": "execution reverted: Self-feedback not allowed"}
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer srv.Close()
	c := &RPC{URL: srv.URL}
	ctx := context.Background()
	if id, err := c.ChainID(ctx); err != nil || id != ChainBase {
		t.Fatalf("chain %d %v", id, err)
	}
	if uri, err := c.TokenURI(ctx, IdentityRegistry, big.NewInt(1)); err != nil || !strings.HasSuffix(uri, "agent-registration.json") {
		t.Fatalf("tokenURI %q %v", uri, err)
	}
	if ok, err := c.MayGiveFeedback(ctx, IdentityRegistry, "0x912D1E390B04Ed0bCD1CEc59E3935F4169fbb2f7", big.NewInt(1)); err != nil || ok {
		t.Fatalf("an owner may not give feedback: %v %v", ok, err)
	}
	if _, err := c.EstimateGas(ctx, "0x912D1E390B04Ed0bCD1CEc59E3935F4169fbb2f7", ReputationRegistry, nil); err == nil || !strings.Contains(err.Error(), "Self-feedback") {
		t.Fatalf("revert reason lost: %v", err)
	}
}
