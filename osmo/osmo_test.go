package osmo

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	gogoproto "github.com/cosmos/gogoproto/proto"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

// osmosisFiles loads Osmosis's own descriptors for its poolmanager tx
// (testdata, cut from osmosis v30.0.5's generated code), resolving their
// imports from the SDK's.
func osmosisFiles(t *testing.T) *protoregistry.Files {
	t.Helper()
	files := new(protoregistry.Files)
	resolver := multiResolver{files, gogoproto.HybridResolver}
	for _, name := range []string{"swap_route", "tx"} {
		b, err := os.ReadFile("testdata/osmosis-poolmanager-" + name + ".desc")
		if err != nil {
			t.Fatal(err)
		}
		var fdp descriptorpb.FileDescriptorProto
		if err := proto.Unmarshal(b, &fdp); err != nil {
			t.Fatal(err)
		}
		fd, err := protodesc.NewFile(&fdp, resolver)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := files.RegisterFile(fd); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

type multiResolver []interface {
	FindFileByPath(string) (protoreflect.FileDescriptor, error)
	FindDescriptorByName(protoreflect.FullName) (protoreflect.Descriptor, error)
}

func (m multiResolver) FindFileByPath(p string) (protoreflect.FileDescriptor, error) {
	for _, r := range m {
		if fd, err := r.FindFileByPath(p); err == nil {
			return fd, nil
		}
	}
	return nil, protoregistry.NotFound
}

func (m multiResolver) FindDescriptorByName(n protoreflect.FullName) (protoreflect.Descriptor, error) {
	for _, r := range m {
		if d, err := r.FindDescriptorByName(n); err == nil {
			return d, nil
		}
	}
	return nil, protoregistry.NotFound
}

// The hand-encoded swap is the message Osmosis's own schema reads.
func TestSwapMsg_MatchesOsmosisSchema(t *testing.T) {
	files := osmosisFiles(t)
	d, err := files.FindDescriptorByName("osmosis.poolmanager.v1beta1.MsgSwapExactAmountIn")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Mainnet()
	a := swapMsg("osmo1sender", 3737, cfg.AETHDenom(), sdk.NewCoin(cfg.USDC, sdkmath.NewInt(2_500_000)), sdkmath.NewInt(4_900_000))
	if a.TypeUrl != "/"+string(d.FullName()) {
		t.Fatalf("type URL %s, schema %s", a.TypeUrl, d.FullName())
	}
	m := dynamicpb.NewMessage(d.(protoreflect.MessageDescriptor))
	if err := (proto.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(a.Value, m); err != nil {
		t.Fatal(err)
	}
	if len(m.GetUnknown()) != 0 {
		t.Fatalf("fields Osmosis doesn't know: %x", m.GetUnknown())
	}
	js, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Sender string `json:"sender"`
		Routes []struct {
			PoolID        string `json:"pool_id"`
			TokenOutDenom string `json:"token_out_denom"`
		} `json:"routes"`
		TokenIn struct {
			Denom  string `json:"denom"`
			Amount string `json:"amount"`
		} `json:"token_in"`
		Min string `json:"token_out_min_amount"`
	}
	if err := json.Unmarshal(js, &got); err != nil {
		t.Fatal(err)
	}
	if got.Sender != "osmo1sender" || len(got.Routes) != 1 || got.Routes[0].PoolID != "3737" || got.Routes[0].TokenOutDenom != cfg.AETHDenom() ||
		got.TokenIn.Denom != cfg.USDC || got.TokenIn.Amount != "2500000" || got.Min != "4900000" {
		t.Fatalf("Osmosis reads it as %s", js)
	}
}

func TestAETHDenom(t *testing.T) {
	// docs/OSMOSIS-MAINNET.md: AETH on Osmosis over channel-111112.
	if got := Mainnet().AETHDenom(); got != "ibc/62C9E4AC40315320C5A0FA458DD40855F0980CA8D11B03BC790C6260FBD88E87" {
		t.Fatal(got)
	}
}

func TestKeys_RecoverAndRekey(t *testing.T) {
	dir := t.TempDir()
	kr, err := Open(dir, "first-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Address(kr, "osmo"); err != ErrNoKey {
		t.Fatalf("empty keyring: %v", err)
	}
	addr, words, err := Create(kr, "osmo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(addr, "osmo1") || len(strings.Fields(words)) != 24 {
		t.Fatalf("%s, %d words", addr, len(strings.Fields(words)))
	}
	if _, _, err := Create(kr, "osmo"); err == nil {
		t.Fatal("a second key was made")
	}
	// The same words open the same account elsewhere.
	other, err := OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Recover(other, "osmo", words); err != nil || got != addr {
		t.Fatalf("recovered %s (%v), want %s", got, err, addr)
	}
	if _, err := Recover(other, "osmo", "not valid words"); err == nil {
		t.Fatal("bad words accepted")
	}
	// A new password keeps the key; the old one no longer opens it.
	if err := ChangePassphrase(dir, "first-password", "second-password"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, "first-password"); err == nil {
		t.Fatal("the old password still opens it")
	}
	kr2, err := Open(dir, "second-password")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := Address(kr2, "osmo"); got != addr {
		t.Fatalf("after re-keying %s, want %s", got, addr)
	}
	// Nothing to re-key where there is no keyring.
	if err := ChangePassphrase(t.TempDir(), "a-password", "b-password"); err != nil {
		t.Fatal(err)
	}
}

// fakeOsmosis answers the REST calls a buy makes, checks each signed
// transaction's signature, and records what it was sent.
type fakeOsmosis struct {
	t        *testing.T
	mu       sync.Mutex
	balances sdk.Coins
	usdcFee  bool // USDC is a fee token
	selling  bool // swaps pay USDC (a sell) rather than AETH
	txs      map[string]*txtypes.Tx
	events   map[string]string // tx hash -> tx_response JSON events
	cfg      Config
}

func (f *fakeOsmosis) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/cosmos/auth/v1beta1/account_info/"):
		io.WriteString(w, `{"info":{"account_number":"42","sequence":"7"}}`)
	case strings.HasPrefix(p, "/cosmos/bank/v1beta1/balances/"):
		var bs []map[string]string
		for _, c := range f.balances {
			bs = append(bs, map[string]string{"denom": c.Denom, "amount": c.Amount.String()})
		}
		json.NewEncoder(w).Encode(map[string]any{"balances": bs})
	case p == "/osmosis/txfees/v1beta1/cur_eip_base_fee":
		io.WriteString(w, `{"base_fee":"0.0030"}`)
	case p == "/osmosis/txfees/v1beta1/spot_price_by_denom":
		if !f.usdcFee {
			w.WriteHeader(400)
			io.WriteString(w, `{"code":3,"message":"not a fee token"}`)
			return
		}
		io.WriteString(w, `{"poolID":"1","spot_price":"5.0"}`) // 5 uosmo per uusdc
	case p == "/cosmos/tx/v1beta1/simulate":
		io.WriteString(w, `{"gas_info":{"gas_used":"150000"}}`)
	case p == "/cosmos/tx/v1beta1/txs" && r.Method == http.MethodPost:
		var req struct {
			TxBytes string `json:"tx_bytes"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		b, _ := base64.StdEncoding.DecodeString(req.TxBytes)
		hash := f.check(b)
		json.NewEncoder(w).Encode(map[string]any{"tx_response": map[string]any{"txhash": hash, "code": 0}})
	case strings.HasPrefix(p, "/cosmos/tx/v1beta1/txs/"):
		hash := strings.TrimPrefix(p, "/cosmos/tx/v1beta1/txs/")
		ev, ok := f.events[hash]
		if !ok {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, `{"tx_response":{"height":"100","txhash":"`+hash+`","code":0,"events":`+ev+`}}`)
	default:
		f.t.Errorf("unexpected %s %s", r.Method, p)
		w.WriteHeader(500)
	}
}

// check verifies a broadcast transaction's signature against its sign
// doc and stores it, with the events a real swap or transfer would emit.
func (f *fakeOsmosis) check(b []byte) string {
	var raw txtypes.TxRaw
	if err := raw.Unmarshal(b); err != nil {
		f.t.Fatal(err)
	}
	var body txtypes.TxBody
	var ai txtypes.AuthInfo
	if err := body.Unmarshal(raw.BodyBytes); err != nil {
		f.t.Fatal(err)
	}
	if err := ai.Unmarshal(raw.AuthInfoBytes); err != nil {
		f.t.Fatal(err)
	}
	var pk secp256k1.PubKey
	if err := pk.Unmarshal(ai.SignerInfos[0].PublicKey.Value); err != nil {
		f.t.Fatal(err)
	}
	doc := txtypes.SignDoc{BodyBytes: raw.BodyBytes, AuthInfoBytes: raw.AuthInfoBytes, ChainId: f.cfg.ChainID, AccountNumber: 42}
	db, _ := doc.Marshal()
	if !pk.VerifySignature(db, raw.Signatures[0]) {
		f.t.Fatal("bad signature")
	}
	if ai.SignerInfos[0].Sequence != 7 {
		f.t.Fatalf("sequence %d", ai.SignerInfos[0].Sequence)
	}
	hash := strings.ToUpper(strings.Repeat("ab", 16)) + strings.Repeat("0", 30) + string(rune('0'+len(f.txs)))
	f.txs[hash] = &txtypes.Tx{Body: &body, AuthInfo: &ai}
	switch body.Messages[0].TypeUrl {
	case swapTypeURL:
		if f.selling {
			f.events[hash] = `[{"type":"token_swapped","attributes":[{"key":"tokens_out","value":"31234` + f.cfg.USDC + `"}]}]`
			return hash
		}
		f.balances = f.balances.Add(sdk.NewInt64Coin(f.cfg.AETHDenom(), 4_987_654))
		f.events[hash] = `[{"type":"token_swapped","attributes":[{"key":"tokens_in","value":"2500000` + f.cfg.USDC + `"},{"key":"tokens_out","value":"4987654` + f.cfg.AETHDenom() + `"}]}]`
	default:
		f.events[hash] = `[{"type":"send_packet","attributes":[{"key":"packet_sequence","value":"31"}]}]`
	}
	return hash
}

func TestBuy_SwapThenSendHome(t *testing.T) {
	cfg := Mainnet()
	fake := &fakeOsmosis{t: t, cfg: cfg, txs: map[string]*txtypes.Tx{}, events: map[string]string{},
		balances: sdk.NewCoins(sdk.NewInt64Coin(cfg.USDC, 3_000_000), sdk.NewInt64Coin("uosmo", 100_000))}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg.REST = []string{srv.URL}
	c := NewClient(cfg)
	kr, err := OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Create(kr, "osmo"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r, out, err := c.Swap(ctx, kr, sdkmath.NewInt(2_500_000), sdkmath.NewInt(4_900_000))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Equal(sdkmath.NewInt(4_987_654)) {
		t.Fatalf("swapped out %s", out)
	}
	tx := fake.txs[r.Hash]
	// 150,000 used -> 230,000 limit; 0.0045 uosmo a gas -> 1035 uosmo.
	if tx.AuthInfo.Fee.GasLimit != 230_000 || tx.AuthInfo.Fee.Amount.String() != "1035uosmo" {
		t.Fatalf("fee %s for %d gas", tx.AuthInfo.Fee.Amount, tx.AuthInfo.Fee.GasLimit)
	}
	_, seq, err := c.SendHome(ctx, kr, out, "aether1someone")
	if err != nil {
		t.Fatal(err)
	}
	if seq != 31 {
		t.Fatalf("sequence %d", seq)
	}
	var last *txtypes.Tx
	for _, v := range fake.txs {
		if v.Body.Messages[0].TypeUrl == "/ibc.applications.transfer.v1.MsgTransfer" {
			last = v
		}
	}
	var mt transfertypes.MsgTransfer
	if err := mt.Unmarshal(last.Body.Messages[0].Value); err != nil {
		t.Fatal(err)
	}
	if mt.SourceChannel != "channel-111112" || mt.Receiver != "aether1someone" || mt.Token.String() != "4987654"+cfg.AETHDenom() || mt.TimeoutTimestamp == 0 {
		t.Fatalf("transfer %+v", mt)
	}
}

func TestFee_InUSDCWithoutOSMO(t *testing.T) {
	cfg := Mainnet()
	fake := &fakeOsmosis{t: t, cfg: cfg, txs: map[string]*txtypes.Tx{}, events: map[string]string{}, usdcFee: true,
		balances: sdk.NewCoins(sdk.NewInt64Coin(cfg.USDC, 3_000_000))}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg.REST = []string{srv.URL}
	c := NewClient(cfg)
	kr, _ := OpenTest(t.TempDir())
	Create(kr, "osmo")
	r, _, err := c.Swap(context.Background(), kr, sdkmath.NewInt(2_500_000), sdkmath.NewInt(1))
	if err != nil {
		t.Fatal(err)
	}
	// 1035 uosmo at 5 uosmo per uusdc, plus a quarter: 258.75, so 259 uusdc.
	if got := fake.txs[r.Hash].AuthInfo.Fee.Amount.String(); got != "259"+cfg.USDC {
		t.Fatalf("fee %s", got)
	}
	// Spending all of it leaves nothing for the fee.
	if _, _, err := c.Swap(context.Background(), kr, sdkmath.NewInt(3_000_000), sdkmath.NewInt(1)); err == nil || !strings.Contains(err.Error(), "fee") {
		t.Fatalf("all of it: %v", err)
	}
	// Without USDC as a fee token, it needs OSMO.
	fake.usdcFee = false
	if _, _, err := c.Swap(context.Background(), kr, sdkmath.NewInt(1_000_000), sdkmath.NewInt(1)); err == nil || !strings.Contains(err.Error(), "OSMO") {
		t.Fatalf("no fee token: %v", err)
	}
}

// A sell spends AETH on Osmosis for USDC, with the fee in USDC when the
// account holds no OSMO.
func TestSell(t *testing.T) {
	cfg := Mainnet()
	fake := &fakeOsmosis{t: t, cfg: cfg, txs: map[string]*txtypes.Tx{}, events: map[string]string{}, usdcFee: true, selling: true,
		balances: sdk.NewCoins(sdk.NewInt64Coin(cfg.AETHDenom(), 5_000_000), sdk.NewInt64Coin(cfg.USDC, 400_000))}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg.REST = []string{srv.URL}
	c := NewClient(cfg)
	kr, _ := OpenTest(t.TempDir())
	if _, _, err := Create(kr, "osmo"); err != nil {
		t.Fatal(err)
	}
	r, out, err := c.Sell(context.Background(), kr, sdkmath.NewInt(5_000_000), sdkmath.NewInt(30_000))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Equal(sdkmath.NewInt(31_234)) {
		t.Fatalf("sold for %s", out)
	}
	tx := fake.txs[r.Hash]
	if got := tx.AuthInfo.Fee.Amount.String(); !strings.HasSuffix(got, cfg.USDC) {
		t.Fatalf("fee %s, want USDC", got)
	}
	// The message spends AETH and names USDC as what comes out.
	files := osmosisFiles(t)
	d, _ := files.FindDescriptorByName("osmosis.poolmanager.v1beta1.MsgSwapExactAmountIn")
	m := dynamicpb.NewMessage(d.(protoreflect.MessageDescriptor))
	if err := proto.Unmarshal(tx.Body.Messages[0].Value, m); err != nil {
		t.Fatal(err)
	}
	js, _ := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
	if !strings.Contains(string(js), `"token_out_denom":"`+cfg.USDC+`"`) || !strings.Contains(string(js), `"denom":"`+cfg.AETHDenom()+`"`) {
		t.Fatalf("sell message %s", js)
	}
	// More AETH than it holds is refused before anything is signed.
	if _, _, err := c.Sell(context.Background(), kr, sdkmath.NewInt(9_000_000), sdkmath.NewInt(1)); err == nil {
		t.Fatal("sold more than it holds")
	}
}
