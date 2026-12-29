package erc8004

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// RPC is an EVM JSON-RPC endpoint (https://mainnet.base.org, say).
type RPC struct {
	URL  string
	HTTP *http.Client
	id   atomic.Int64
}

const maxRPCResponse = 4 << 20

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message) }

func (c *RPC) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Call runs method with params and decodes its result into out.
func (c *RPC) Call(ctx context.Context, method string, out any, params ...any) error {
	if params == nil {
		params = []any{}
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id.Add(1), "method": method, "params": params})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	bz, err := io.ReadAll(io.LimitReader(resp.Body, maxRPCResponse))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return fmt.Errorf("%s: HTTP 429: %w", method, ErrRateLimited)
	}
	var r struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if err := json.Unmarshal(bz, &r); err != nil {
		return fmt.Errorf("%s: HTTP %d: %s", method, resp.StatusCode, strings.TrimSpace(string(bz[:min(len(bz), 200)])))
	}
	if r.Error != nil {
		return fmt.Errorf("%s: %w", method, r.Error)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(r.Result, out)
}

func hexBig(s string) (*big.Int, error) {
	v, ok := new(big.Int).SetString(strings.TrimPrefix(s, "0x"), 16)
	if !ok || !strings.HasPrefix(s, "0x") {
		return nil, fmt.Errorf("not a hex quantity: %q", s)
	}
	return v, nil
}

func (c *RPC) quantity(ctx context.Context, method string, params ...any) (*big.Int, error) {
	var s string
	if err := c.Call(ctx, method, &s, params...); err != nil {
		return nil, err
	}
	return hexBig(s)
}

// ChainID is the endpoint's chain.
func (c *RPC) ChainID(ctx context.Context) (uint64, error) {
	v, err := c.quantity(ctx, "eth_chainId")
	if err != nil {
		return 0, err
	}
	return v.Uint64(), nil
}

// CallContract runs eth_call against the latest block.
func (c *RPC) CallContract(ctx context.Context, to string, data []byte) ([]byte, error) {
	var s string
	err := c.Call(ctx, "eth_call", &s, map[string]string{"to": to, "data": "0x" + hex.EncodeToString(data)}, "latest")
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(strings.TrimPrefix(s, "0x"))
}

// PendingNonce is from's next nonce, counting its pending transactions.
func (c *RPC) PendingNonce(ctx context.Context, from string) (uint64, error) {
	v, err := c.quantity(ctx, "eth_getTransactionCount", from, "pending")
	if err != nil {
		return 0, err
	}
	return v.Uint64(), nil
}

// Balance is addr's balance in wei.
func (c *RPC) Balance(ctx context.Context, addr string) (*big.Int, error) {
	return c.quantity(ctx, "eth_getBalance", addr, "latest")
}

// Fees suggests EIP-1559 fees: the node's priority fee and twice the
// latest base fee plus it, as wallets do.
func (c *RPC) Fees(ctx context.Context) (tip, max *big.Int, err error) {
	tip, err = c.quantity(ctx, "eth_maxPriorityFeePerGas")
	if err != nil {
		return nil, nil, err
	}
	var block struct {
		BaseFee string `json:"baseFeePerGas"`
	}
	if err := c.Call(ctx, "eth_getBlockByNumber", &block, "latest", false); err != nil {
		return nil, nil, err
	}
	base, err := hexBig(block.BaseFee)
	if err != nil {
		return nil, nil, err
	}
	return tip, new(big.Int).Add(new(big.Int).Mul(base, big.NewInt(2)), tip), nil
}

// EstimateGas estimates a call's gas; an error carries the revert reason.
func (c *RPC) EstimateGas(ctx context.Context, from, to string, data []byte) (uint64, error) {
	v, err := c.quantity(ctx, "eth_estimateGas", map[string]string{"from": from, "to": to, "data": "0x" + hex.EncodeToString(data)})
	if err != nil {
		return 0, err
	}
	return v.Uint64(), nil
}

