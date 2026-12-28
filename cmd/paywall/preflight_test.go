package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// Preflight must never have anything settled: these stand where a
// paywall's settlers do and fail the test if one is ever asked.
type neverSettle struct{ t *testing.T }

func (n neverSettle) Settle(context.Context, x402.PaymentPayload, x402.PaymentRequirements) x402.SettleResponse {
	n.t.Error("preflight had an Aether payment settled")
	return x402.SettleResponse{}
}

type neverEVM struct{ t *testing.T }

func (n neverEVM) Verify(context.Context, x402.PaymentPayload, x402.PaymentRequirements) (x402.VerifyResponse, error) {
	n.t.Error("preflight had a Base payment verified")
	return x402.VerifyResponse{}, nil
}

func (n neverEVM) Settle(context.Context, x402.PaymentPayload, x402.PaymentRequirements) (x402.SettleResponse, error) {
	n.t.Error("preflight had a Base payment settled")
	return x402.SettleResponse{}, nil
}

const pfBasePayTo = "0x224F319286af68cb958918CA423f6A7a76c77302"

// Addresses for the tests; TestMain sets them once the aether prefix is set.
var (
	pfPayee      string // 32 bytes, as an ML-DSA-44 account's
	pfOtherPayee string
	pfShortPayee string // 20 bytes, as a secp256k1 wallet's
)

func setPreflightAddresses() {
	pfPayee = sdk.AccAddress(bytes.Repeat([]byte{0x11}, 32)).String()
	pfOtherPayee = sdk.AccAddress(bytes.Repeat([]byte{0x22}, 32)).String()
	pfShortPayee = sdk.AccAddress("seller______________").String()
}

// seller is a seller's paywall as main wires it (the real paywall
// package behind newHandler), with knobs to break it.
type seller struct {
	payTo       string
	baseNetwork string // "" for no Base offer
	agent       *x402.ERC8004Agent
	free        []string
	noExact     bool
	// Breakage, applied in front of the real paywall.
	noManifest   bool
	servesFree   bool
	mutateHeader func(*x402.PaymentRequired)
	rawHeader    string

	mu       sync.Mutex
	requests []*http.Request
}

