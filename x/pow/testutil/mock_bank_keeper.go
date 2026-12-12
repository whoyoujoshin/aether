package testutil

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

// MockBankKeeper is a minimal in-memory stand-in for types.BankKeeper,
// letting keeper tests assert exactly what was minted/sent without
// spinning up a real bank module.
type MockBankKeeper struct {
	MintCalls []MintCall
	SendCalls []SendCall
	BurnCalls []BurnCall

	// Balances are account balances for SendCoins and GetAllBalances.
	Balances map[string]sdk.Coins

	MintErr error
	SendErr error
	BurnErr error
}
type MintCall struct {
	Module string
	Coins  sdk.Coins
}

type SendCall struct {
	SenderModule    string
	SenderAddr      sdk.AccAddress
	RecipientAddr   sdk.AccAddress
	RecipientModule string
	Coins           sdk.Coins
}

func NewMockBankKeeper() *MockBankKeeper {
	return &MockBankKeeper{}
}

func (m *MockBankKeeper) MintCoins(ctx context.Context, moduleName string, amt sdk.Coins) error {
	if m.MintErr != nil {
		return m.MintErr
	}
	m.MintCalls = append(m.MintCalls, MintCall{Module: moduleName, Coins: amt})
	return nil
}

func (m *MockBankKeeper) SendCoinsFromModuleToAccount(ctx context.Context, senderModule string, recipientAddr sdk.AccAddress, amt sdk.Coins) error {
	if m.SendErr != nil {
		return m.SendErr
	}
	m.SendCalls = append(m.SendCalls, SendCall{SenderModule: senderModule, RecipientAddr: recipientAddr, Coins: amt})
	return nil
}

func (m *MockBankKeeper) SendCoinsFromModuleToModule(ctx context.Context, senderModule, recipientModule string, amt sdk.Coins) error {
	if m.SendErr != nil {
		return m.SendErr
	}
	m.SendCalls = append(m.SendCalls, SendCall{SenderModule: senderModule, RecipientModule: recipientModule, Coins: amt})
	return nil
}

type BurnCall struct {
	Module string
	Coins  sdk.Coins
}

func (m *MockBankKeeper) BurnCoins(ctx context.Context, moduleName string, amt sdk.Coins) error {
	if m.BurnErr != nil {
		return m.BurnErr
	}
	m.BurnCalls = append(m.BurnCalls, BurnCall{Module: moduleName, Coins: amt})
	return nil
}

func (m *MockBankKeeper) SendCoins(ctx context.Context, fromAddr, toAddr sdk.AccAddress, amt sdk.Coins) error {
	if m.SendErr != nil {
		return m.SendErr
	}
	if m.Balances == nil {
		m.Balances = map[string]sdk.Coins{}
	}
	from := m.Balances[string(fromAddr)]
	left, neg := from.SafeSub(amt...)
	if neg {
		return sdkerrors.ErrInsufficientFunds
	}
	m.Balances[string(fromAddr)] = left
	m.Balances[string(toAddr)] = m.Balances[string(toAddr)].Add(amt...)
	m.SendCalls = append(m.SendCalls, SendCall{SenderAddr: fromAddr, RecipientAddr: toAddr, Coins: amt})
	return nil
}

func (m *MockBankKeeper) GetAllBalances(ctx context.Context, addr sdk.AccAddress) sdk.Coins {
	return m.Balances[string(addr)]
}
