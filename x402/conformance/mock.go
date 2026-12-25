package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/crypto/mldsa65"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

const mockChainID = "aether-1"

// Mock is an in-process seller, facilitator, and discovery catalog.
// Nothing it settles leaves the process.
type Mock struct {
	SellerURL      string
	FacilitatorURL string
	DiscoveryURL   string
	PayTo          string
	Payer          string
	Granter        string
	Price          math.Int
	ChainID        string

	chain   *mockChain
	wallet  *wallet.Wallet
	keyName string
	servers []*httptest.Server
}

type mockChain struct {
	mu       sync.Mutex
	height   int64
	accounts map[string]mockAccount
	txs      map[string]uint32
}

type mockAccount struct {
	number   uint64
	sequence uint64
}

func (c *mockChain) Account(_ context.Context, address string) (uint64, uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.accounts[address]
	if !ok {
		return 0, 0, fmt.Errorf("account %s not found", address)
	}
	return a.number, a.sequence, nil
}

func (c *mockChain) LatestHeight(context.Context) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.height, nil
}

func (c *mockChain) Simulate(context.Context, []byte) (uint64, error) { return 100000, nil }

func (c *mockChain) Broadcast(_ context.Context, txBytes []byte) (string, uint32, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	hash := x402.TxHash(txBytes)
	if _, seen := c.txs[hash]; seen {
		return hash, 19, "tx already exists in cache", nil
	}
	payer, seq, err := mockTxPayer(txBytes)
	if err != nil {
		return hash, 1, err.Error(), nil
	}
	acc, ok := c.accounts[payer]
	if !ok {
		return hash, 1, "account not found", nil
	}
	if seq < acc.sequence {
		return hash, 32, "account sequence mismatch", nil
	}
	acc.sequence = seq + 1
	c.accounts[payer] = acc
	c.txs[hash] = 0
	c.height++
	return hash, 0, "", nil
}

func (c *mockChain) TxResult(_ context.Context, hash string) (bool, uint32, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	code, ok := c.txs[hash]
	return ok, code, "", nil
}

func (c *mockChain) HasFeeAllowance(_ context.Context, granter, grantee string) (bool, error) {
	return granter != "" && grantee != "", nil
}

func mockTxPayer(txBytes []byte) (string, uint64, error) {
	var raw txtypes.TxRaw
	var body txtypes.TxBody
	var auth txtypes.AuthInfo
	if err := raw.Unmarshal(txBytes); err != nil {
		return "", 0, err
	}
	if err := body.Unmarshal(raw.BodyBytes); err != nil {
		return "", 0, err
	}
	if err := auth.Unmarshal(raw.AuthInfoBytes); err != nil {
		return "", 0, err
	}
	if len(body.Messages) != 1 || len(auth.SignerInfos) != 1 {
		return "", 0, fmt.Errorf("not a one-message send")
	}
	enc := app.MakeEncodingConfig()
	var msg sdk.Msg
	if err := enc.InterfaceRegistry.UnpackAny(body.Messages[0], &msg); err != nil {
		return "", 0, err
	}
	send, ok := msg.(*banktypes.MsgSend)
	if !ok {
		return "", 0, fmt.Errorf("not a send")
	}
	return send.FromAddress, auth.SignerInfos[0].Sequence, nil
}

// StartMock boots the in-process seller, facilitator, and catalog.
// dir holds the ephemeral payer keyring and is the caller's to clean up.
func StartMock(dir string) (*Mock, error) {
	setPrefixes()
	payeeKey, err := mldsa.GenPrivKey()
	if err != nil {
		return nil, err
	}
	payTo := sdk.AccAddress(payeeKey.PubKey().Address()).String()
	granterKey, err := mldsa.GenPrivKey()
	if err != nil {
		return nil, err
	}
	granter := sdk.AccAddress(granterKey.PubKey().Address()).String()
	return startMock(payeeKey, payTo, granter, dir)
}