func (s *seller) start(t *testing.T) *httptest.Server {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	t.Cleanup(upstream.Close)
	target, _ := url.Parse(upstream.URL)
	var inner http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, r.Clone(context.Background()))
		s.mu.Unlock()
		switch {
		case s.noManifest && r.URL.Path == paywall.ManifestPath:
			http.NotFound(w, r)
			return
		case s.servesFree && r.URL.Path != paywall.ManifestPath:
			fmt.Fprint(w, "free for all")
			return
		}
		if s.mutateHeader == nil && s.rawHeader == "" {
			inner.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		inner.ServeHTTP(rec, r)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		if raw := rec.Header().Get(paywall.HeaderPaymentRequired); raw != "" {
			if s.rawHeader != "" {
				w.Header().Set(paywall.HeaderPaymentRequired, s.rawHeader)
			} else {
				var h x402.PaymentRequired
				require.NoError(t, paywall.DecodeHeader(raw, &h))
				s.mutateHeader(&h)
				enc, _ := paywall.EncodeHeader(h)
				w.Header().Set(paywall.HeaderPaymentRequired, enc)
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(srv.Close)

	payTo := s.payTo
	if payTo == "" {
		payTo = pfPayee
	}
	cfg := paywall.Config{
		PayTo: payTo, Price: math.NewInt(1000), Network: "aether-1", PublicURL: srv.URL,
		Lookup: func(string) (*wallet.TransactionDetail, error) {
			t.Error("preflight presented a payment")
			return nil, wallet.ErrTransactionNotFound
		},
	}
	if !s.noExact {
		cfg.Exact = &paywall.ExactConfig{Settler: neverSettle{t}, Service: "weather"}
	}
	if s.baseNetwork != "" {
		cfg.EVM = &paywall.EVMConfig{Network: s.baseNetwork, PayTo: pfBasePayTo, Price: math.NewInt(5000), Facilitator: neverEVM{t}, ERC8004: s.agent}
	}
	pw, err := paywall.New(cfg)
	require.NoError(t, err)
	proxy := newProxy(target)
	inner = newHandler(proxy, pw.Middleware(withPayerHeaders(proxy)), s.free, pw.ManifestHandler("Weather now", "Current weather for a city. GET ?city=Paris"), pw.WithdrawHandler(), nil, nil)
	return srv
}

// fakeChain answers the three queries preflight makes, and has nothing
// else to call.
type fakeChain struct {
	balances map[string]sdk.Coins // an address not in it has no account
	fee      sdk.Coins
	feeErr   error
	feeGas   uint64
}

func (c *fakeChain) GetAccountInfo(address string) (uint64, uint64, error) {
	if _, ok := c.balances[address]; !ok {
		return 0, 0, status.Errorf(codes.NotFound, "account %s not found", address)
	}
	return 7, 0, nil
}

func (c *fakeChain) GetBalance(address string) (sdk.Coins, error) { return c.balances[address], nil }

func (c *fakeChain) Fee(_ context.Context, _ wallet.FeeSetting, gas uint64, _ string) (sdk.Coins, error) {
	c.feeGas = gas
	return c.fee, c.feeErr
}

func uaeth(n int64) sdk.Coins { return sdk.NewCoins(sdk.NewInt64Coin(wallet.BaseDenom, n)) }

// fundedChain holds the opener's 0.001 AETH for the payee at aether-1's
// minimum price (0.0001 uaeth a gas: 40 uaeth for a listing).
func fundedChain() *fakeChain {
	return &fakeChain{balances: map[string]sdk.Coins{pfPayee: uaeth(1000)}, fee: uaeth(40)}
}

func newPreflight(srv *httptest.Server, chain chainReader) *preflight {
	return &preflight{
		URL: srv.URL, ChainID: "aether-1", AllowPrivate: true, Announcer: pfPayee,
		HTTP:  directory.SafeHTTPClient(true, 5*time.Second),
		Fetch: directory.SafeFetcher(true),
		Chain: chain, CDPHTTP: &http.Client{Timeout: 5 * time.Second}, GRPCName: "fake",
	}
}

func statusOf(t *testing.T, rep *pfReport, check string) pfCheck {
	t.Helper()
	for _, c := range rep.Checks {
		if c.Check == check {
			return c
		}
	}
	t.Fatalf("no %q line in %+v", check, rep.Checks)
	return pfCheck{}
}

func requireStatus(t *testing.T, rep *pfReport, check, want string) pfCheck {
	t.Helper()
	c := statusOf(t, rep, check)
	require.Equal(t, want, c.Status, "%s: %s", check, c.Detail)
	if want != pfPass && check != "payee-account" && check != "payee-balance" && check != "aeth-offer" && check != "payee-address" && check != "base-settlement" {
		require.NotEmpty(t, c.Fix, "%s has no fix", check)
	}
	return c
}

// A seller set up as docs/SELL.md says, AETH and USDC on Base: no FAIL,
// and the only warnings are the ones preflight can't settle from outside.
func TestPreflight_GoodSeller(t *testing.T) {
	s := &seller{baseNetwork: x402.NetworkBase, free: []string{"/help"}, agent: &x402.ERC8004Agent{Registry: "eip155:8453:0x8004A169FB4a3325136EB29fA0ceB6D2e539a432", AgentID: "1237117"}}
	srv := s.start(t)
	chain := fundedChain()
	rep := newPreflight(srv, chain).run(context.Background())

	require.True(t, rep.OK, "%+v", rep.Checks)
	// http on localhost, allowed for the test as --allow-private allows it.
	requireStatus(t, rep, "url", pfWarn)
	for _, check := range []string{"unpaid-request", "manifest", "payee-address", "payee-account", "payee-balance", "aeth-offer", "base-offer", "free-help"} {
		requireStatus(t, rep, check, pfPass)
	}
	require.Contains(t, statusOf(t, rep, "base-offer").Detail, "0.005 USDC on eip155:8453 to "+pfBasePayTo)
	require.Contains(t, statusOf(t, rep, "base-offer").Detail, "ERC-8004")
	require.Contains(t, statusOf(t, rep, "payee-balance").Detail, "1 uaeth plus a fee of 40uaeth for 400000 gas")
	require.Contains(t, requireStatus(t, rep, "base-settlement", pfWarn).Detail, "untested")
	require.Contains(t, requireStatus(t, rep, "settlement-claims", pfWarn).Fix, "--settlement-claims <dir>")
	require.EqualValues(t, listGas, chain.feeGas, "the fee asked about must be the one `paywall list` pays")
	for _, c := range rep.Checks {
		require.NotEqual(t, "resource-url", c.Check, "the 402 names the public URL")
	}

	// Read-only towards the seller too: plain GETs, no payment presented.
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotEmpty(t, s.requests)
	for _, r := range s.requests {
		require.Equal(t, http.MethodGet, r.Method)
		for _, h := range []string{paywall.HeaderPayment, "PAYMENT-SIGNATURE", "X-Aether-Account", "Authorization"} {
			require.Empty(t, r.Header.Get(h), h)
		}
	}
}

// Preflight's verdict on the manifest is directory.Verify's, for every
// way a manifest can be refused.
func TestPreflight_ManifestVerdictIsTheDirectorys(t *testing.T) {
	for _, tc := range []struct {
		name    string
		seller  *seller
		chainID string
		who     string
	}{
		{"good", &seller{}, "aether-1", pfPayee},
		{"another payee", &seller{}, "aether-1", pfOtherPayee},
		{"another network", &seller{}, "aether-rc-1", pfPayee},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := tc.seller.start(t)
			m, err := directory.SafeFetcher(true)(context.Background(), srv.URL)
			require.NoError(t, err)
			want := directory.Verify(directory.Announcement{URL: srv.URL, Announcer: tc.who}, m, tc.chainID)

			p := newPreflight(srv, fundedChain())
			p.Announcer, p.ChainID = tc.who, tc.chainID
			got := statusOf(t, p.run(context.Background()), "manifest")
			if want == nil {
				require.Equal(t, pfPass, got.Status, got.Detail)
				return
			}
			require.Equal(t, pfFail, got.Status)
			require.Contains(t, got.Detail, want.Error())
			require.NotEmpty(t, got.Fix)
		})
	}
}

