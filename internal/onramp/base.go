package onramp

import (
	"context"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"

	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/x402"
)

// TransferTopic is keccak256("Transfer(address,address,uint256)").
const TransferTopic = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"

// BasePayment is a verified USDC transfer on Base.
type BasePayment struct {
	TxHash string
	From   string
	To     string
	Amount int64 // USDC micros
}

// BaseVerifier checks a Base transaction paid USDC to payTo.
type BaseVerifier interface {
	Verify(ctx context.Context, txHash, payTo string, minMicros int64) (BasePayment, error)
	FindByAmount(ctx context.Context, payTo string, micros int64) (BasePayment, bool, error)
}

// RPCVerifier reads receipts from a Base JSON-RPC endpoint.
type RPCVerifier struct {
	RPC     *erc8004.RPC
	Network string
	USDC    string
}

func NewRPCVerifier(rpcURL, network string) (*RPCVerifier, error) {
	caip, ok := x402.EVMNetworkByName(network)
	if !ok {
		return nil, fmt.Errorf("unknown Base network %q", network)
	}
	asset, ok := x402.EVMUSDC(caip)
	if !ok {
		return nil, fmt.Errorf("no USDC for %s", caip)
	}
	if rpcURL == "" {
		if caip == x402.NetworkBaseSepolia {
			rpcURL = "https://sepolia.base.org"
		} else {
			rpcURL = "https://mainnet.base.org"
		}
	}
	return &RPCVerifier{RPC: &erc8004.RPC{URL: rpcURL}, Network: caip, USDC: asset.Address}, nil
}

type evmReceipt struct {
	Status string `json:"status"`
	Logs   []struct {
		Address string   `json:"address"`
		Topics  []string `json:"topics"`
		Data    string   `json:"data"`
	} `json:"logs"`
}

func (v *RPCVerifier) Verify(ctx context.Context, txHash, payTo string, minMicros int64) (BasePayment, error) {
	txHash = normalizeTxHash(txHash)
	if txHash == "" {
		return BasePayment{}, fmt.Errorf("%w: empty tx hash", ErrPaymentMismatch)
	}
	var rec *evmReceipt
	if err := v.RPC.Call(ctx, "eth_getTransactionReceipt", &rec, txHash); err != nil {
		return BasePayment{}, err
	}
	if rec == nil {
		return BasePayment{}, fmt.Errorf("%w: transaction not mined yet", ErrPaymentMismatch)
	}
	if rec.Status != "0x1" {
		return BasePayment{}, fmt.Errorf("%w: transaction failed", ErrPaymentMismatch)
	}
	wantTo := strings.ToLower(payTo)
	wantToken := strings.ToLower(v.USDC)
	for _, lg := range rec.Logs {
		if strings.ToLower(lg.Address) != wantToken {
			continue
		}
		if len(lg.Topics) < 3 || !strings.EqualFold(lg.Topics[0], TransferTopic) {
			continue
		}
		to := topicAddress(lg.Topics[2])
		if to != wantTo {
			continue
		}
		amt, err := parseHexAmount(lg.Data)
		if err != nil {
			continue
		}
		if amt < minMicros {
			return BasePayment{}, fmt.Errorf("%w: paid %d USDC micros, need %d", ErrPaymentMismatch, amt, minMicros)
		}
		return BasePayment{TxHash: txHash, From: topicAddress(lg.Topics[1]), To: to, Amount: amt}, nil
	}
	return BasePayment{}, fmt.Errorf("%w: no USDC transfer to %s", ErrPaymentMismatch, payTo)
}