func startMock(payeeKey *mldsa.PrivKey, payTo, granter, dir string) (*Mock, error) {
	if dir == "" {
		return nil, fmt.Errorf("mock keyring directory is required")
	}
	w, keyName, payer, err := NewMemoryWallet(dir)
	if err != nil {
		return nil, err
	}
	chain := &mockChain{
		height: 100,
		accounts: map[string]mockAccount{
			payer: {number: 1, sequence: 0},
		},
		txs: map[string]uint32{},
	}
	sponsor, err := x402.ParseFeeSponsorship(granter, 1000, 400000, 10, 5)
	if err != nil {
		return nil, err
	}
	fac := x402.NewFacilitator(mockChainID, chain)
	fac.Sponsor = sponsor
	fac.PollInterval = 5 * time.Millisecond
	fac.SettleTimeout = 2 * time.Second
	fac.RebroadcastEvery = 50 * time.Millisecond

	offerKey, err := mldsa65.Generate()
	if err != nil {
		return nil, err
	}
	price := math.NewInt(1000)
	lookup := func(hash string) (*wallet.TransactionDetail, error) {
		found, code, _, err := chain.TxResult(context.Background(), hash)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("%w: %s", wallet.ErrTransactionNotFound, hash)
		}
		return &wallet.TransactionDetail{Hash: hash, Code: code}, nil
	}
	pw, err := paywall.New(paywall.Config{
		PayTo: payTo, Price: price, Network: mockChainID,
		Description: "x402check mock seller", MimeType: "application/json",
		Lookup: lookup, Now: time.Now,
		Exact: &paywall.ExactConfig{Settler: fac, Service: "x402check", Sponsor: sponsor},
		Receipts: &paywall.ReceiptConfig{Sign: func(msg []byte) ([]byte, []byte, error) {
			sig, err := payeeKey.Sign(msg)
			return sig, payeeKey.PubKey().Bytes(), err
		}},
		OfferReceipts: &paywall.OfferReceiptConfig{
			Key: offerKey,
			Authorize: func(msg []byte) ([]byte, []byte, error) {
				sig, err := payeeKey.Sign(msg)
				return sig, payeeKey.PubKey().Bytes(), err
			},
		},
	})
	if err != nil {
		return nil, err
	}

	m := &Mock{
		PayTo: payTo, Payer: payer, Granter: granter, Price: price, ChainID: mockChainID,
		chain: chain, wallet: w, keyName: keyName,
	}

	seller := httptest.NewServer(pw.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})))
	facSrv := httptest.NewServer(facilitatorHandler(fac))
	disc := httptest.NewServer(discoveryHandler(seller.URL+"/", payTo, price.String()))
	m.servers = []*httptest.Server{seller, facSrv, disc}
	m.SellerURL = seller.URL + "/"
	m.FacilitatorURL = facSrv.URL
	m.DiscoveryURL = disc.URL
	return m, nil
}

// Close shuts the mock servers down.
func (m *Mock) Close() {
	for _, s := range m.servers {
		s.Close()
	}
}

// Signer is a WalletSigner that reads account state from the mock chain.
func (m *Mock) Signer() WalletSigner {
	return WalletSigner{
		Wallet: m.wallet, KeyName: m.keyName, ChainID: m.ChainID,
		AccountFn: func() (Account, error) {
			n, seq, err := m.chain.Account(context.Background(), m.Payer)
			if err != nil {
				return Account{}, err
			}
			h, err := m.chain.LatestHeight(context.Background())
			if err != nil {
				return Account{}, err
			}
			return Account{Address: m.Payer, AccountNumber: n, Sequence: seq, Height: h}, nil
		},
	}
}

