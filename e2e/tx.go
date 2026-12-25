package e2e

import (
	"context"
	"fmt"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

func (s *Stack) waitTx(hash string) error {
	deadline := time.Now().Add(30 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		d, err := s.Client.GetTransactionByHash(hash)
		if err == nil {
			if d.Code != 0 {
				return fmt.Errorf("tx %s failed code %d: %s", hash, d.Code, d.RawLog)
			}
			return nil
		}
		last = err
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("tx %s not in a block: %v", hash, last)
}

func (s *Stack) txParams(from Account, gas uint64, memo string, timeout uint64) (wallet.TxParams, error) {
	num, seq, err := s.Client.GetAccountInfo(from.Address)
	if err != nil {
		return wallet.TxParams{}, err
	}
	fee, err := s.Client.Fee(context.Background(), wallet.FeeSetting{GasPrice: minGasPrice, Tip: 1}, gas, "uaeth")
	if err != nil {
		fee = sdk.NewCoins(sdk.NewInt64Coin("uaeth", 40))
	}
	return wallet.TxParams{
		ChainID:       chainID,
		AccountNumber: num,
		Sequence:      seq,
		GasLimit:      gas,
		Fees:          fee,
		Memo:          memo,
		TimeoutHeight: timeout,
	}, nil
}

// Send broadcasts a bank send and waits for the block.
func (s *Stack) Send(from Account, to, amount, memo string) (string, error) {
	coins, err := sdk.ParseCoinsNormalized(amount)
	if err != nil {
		return "", err
	}
	params, err := s.txParams(from, sendGas, memo, 0)
	if err != nil {
		return "", err
	}
	signed, err := s.Wallet.BuildAndSignSendTx(from.Name, from.Address, to, coins, params)
	if err != nil {
		return "", err
	}
	res, err := s.Client.BroadcastTx(signed)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", fmt.Errorf("broadcast %s: code %d %s", res.TxHash, res.Code, res.RawLog)
	}
	if err := s.waitTx(res.TxHash); err != nil {
		return "", err
	}
	return res.TxHash, nil
}

// CreateEscrow locks amount from payer for payee.
func (s *Stack) CreateEscrow(payer Account, payee, arbiter, amount, terms string, onExpiry escrow.OnExpiry, expires time.Duration) (string, uint64, error) {
	coins, err := sdk.ParseCoinsNormalized(amount)
	if err != nil {
		return "", 0, err
	}
	msg := &escrow.MsgCreateEscrow{
		Payer:     payer.Address,
		Payee:     payee,
		Arbiter:   arbiter,
		Amount:    coins,
		ExpiresAt: time.Now().Add(expires).Unix(),
		OnExpiry:  onExpiry,
		Terms:     terms,
	}
	params, err := s.txParams(payer, escrowGas, "", 0)
	if err != nil {
		return "", 0, err
	}
	signed, err := s.Wallet.BuildAndSignMsgTx(payer.Name, msg, params)
	if err != nil {
		return "", 0, err
	}
	res, err := s.Client.BroadcastTx(signed)
	if err != nil {
		return "", 0, err
	}
	if res.Code != 0 {
		return "", 0, fmt.Errorf("escrow broadcast: code %d %s", res.Code, res.RawLog)
	}
	if err := s.waitTx(res.TxHash); err != nil {
		return "", 0, err
	}
	id, err := s.Client.EscrowCreatedID(context.Background(), res.TxHash)
	return res.TxHash, id, err
}

// BalanceUAETH is the account's uaeth balance.
func (s *Stack) BalanceUAETH(addr string) (int64, error) {
	coins, err := s.Client.GetBalance(addr)
	if err != nil {
		return 0, err
	}
	return coins.AmountOf("uaeth").Int64(), nil
}