// SendRaw broadcasts a signed transaction and returns its hash.
func (c *RPC) SendRaw(ctx context.Context, raw []byte) (string, error) {
	var h string
	err := c.Call(ctx, "eth_sendRawTransaction", &h, "0x"+hex.EncodeToString(raw))
	return h, err
}

// Receipt is a mined transaction's status (true: success); found is false
// while it isn't mined.
func (c *RPC) Receipt(ctx context.Context, hash string) (found, ok bool, err error) {
	var r *struct {
		Status string `json:"status"`
	}
	if err := c.Call(ctx, "eth_getTransactionReceipt", &r, hash); err != nil {
		return false, false, err
	}
	if r == nil {
		return false, false, nil
	}
	return true, r.Status == "0x1", nil
}

// TokenURI is agentID's registration URI from the identity registry.
func (c *RPC) TokenURI(ctx context.Context, identity string, agentID *big.Int) (string, error) {
	out, err := c.CallContract(ctx, identity, TokenURICall(agentID))
	if err != nil {
		return "", err
	}
	return decodeString(out)
}

// MayGiveFeedback reports whether the registry would take from's
// feedback on agentID: false if from owns or operates the agent.
func (c *RPC) MayGiveFeedback(ctx context.Context, identity, from string, agentID *big.Int) (bool, error) {
	data, err := IsAuthorizedOrOwnerCall(from, agentID)
	if err != nil {
		return false, err
	}
	out, err := c.CallContract(ctx, identity, data)
	if err != nil {
		return false, err
	}
	if len(out) != 32 {
		return false, fmt.Errorf("isAuthorizedOrOwner returned %d bytes", len(out))
	}
	return out[31] == 0, nil
}

// Registration is the part of an agent's registration file this package
// reads.
type Registration struct {
	Name     string    `json:"name"`
	Services []Service `json:"services"`
	// Endpoints is the name early drafts gave services.
	Endpoints []Service `json:"endpoints"`
}

// Service is one entry of a registration file's services.
type Service struct {
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
	Version  string `json:"version,omitempty"`
}

const maxRegistration = 64 << 10

// FetchRegistration reads a registration file from an https URL or a
// data:application/json URI. Other schemes (ipfs:, http:) are refused.
func FetchRegistration(ctx context.Context, client *http.Client, uri string) (*Registration, error) {
	var bz []byte
	switch {
	case strings.HasPrefix(uri, "data:"):
		meta, data, ok := strings.Cut(strings.TrimPrefix(uri, "data:"), ",")
		if !ok || !strings.HasPrefix(meta, "application/json") {
			return nil, errors.New("data URI isn't application/json")
		}
		if strings.HasSuffix(meta, ";base64") {
			b, err := base64.StdEncoding.DecodeString(data)
			if err != nil {
				return nil, fmt.Errorf("data URI: %w", err)
			}
			bz = b
		} else {
			s, err := url.PathUnescape(data)
			if err != nil {
				return nil, fmt.Errorf("data URI: %w", err)
			}
			bz = []byte(s)
		}
	case strings.HasPrefix(uri, "https://"):
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
		if err != nil {
			return nil, err
		}
		if client == nil {
			client = registrationClient(20 * time.Second)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s answered %d", uri, resp.StatusCode)
		}
		bz, err = io.ReadAll(io.LimitReader(resp.Body, maxRegistration+1))
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("registration URI %q: only https and data URIs are read", truncate(uri, 80))
	}
	if len(bz) > maxRegistration {
		return nil, errors.New("registration file over 64 KB")
	}
	var r Registration
	if err := json.Unmarshal(bz, &r); err != nil {
		return nil, fmt.Errorf("registration file: %w", err)
	}
	return &r, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// ListsAetherAccount reports whether the registration names account as
// its Aether service: {"name": "aether", "endpoint": account}. That is the
// EVM side of a link.
func (r *Registration) ListsAetherAccount(account string) bool {
	for _, s := range append(append([]Service{}, r.Services...), r.Endpoints...) {
		if strings.EqualFold(strings.TrimSpace(s.Name), "aether") && strings.TrimSpace(s.Endpoint) == account {
			return true
		}
	}
	return false
}