func facilitatorHandler(f *x402.Facilitator) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /supported", func(w http.ResponseWriter, r *http.Request) {
		writeMockJSON(w, http.StatusOK, f.Supported())
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeMockJSON(w, http.StatusOK, map[string]any{"ok": true, "network": x402.Network(f.ChainID)})
	})
	mux.HandleFunc("POST /verify", func(w http.ResponseWriter, r *http.Request) {
		var req x402.VerifyRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeMockJSON(w, http.StatusBadRequest, x402.VerifyResponse{InvalidReason: x402.ReasonPayload})
			return
		}
		writeMockJSON(w, http.StatusOK, f.Verify(r.Context(), req.PaymentPayload, req.PaymentRequirements))
	})
	mux.HandleFunc("POST /settle", func(w http.ResponseWriter, r *http.Request) {
		var req x402.VerifyRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeMockJSON(w, http.StatusBadRequest, x402.SettleResponse{ErrorReason: x402.ReasonPayload, Network: x402.Network(f.ChainID)})
			return
		}
		writeMockJSON(w, http.StatusOK, f.Settle(r.Context(), req.PaymentPayload, req.PaymentRequirements))
	})
	return mux
}

func discoveryHandler(resource, payTo, amount string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/discovery/resources", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "use GET", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		limit := 20
		offset := 0
		if raw := q.Get("limit"); raw != "" {
			n, err := atoiPositive(raw)
			if err != nil || n < 1 || n > 100 {
				http.Error(w, "limit must be 1 to 100", http.StatusBadRequest)
				return
			}
			limit = n
		}
		if raw := q.Get("offset"); raw != "" {
			n, err := atoiNonNeg(raw)
			if err != nil {
				http.Error(w, "offset must be a non-negative integer", http.StatusBadRequest)
				return
			}
			offset = n
		}
		item := DiscoveryItem{
			Resource: resource, Type: "http", X402Version: x402.Version,
			Accepts: []DiscoveryAccept{{
				Scheme: x402.SchemeExact, Network: x402.Network(mockChainID),
				Amount: amount, Asset: "uaeth", PayTo: payTo, MaxTimeoutSeconds: 60,
				Extra: map[string]any{"symbol": "AETH", "decimals": 6},
			}},
			LastUpdated: time.Now().UTC().Format(time.RFC3339),
			Description: "x402check mock seller",
			ServiceName: "x402check",
		}
		items := []DiscoveryItem{item, item}
		items[1].Resource = resource + "other"
		items[1].ServiceName = "other"
		if net := q.Get("network"); net != "" {
			items = filterDiscovery(items, func(a DiscoveryAccept) bool { return a.Network == net })
		}
		if pay := q.Get("payTo"); pay != "" {
			items = filterDiscovery(items, func(a DiscoveryAccept) bool { return a.PayTo == pay })
		}
		total := len(items)
		if offset > total {
			offset = total
		}
		end := offset + limit
		if end > total {
			end = total
		}
		page := items[offset:end]
		if page == nil {
			page = []DiscoveryItem{}
		}
		writeMockJSON(w, http.StatusOK, DiscoveryList{
			X402Version: x402.Version, Items: page,
			Pagination: &DiscoveryPage{Limit: limit, Offset: offset, Total: total},
		})
	})
	return mux
}

func writeMockJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func atoiPositive(s string) (int, error) {
	var n int
	_, err := fmt.Sscanf(s, "%d", &n)
	return n, err
}

func atoiNonNeg(s string) (int, error) {
	n, err := atoiPositive(s)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("bad integer")
	}
	return n, nil
}

func filterDiscovery(items []DiscoveryItem, keep func(DiscoveryAccept) bool) []DiscoveryItem {
	out := make([]DiscoveryItem, 0, len(items))
	for _, it := range items {
		next := it
		next.Accepts = nil
		for _, a := range it.Accepts {
			if keep(a) {
				next.Accepts = append(next.Accepts, a)
			}
		}
		if len(next.Accepts) > 0 {
			out = append(out, next)
		}
	}
	return out
}
