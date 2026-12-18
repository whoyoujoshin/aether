package main

import (
	"fmt"

	"github.com/cosmos/cosmos-sdk/crypto/hd"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"

	"github.com/whoyoujoshin/aether/crypto/ethsecp256k1"
)

// newCounterpartyKey is -new-cparty-key: a fresh key that signs on the
// other chain, made inside kr so Tokyo needs neither injectived nor
// counterpartyd. eth_secp256k1 uses coin type 60, as injectived and
// Keplr do for Injective; secp256k1 uses 118. Its words are never
// printed: the key exists only in kr (an encrypted file keyring), whose
// directory is what gets backed up.
func newCounterpartyKey(kr keyring.Keyring, name, algoName string) (*keyring.Record, error) {
	var (
		algo     keyring.SignatureAlgo
		coinType uint32
	)
	switch algoName {
	case "secp256k1":
		algo, coinType = hd.Secp256k1, 118
	case "eth_secp256k1":
		algo, coinType = ethsecp256k1.Algo, 60
	default:
		return nil, fmt.Errorf("-cparty-key-algo %q: want secp256k1 or eth_secp256k1", algoName)
	}
	if _, err := kr.Key(name); err == nil {
		return nil, fmt.Errorf("the keyring already has a key named %q; pick another -cparty-key or use that one", name)
	}
	rec, _, err := kr.NewMnemonic(name, keyring.English, hd.CreateHDPath(coinType, 0, 0).String(), "", algo)
	return rec, err
}