func TestPreflight_MissingManifest(t *testing.T) {
	srv := (&seller{noManifest: true, free: []string{"/help"}}).start(t)
	rep := newPreflight(srv, fundedChain()).run(context.Background())
	require.False(t, rep.OK)
	c := requireStatus(t, rep, "manifest", pfFail)
	require.Contains(t, c.Detail, "HTTP 404")
	require.Contains(t, c.Fix, paywall.ManifestPath)
	// The payee is still checked, from --key.
	requireStatus(t, rep, "payee-account", pfPass)
	requireStatus(t, rep, "aeth-offer", pfWarn)
}

func TestPreflight_WrongPayee(t *testing.T) {
	srv := (&seller{payTo: pfOtherPayee}).start(t)
	rep := newPreflight(srv, fundedChain()).run(context.Background())
	require.False(t, rep.OK)
	c := requireStatus(t, rep, "manifest", pfFail)
	require.Contains(t, c.Detail, "payee is not the account that announced it")
	require.Contains(t, c.Fix, "--pay-to "+pfPayee)
}

func TestPreflight_TwentyBytePayee(t *testing.T) {
	srv := (&seller{payTo: pfShortPayee}).start(t)
	p := newPreflight(srv, &fakeChain{balances: map[string]sdk.Coins{pfShortPayee: uaeth(1000)}, fee: uaeth(40)})
	p.Announcer = "" // no key: the manifest itself is fine
	rep := p.run(context.Background())
	require.False(t, rep.OK)
	requireStatus(t, rep, "manifest", pfPass)
	c := requireStatus(t, rep, "payee-address", pfFail)
	require.Contains(t, c.Detail, "20-byte")
	require.Contains(t, c.Fix, "aetherd keys add payee")
}

func TestPreflight_No402(t *testing.T) {
	srv := (&seller{servesFree: true}).start(t)
	rep := newPreflight(srv, fundedChain()).run(context.Background())
	require.False(t, rep.OK)
	require.Contains(t, requireStatus(t, rep, "unpaid-request", pfFail).Detail, "HTTP 200")
}

