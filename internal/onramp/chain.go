package onramp

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/opener"
	"github.com/whoyoujoshin/aether/wallet"
)

// Chain is the aether-1 side: account lookup, treasury balance, sends.
type Chain interface {
	AccountExists(ctx context.Context, address string) (bool, error)
	TreasuryUAETH(ctx context.Context) (int64, error)
	TreasuryAddress() string
	SendAETH(ctx context.Context, to string, uaeth int64, memo string) (string, error)
	OpenAccount(ctx context.Context, address string) (string, error)
}

// LiveChain talks to a node and signs from the treasury keyring.
type LiveChain struct {
	mu        sync.Mutex
	client    *wallet.Client
	wal       *wallet.Wallet
	fromKey   string
	fromAddr  string
	chainID   string
	fees      wallet.FeeSetting
	openerURL string
	http      *http.Client
	seq       uint64
	accNum    uint64
	seqReady  bool
}

// NewLiveChain opens gRPC and records the treasury account.
func NewLiveChain(client *wallet.Client, wal *wallet.Wallet, fromKey, chainID, openerURL string, fees wallet.FeeSetting) (*LiveChain, error) {
	acc, err := wal.GetAccount(fromKey)
	if err != nil {
		return nil, err
	}
	return &LiveChain{client: client, wal: wal, fromKey: fromKey, fromAddr: acc.Address, chainID: chainID, fees: fees, openerURL: openerURL, http: &http.Client{Timeout: 30 * time.Second}}, nil
}

func (c *LiveChain) TreasuryAddress() string { return c.fromAddr }

func (c *LiveChain) AccountExists(ctx context.Context, address string) (bool, error) {
	_, _, err := c.client.GetAccountInfo(address)
	if err == nil {
		return true, nil
	}
	if status.Code(err) == codes.NotFound || strings.Contains(err.Error(), "not found") {
		return false, nil
	}
	return false, err
}

func (c *LiveChain) TreasuryUAETH(ctx context.Context) (int64, error) {
	coins, err := c.client.GetBalance(c.fromAddr)
	if err != nil {
		return 0, err
	}
	return coins.AmountOf(wallet.BaseDenom).Int64(), nil
}

func (c *LiveChain) OpenAccount(ctx context.Context, address string) (string, error) {
	exists, err := c.AccountExists(ctx, address)
	if err != nil {
		return "", err
	}
	if exists {
		return "", nil
	}
	if c.openerURL != "" {
		reply, err := opener.Ask(ctx, c.http, c.openerURL, address)
		if err != nil {
			return "", err
		}
		return reply.TxHash, nil
	}
	// A bank send to an address with no account creates it. Opening dust
	// is folded into the AETH delivery; this path is only used when the
	// caller wants the account present first.
	return c.SendAETH(ctx, address, 1_000, "onramp-open")
}

func (c *LiveChain) SendAETH(ctx context.Context, to string, uaeth int64, memo string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.seqReady {
		n, seq, err := c.client.GetAccountInfo(c.fromAddr)
		if err != nil {
			return "", fmt.Errorf("treasury account: %w", err)
		}
		c.accNum, c.seq, c.seqReady = n, seq, true
	}
	const gas = 400_000
	fee, err := c.client.Fee(ctx, c.fees, gas, wallet.BaseDenom)
	if err != nil {
		return "", err
	}
	amount := sdk.NewCoins(sdk.NewCoin(wallet.BaseDenom, math.NewInt(uaeth)))
	signed, err := c.wal.BuildAndSignSendTx(c.fromKey, c.fromAddr, to, amount, wallet.TxParams{
		ChainID: c.chainID, AccountNumber: c.accNum, Sequence: c.seq, GasLimit: gas, Fees: fee, Memo: memo,
	})
	if err != nil {
		return "", err
	}
	res, err := c.client.BroadcastTx(signed)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", fmt.Errorf("send refused: %s", res.RawLog)
	}
	c.seq++
	return res.TxHash, nil
}

// SandboxChain is an in-memory aether-1 for --sandbox.
type SandboxChain struct {
	mu       sync.Mutex
	accounts map[string]bool
	treasury int64
	addr     string
	n        int
}

func NewSandboxChain(treasuryUAETH int64) *SandboxChain {
	if treasuryUAETH <= 0 {
		treasuryUAETH = 5_000_000 * uaethPerAETH
	}
	return &SandboxChain{accounts: map[string]bool{}, treasury: treasuryUAETH, addr: "aether15vqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqplqstmelc"}
}

func (c *SandboxChain) TreasuryAddress() string { return c.addr }

func (c *SandboxChain) AccountExists(_ context.Context, address string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.accounts[address], nil
}

func (c *SandboxChain) TreasuryUAETH(_ context.Context) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.treasury, nil
}

func (c *SandboxChain) OpenAccount(_ context.Context, address string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accounts[address] {
		return "", nil
	}
	if c.treasury < 1_000 {
		return "", fmt.Errorf("sandbox treasury empty")
	}
	c.treasury -= 1_000
	c.accounts[address] = true
	c.n++
	return fmt.Sprintf("SANDBOXOPEN%04d", c.n), nil
}

func (c *SandboxChain) SendAETH(_ context.Context, to string, uaeth int64, _ string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if uaeth <= 0 || c.treasury < uaeth {
		return "", fmt.Errorf("sandbox treasury cannot send %d uaeth", uaeth)
	}
	c.treasury -= uaeth
	c.accounts[to] = true
	c.n++
	return fmt.Sprintf("SANDBOXAETH%04d", c.n), nil
}

// SetTreasury lets tests trip the circuit breaker.
func (c *SandboxChain) SetTreasury(uaeth int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.treasury = uaeth
}
