package refunds

import (
	"context"
	"fmt"
	"sync"

	"cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// Sender pays a refund. Sign is separate from Submit so the signed
// bytes can be stored before they are broadcast: a retry re-sends the
// same transaction, which the chain includes at most once.
type Sender interface {
	Sign(to string, amount math.Int, denom, memo string) (txBytes []byte, sequence uint64, err error)
	Submit(txBytes []byte, sequence uint64) (txHash string, pending bool, err error)
}

// MockSender records payouts in memory. Tests use it; it never talks
// to a chain.
type MockSender struct {
	mu    sync.Mutex
	Sends []MockSend
	Fail  error
	seq   uint64
}

// MockSend is one Sign the mock accepted.
type MockSend struct {
	To, Amount, Denom, Memo string
	TxBytes                 []byte
}

func (m *MockSender) Sign(to string, amount math.Int, denom, memo string) ([]byte, uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return nil, 0, m.Fail
	}
	m.seq++
	bz := []byte(fmt.Sprintf("mock-refund-%d-%s-%s-%s", m.seq, to, amount.String(), memo))
	m.Sends = append(m.Sends, MockSend{To: to, Amount: amount.String(), Denom: denom, Memo: memo, TxBytes: bz})
	return bz, m.seq, nil
}

func (m *MockSender) Submit(txBytes []byte, sequence uint64) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return "", false, m.Fail
	}
	return wallet.TxHash(wallet.SignedTx{Bytes: txBytes}), false, nil
}

// Count is how many payouts Sign accepted.
func (m *MockSender) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.Sends)
}

// ChainSender pays refunds as Aether bank sends from a keyring account,
// using the same payout path prepaid withdrawals use.
type ChainSender struct {
	Payout *paywall.ChainPayout
}

func (c *ChainSender) Sign(to string, amount math.Int, denom, memo string) ([]byte, uint64, error) {
	if c.Payout == nil {
		return nil, 0, fmt.Errorf("refunds: no payout account")
	}
	if denom != "" && c.Payout.Denom != "" && denom != c.Payout.Denom {
		return nil, 0, fmt.Errorf("refunds: payout denom %s cannot pay %s", c.Payout.Denom, denom)
	}
	return c.Payout.Sign(to, amount, memo)
}

func (c *ChainSender) Submit(txBytes []byte, sequence uint64) (string, bool, error) {
	st, err := c.Payout.Submit(txBytes, sequence)
	if err != nil {
		return "", false, err
	}
	hash := wallet.TxHash(wallet.SignedTx{Bytes: txBytes})
	switch st.Status {
	case paywall.PayoutConfirmed:
		return hash, false, nil
	case paywall.PayoutPending:
		return hash, true, nil
	case paywall.PayoutFailed:
		return hash, false, fmt.Errorf("refund payout failed: %s", st.Log)
	case paywall.PayoutSequenceSpent:
		return hash, false, fmt.Errorf("refund payout sequence spent")
	default:
		return hash, true, nil
	}
}

// ClaimLookup is the optional exact-settlement claim check.
type ClaimLookup interface {
	Get(ctx context.Context, network, hash string) (claimNetwork, payer string, settled bool, found bool, err error)
}