func TestPreflight_HeaderProblems(t *testing.T) {
	t.Run("unreadable", func(t *testing.T) {
		srv := (&seller{rawHeader: "not base64 json"}).start(t)
		rep := newPreflight(srv, fundedChain()).run(context.Background())
		require.Contains(t, requireStatus(t, rep, "unpaid-request", pfFail).Detail, "doesn't parse")
	})
	t.Run("v1", func(t *testing.T) {
		srv := (&seller{mutateHeader: func(h *x402.PaymentRequired) { h.X402Version = 1 }}).start(t)
		rep := newPreflight(srv, fundedChain()).run(context.Background())
		requireStatus(t, rep, "unpaid-request", pfFail)
	})
	t.Run("absent", func(t *testing.T) {
		srv := (&seller{noExact: true}).start(t)
		rep := newPreflight(srv, fundedChain()).run(context.Background())
		requireStatus(t, rep, "unpaid-request", pfWarn)
		requireStatus(t, rep, "aeth-offer", pfWarn)
		require.True(t, rep.OK)
	})
	t.Run("another paywall answers the route", func(t *testing.T) {
		srv := (&seller{mutateHeader: func(h *x402.PaymentRequired) {
			for i := range h.Accepts {
				if strings.HasPrefix(h.Accepts[i].Network, "cosmos:") {
					h.Accepts[i].PayTo = pfOtherPayee
				}
			}
		}}).start(t)
		rep := newPreflight(srv, fundedChain()).run(context.Background())
		require.Contains(t, requireStatus(t, rep, "aeth-offer", pfFail).Detail, "exact offer's payTo")
	})
	t.Run("resource at the site root", func(t *testing.T) {
		srv := (&seller{mutateHeader: func(h *x402.PaymentRequired) { h.Resource.URL = "https://example.com/" }}).start(t)
		rep := newPreflight(srv, fundedChain()).run(context.Background())
		require.Contains(t, requireStatus(t, rep, "resource-url", pfWarn).Fix, "--public-url")
	})
}

func TestPreflight_BadBaseOffer(t *testing.T) {
	base := func(h *x402.PaymentRequired) *x402.PaymentRequirements {
		for i := range h.Accepts {
			if strings.HasPrefix(h.Accepts[i].Network, "eip155:") {
				return &h.Accepts[i]
			}
		}
		return nil
	}
	for _, tc := range []struct {
		name   string
		mutate func(*x402.PaymentRequirements)
		want   string
	}{
		{"unknown network", func(o *x402.PaymentRequirements) { o.Network = "eip155:1" }, "neither Base"},
		{"not USDC", func(o *x402.PaymentRequirements) { o.Asset = "0x4200000000000000000000000000000000000006" }, "is not USDC"},
		{"short payTo", func(o *x402.PaymentRequirements) { o.PayTo = "0x224F3192" }, "not a usable 0x address"},
		{"zero payTo", func(o *x402.PaymentRequirements) { o.PayTo = zeroEVMAddress }, "not a usable 0x address"},
		{"aether payTo", func(o *x402.PaymentRequirements) { o.PayTo = pfPayee }, "not a usable 0x address"},
		{"zero amount", func(o *x402.PaymentRequirements) { o.Amount = "0" }, "not a positive number"},
		{"decimal amount", func(o *x402.PaymentRequirements) { o.Amount = "0.005" }, "not a positive number"},
		{"wrong EIP-712 name", func(o *x402.PaymentRequirements) { o.Extra["name"] = "USDC" }, "EIP-712 name"},
		{"wrong scheme", func(o *x402.PaymentRequirements) { o.Scheme = "upto" }, "scheme"},
		{"erc8004 not an object", func(o *x402.PaymentRequirements) { o.Extra["erc8004"] = "8453:1237117" }, "extra.erc8004"},
		{"erc8004 registry", func(o *x402.PaymentRequirements) {
			o.Extra["erc8004"] = map[string]any{"registry": "0x8004A169FB4a3325136EB29fA0ceB6D2e539a432", "agentId": "1"}
		}, "registry"},
		{"erc8004 agent id", func(o *x402.PaymentRequirements) {
			o.Extra["erc8004"] = map[string]any{"registry": "eip155:8453:0x8004A169FB4a3325136EB29fA0ceB6D2e539a432", "agentId": 1237117}
		}, "agentId"},
		{"not the manifest's price", func(o *x402.PaymentRequirements) { o.Amount = "9000" }, "the manifest lists no offer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := (&seller{baseNetwork: x402.NetworkBase, mutateHeader: func(h *x402.PaymentRequired) { tc.mutate(base(h)) }}).start(t)
			rep := newPreflight(srv, fundedChain()).run(context.Background())
			require.False(t, rep.OK)
			require.Contains(t, requireStatus(t, rep, "base-offer", pfFail).Detail, tc.want)
		})
	}
}

