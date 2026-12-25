package e2e

import (
	"fmt"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
)

// Account is a throwaway local key.
type Account struct {
	Name    string
	Address string
}

func openKeyring(dir string) (*wallet.Wallet, error) {
	registry := codectypes.NewInterfaceRegistry()
	mldsa.RegisterInterfaces(registry)
	return wallet.NewWallet("aetherd", "test", dir, codec.NewProtoCodec(registry))
}

func createAccount(w *wallet.Wallet, name string) (Account, error) {
	acc, _, err := w.CreateAccount(name)
	if err != nil {
		return Account{}, fmt.Errorf("create key %s: %w", name, err)
	}
	return Account{Name: name, Address: acc.Address}, nil
}
