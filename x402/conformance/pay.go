package conformance

import (
	"encoding/base64"
	"encoding/json"
	"fmt"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// Account is the payer state a signed exact payment needs.
type Account struct {
	Address       string
	AccountNumber uint64
	Sequence      uint64
	Height        int64
}

// Signer signs exact-scheme payments.
type Signer interface {
	Account() (Account, error)
	SignSend(to, denom string, amount math.Int, feeUaeth int64, gas uint64, granter string, timeoutHeight uint64) ([]byte, error)
}

// WalletSigner signs with a named key in a wallet keyring.
type WalletSigner struct {
	Wallet    *wallet.Wallet
	KeyName   string
	ChainID   string
	AccountFn func() (Account, error)
}

func (s WalletSigner) Account() (Account, error) {
	if s.AccountFn == nil {
		return Account{}, fmt.Errorf("no account lookup")
	}
	return s.AccountFn()
}

func (s WalletSigner) SignSend(to, denom string, amount math.Int, feeUaeth int64, gas uint64, granter string, timeoutHeight uint64) ([]byte, error) {
	acc, err := s.Account()
	if err != nil {
		return nil, err
	}
	if gas == 0 {
		gas = 200000
	}
	if feeUaeth <= 0 {
		feeUaeth = 20
	}
	var granterAddr sdk.AccAddress
	if granter != "" {
		granterAddr, err = sdk.AccAddressFromBech32(granter)
		if err != nil {
			return nil, err
		}
	}
	msg := banktypes.NewMsgSend(
		sdk.MustAccAddressFromBech32(acc.Address),
		sdk.MustAccAddressFromBech32(to),
		sdk.NewCoins(sdk.NewCoin(denom, amount)),
	)
	signed, err := s.Wallet.BuildAndSignMsgsTx(s.KeyName, []sdk.Msg{msg}, wallet.TxParams{
		ChainID:       s.ChainID,
		AccountNumber: acc.AccountNumber,
		Sequence:      acc.Sequence,
		GasLimit:      gas,
		Fees:          sdk.NewCoins(sdk.NewCoin("uaeth", math.NewInt(feeUaeth))),
		FeeGranter:    granterAddr,
		TimeoutHeight: timeoutHeight,
	})
	if err != nil {
		return nil, err
	}
	return signed.Bytes, nil
}

// PaymentHeader is a PAYMENT-SIGNATURE value for txBytes accepted under req.
func PaymentHeader(req x402.PaymentRequirements, resource string, txBytes []byte) (string, error) {
	pl, err := json.Marshal(x402.ExactPayload{Transaction: base64.StdEncoding.EncodeToString(txBytes)})
	if err != nil {
		return "", err
	}
	p := x402.PaymentPayload{X402Version: x402.Version, Accepted: req, Payload: pl}
	if resource != "" {
		p.Resource = &x402.ResourceInfo{URL: resource}
	}
	return paywall.EncodeHeader(p)
}

// TamperSignature flips a byte of the first signature so verification fails.
func TamperSignature(txBytes []byte) ([]byte, error) {
	var raw txtypes.TxRaw
	if err := raw.Unmarshal(txBytes); err != nil {
		return nil, err
	}
	if len(raw.Signatures) == 0 || len(raw.Signatures[0]) == 0 {
		return nil, fmt.Errorf("transaction has no signature")
	}
	sig := append([]byte(nil), raw.Signatures[0]...)
	sig[0] ^= 0xff
	raw.Signatures[0] = sig
	return raw.Marshal()
}

// NewMemoryWallet makes an in-memory keyring with one ML-DSA account.
func NewMemoryWallet(dir string) (*wallet.Wallet, string, string, error) {
	reg := codectypes.NewInterfaceRegistry()
	mldsa.RegisterInterfaces(reg)
	w, err := wallet.NewWallet("x402check", "memory", dir, codec.NewProtoCodec(reg))
	if err != nil {
		return nil, "", "", err
	}
	acc, _, err := w.CreateAccount("payer")
	if err != nil {
		return nil, "", "", err
	}
	return w, "payer", acc.Address, nil
}

func chainIDFromNetwork(network string) string {
	const prefix = "cosmos:"
	if len(network) > len(prefix) && network[:len(prefix)] == prefix {
		return network[len(prefix):]
	}
	return network
}