func TestPreflight_BaseSepoliaIsATestNetwork(t *testing.T) {
	srv := (&seller{baseNetwork: x402.NetworkBaseSepolia}).start(t)
	rep := newPreflight(srv, fundedChain()).run(context.Background())
	require.True(t, rep.OK)
	require.Contains(t, requireStatus(t, rep, "base-offer", pfWarn).Detail, "test network")
	requireStatus(t, rep, "base-settlement", pfWarn)
}

func TestPreflight_Payee(t *testing.T) {
	srv := (&seller{}).start(t)
	t.Run("no account", func(t *testing.T) {
		rep := newPreflight(srv, &fakeChain{fee: uaeth(40)}).run(context.Background())
		require.False(t, rep.OK)
		require.Contains(t, requireStatus(t, rep, "payee-account", pfFail).Fix, "wallet open-account "+pfPayee)
	})
	t.Run("one uaeth short", func(t *testing.T) {
		rep := newPreflight(srv, &fakeChain{balances: map[string]sdk.Coins{pfPayee: uaeth(40)}, fee: uaeth(40)}).run(context.Background())
		require.False(t, rep.OK)
		require.Contains(t, requireStatus(t, rep, "payee-balance", pfFail).Detail, "holds 40uaeth")
	})
	t.Run("exactly enough", func(t *testing.T) {
		rep := newPreflight(srv, &fakeChain{balances: map[string]sdk.Coins{pfPayee: uaeth(41)}, fee: uaeth(40)}).run(context.Background())
		requireStatus(t, rep, "payee-balance", pfPass)
	})
	t.Run("empty account", func(t *testing.T) {
		rep := newPreflight(srv, &fakeChain{balances: map[string]sdk.Coins{pfPayee: nil}, fee: uaeth(40)}).run(context.Background())
		require.Contains(t, requireStatus(t, rep, "payee-balance", pfFail).Detail, "holds nothing")
	})
	t.Run("no node", func(t *testing.T) {
		p := newPreflight(srv, nil)
		p.ChainErr = fmt.Errorf("connection refused")
		rep := p.run(context.Background())
		require.False(t, rep.OK)
		requireStatus(t, rep, "payee-account", pfFail)
	})
}

func TestPreflight_URL(t *testing.T) {
	srv := (&seller{free: []string{"/help"}}).start(t)
	t.Run("http is refused without --allow-private", func(t *testing.T) {
		p := newPreflight(srv, fundedChain())
		p.AllowPrivate = false
		rep := p.run(context.Background())
		require.False(t, rep.OK)
		requireStatus(t, rep, "url", pfFail)
	})
	t.Run("a private address is refused as the directory refuses it", func(t *testing.T) {
		p := newPreflight(srv, fundedChain())
		p.HTTP, p.Fetch = directory.SafeHTTPClient(false, 5*time.Second), directory.SafeFetcher(false)
		rep := p.run(context.Background())
		require.Contains(t, requireStatus(t, rep, "unpaid-request", pfFail).Fix, "private address")
		require.Contains(t, requireStatus(t, rep, "manifest", pfFail).Fix, "private address")
	})
	t.Run("not a URL", func(t *testing.T) {
		p := newPreflight(srv, fundedChain())
		p.URL = "api.example.com/weather"
		rep := p.run(context.Background())
		require.False(t, rep.OK)
		require.Len(t, rep.Checks, 1)
	})
	t.Run("no free help", func(t *testing.T) {
		rep := newPreflight((&seller{}).start(t), fundedChain()).run(context.Background())
		require.True(t, rep.OK)
		require.Contains(t, requireStatus(t, rep, "free-help", pfWarn).Fix, "--free /help")
	})
}

// cdpKeyFile writes a throwaway Ed25519 key in the two-line form.
func cdpKeyFile(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "cdp-key")
	require.NoError(t, os.WriteFile(path, []byte("test-key-id\n"+base64.StdEncoding.EncodeToString(priv)+"\n"), 0o600))
	return path
}