func (v *RPCVerifier) FindByAmount(ctx context.Context, payTo string, micros int64) (BasePayment, bool, error) {
	// Automatic detection uses a recent log window. A missed window is
	// not a failure: the buyer can still submit the hash.
	var latest string
	if err := v.RPC.Call(ctx, "eth_blockNumber", &latest); err != nil {
		return BasePayment{}, false, err
	}
	head, ok := new(big.Int).SetString(strings.TrimPrefix(latest, "0x"), 16)
	if !ok {
		return BasePayment{}, false, fmt.Errorf("unreadable block number")
	}
	from := new(big.Int).Sub(head, big.NewInt(2_000))
	if from.Sign() < 0 {
		from = big.NewInt(0)
	}
	filter := map[string]any{
		"fromBlock": "0x" + from.Text(16),
		"toBlock":   latest,
		"address":   v.USDC,
		"topics":    []any{TransferTopic, nil, addressTopic(payTo)},
	}
	var logs []struct {
		TransactionHash string   `json:"transactionHash"`
		Topics          []string `json:"topics"`
		Data            string   `json:"data"`
	}
	if err := v.RPC.Call(ctx, "eth_getLogs", &logs, filter); err != nil {
		return BasePayment{}, false, err
	}
	for _, lg := range logs {
		amt, err := parseHexAmount(lg.Data)
		if err != nil || amt != micros {
			continue
		}
		fromAddr := ""
		if len(lg.Topics) > 1 {
			fromAddr = topicAddress(lg.Topics[1])
		}
		return BasePayment{TxHash: strings.ToLower(lg.TransactionHash), From: fromAddr, To: strings.ToLower(payTo), Amount: amt}, true, nil
	}
	return BasePayment{}, false, nil
}

func normalizeTxHash(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	if !strings.HasPrefix(h, "0x") && !strings.HasPrefix(h, "0X") {
		h = "0x" + h
	}
	return strings.ToLower(h)
}

func topicAddress(topic string) string {
	topic = strings.TrimPrefix(strings.ToLower(topic), "0x")
	if len(topic) < 40 {
		return ""
	}
	return "0x" + topic[len(topic)-40:]
}

func addressTopic(addr string) string {
	addr = strings.TrimPrefix(strings.ToLower(addr), "0x")
	return "0x" + strings.Repeat("0", 24) + addr
}

func parseHexAmount(data string) (int64, error) {
	data = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(data)), "0x")
	if data == "" {
		return 0, fmt.Errorf("empty amount")
	}
	n, ok := new(big.Int).SetString(data, 16)
	if !ok || !n.IsInt64() {
		return 0, fmt.Errorf("amount overflow")
	}
	return n.Int64(), nil
}

// SandboxVerifier accepts hashes the sandbox itself minted.
type SandboxVerifier struct {
	paid map[string]BasePayment
}

func NewSandboxVerifier() *SandboxVerifier {
	return &SandboxVerifier{paid: map[string]BasePayment{}}
}

func (v *SandboxVerifier) Record(p BasePayment) {
	v.paid[strings.ToLower(p.TxHash)] = p
}

func (v *SandboxVerifier) Verify(_ context.Context, txHash, payTo string, minMicros int64) (BasePayment, error) {
	p, ok := v.paid[strings.ToLower(normalizeTxHash(txHash))]
	if !ok {
		// Also accept the hash without 0x as stored.
		p, ok = v.paid[strings.ToLower(txHash)]
	}
	if !ok {
		return BasePayment{}, fmt.Errorf("%w: unknown sandbox payment", ErrPaymentMismatch)
	}
	if !strings.EqualFold(p.To, payTo) || p.Amount < minMicros {
		return BasePayment{}, ErrPaymentMismatch
	}
	return p, nil
}

func (v *SandboxVerifier) FindByAmount(_ context.Context, payTo string, micros int64) (BasePayment, bool, error) {
	for _, p := range v.paid {
		if strings.EqualFold(p.To, payTo) && p.Amount == micros {
			return p, true, nil
		}
	}
	return BasePayment{}, false, nil
}

func hexAmount(n int64) string {
	return "0x" + hex.EncodeToString(big.NewInt(n).Bytes())
}