func TestPreflight_CDPKey(t *testing.T) {
	srv := (&seller{baseNetwork: x402.NetworkBase}).start(t)
	facilitator := func(status int, body string) *httptest.Server {
		f := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/supported" {
				t.Errorf("preflight asked the facilitator %s %s: only GET /supported is allowed", r.Method, r.URL.Path)
			}
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				t.Error("no JWT on the facilitator request")
			}
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}))
		t.Cleanup(f.Close)
		return f
	}
	run := func(f *httptest.Server, keyFile string) *pfReport {
		p := newPreflight(srv, fundedChain())
		p.CDPKeyFile, p.Facilitator = keyFile, f.URL
		return p.run(context.Background())
	}
	supported, _ := json.Marshal(x402.SupportedResponse{Kinds: []x402.SupportedKind{{X402Version: 2, Scheme: x402.SchemeExact, Network: x402.NetworkBase}}})

	t.Run("accepted", func(t *testing.T) {
		rep := run(facilitator(200, string(supported)), cdpKeyFile(t))
		require.True(t, rep.OK)
		require.Contains(t, requireStatus(t, rep, "base-settlement", pfPass).Detail, "test-key-id (EdDSA)")
	})
	t.Run("refused, with Coinbase's reason", func(t *testing.T) {
		rep := run(facilitator(401, `{"errorType":"unauthorized","errorMessage":"IP address not allowed"}`), cdpKeyFile(t))
		require.False(t, rep.OK)
		c := requireStatus(t, rep, "base-settlement", pfFail)
		require.Contains(t, c.Detail, "HTTP 401")
		require.Contains(t, c.Detail, "IP address not allowed")
		require.Contains(t, c.Fix, "IP allowlist")
	})
	t.Run("accepted, but it doesn't settle Base", func(t *testing.T) {
		other, _ := json.Marshal(x402.SupportedResponse{Kinds: []x402.SupportedKind{{X402Version: 2, Scheme: x402.SchemeExact, Network: x402.NetworkBaseSepolia}}})
		rep := run(facilitator(200, string(other)), cdpKeyFile(t))
		requireStatus(t, rep, "base-settlement", pfFail)
	})
	t.Run("a key file others can read", func(t *testing.T) {
		path := cdpKeyFile(t)
		require.NoError(t, os.Chmod(path, 0o644))
		rep := run(facilitator(200, string(supported)), path)
		require.Contains(t, requireStatus(t, rep, "base-settlement", pfFail).Detail, "chmod 600")
	})
	t.Run("a key but no Base offer", func(t *testing.T) {
		p := newPreflight((&seller{}).start(t), fundedChain())
		p.CDPKeyFile, p.Facilitator = cdpKeyFile(t), facilitator(200, string(supported)).URL
		rep := p.run(context.Background())
		require.Contains(t, requireStatus(t, rep, "base-offer", pfFail).Fix, "--base-usdc-price")
	})
}

func TestPreflight_Output(t *testing.T) {
	srv := (&seller{payTo: pfShortPayee, baseNetwork: x402.NetworkBase}).start(t)
	p := newPreflight(srv, fundedChain())
	p.Announcer = ""
	rep := p.run(context.Background())

	var text bytes.Buffer
	rep.print(&text)
	out := text.String()
	require.Contains(t, out, "FAIL  payee-address")
	require.Contains(t, out, "fix: ")
	require.Contains(t, out, "PASS  manifest")
	require.Contains(t, out, "1 failed")
	for _, line := range strings.Split(strings.TrimSpace(out), "\n")[2:] {
		if line == "" || strings.HasPrefix(line, "      ") || strings.Contains(line, "failed,") {
			continue
		}
		require.Regexp(t, `^(PASS|WARN|FAIL)  \S+ +\S`, line)
	}

	bz, err := json.Marshal(rep)
	require.NoError(t, err)
	var back struct {
		URL    string `json:"url"`
		OK     bool   `json:"ok"`
		Checks []struct{ Check, Status, Detail, Fix string }
	}
	require.NoError(t, json.Unmarshal(bz, &back))
	require.False(t, back.OK)
	require.Equal(t, srv.URL, back.URL)
	require.Len(t, back.Checks, len(rep.Checks))
}
