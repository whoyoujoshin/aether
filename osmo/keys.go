package osmo

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	"github.com/cosmos/cosmos-sdk/crypto/hd"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	"github.com/cosmos/cosmos-sdk/types/bech32"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/go-bip39"

	"github.com/whoyoujoshin/aether/wallet"
)

const (
	// KeyName is the one key in the Osmosis keyring.
	KeyName = "osmosis"
	// HDPath is Keplr's and Leap's path for Osmosis, so the same words
	// open the same account there.
	HDPath = "m/44'/118'/0'/0/0"
	// keyringApp names the keyring's service (the file keyring's own
	// folder is <dir>/keyring-file).
	keyringApp = "osmosis"
)

// ErrNoKey is a keyring without the Osmosis key yet.
var ErrNoKey = errors.New("no Osmosis account yet: create or recover one")

func algos(o *keyring.Options) { o.SupportedAlgos = keyring.SigningAlgoList{hd.Secp256k1} }

// keyCodec reads the keyring's records: secp256k1 keys.
func keyCodec() codec.Codec {
	reg := codectypes.NewInterfaceRegistry()
	cryptocodec.RegisterInterfaces(reg)
	return codec.NewProtoCodec(reg)
}

// Open opens (or creates) the Osmosis key's encrypted keyring in dir with
// pass.
func Open(dir, pass string) (keyring.Keyring, error) {
	return wallet.NewFileKeyring(keyringApp, dir, pass, keyCodec(), algos)
}

// OpenTest opens an unencrypted keyring in dir: tests and devnets only.
func OpenTest(dir string) (keyring.Keyring, error) {
	return keyring.New(keyringApp, keyring.BackendTest, dir, nil, keyCodec(), algos)
}

// Address is the Osmosis key's address, or ErrNoKey.
func Address(kr keyring.Keyring, prefix string) (string, error) {
	rec, err := kr.Key(KeyName)
	if errors.Is(err, sdkerrors.ErrKeyNotFound) {
		return "", ErrNoKey
	}
	if err != nil {
		return "", err
	}
	a, err := rec.GetAddress()
	if err != nil {
		return "", err
	}
	return bech32.ConvertAndEncode(prefix, a)
}

// Create makes a new Osmosis key from 24 new words and returns its
// address and the words, which are its only backup.
func Create(kr keyring.Keyring, prefix string) (addr, mnemonic string, err error) {
	if _, err := kr.Key(KeyName); err == nil {
		return "", "", errors.New("this wallet already has an Osmosis account")
	}
	entropy, err := bip39.NewEntropy(256)
	if err != nil {
		return "", "", err
	}
	if mnemonic, err = bip39.NewMnemonic(entropy); err != nil {
		return "", "", err
	}
	if _, err := kr.NewAccount(KeyName, mnemonic, "", HDPath, hd.Secp256k1); err != nil {
		return "", "", err
	}
	addr, err = Address(kr, prefix)
	return addr, mnemonic, err
}

// Recover brings an Osmosis account back from its words (as Keplr or
// Leap show them).
func Recover(kr keyring.Keyring, prefix, mnemonic string) (string, error) {
	if !bip39.IsMnemonicValid(mnemonic) {
		return "", errors.New("those aren't valid recovery words")
	}
	if _, err := kr.Key(KeyName); err == nil {
		return "", errors.New("this wallet already has an Osmosis account")
	}
	if _, err := kr.NewAccount(KeyName, mnemonic, "", HDPath, hd.Secp256k1); err != nil {
		return "", err
	}
	return Address(kr, prefix)
}

// ChangePassphrase re-encrypts dir's Osmosis keyring under newPass: the
// key is copied into a new keyring, checked by address, and only then put
// in the old one's place. Without a key there is nothing to do.
func ChangePassphrase(dir, oldPass, newPass string) error {
	if !wallet.FileKeyringCreated(dir) {
		return nil
	}
	src, err := Open(dir, oldPass)
	if err != nil {
		return err
	}
	rec, err := src.Key(KeyName)
	if errors.Is(err, sdkerrors.ErrKeyNotFound) {
		return nil // keyring made, no key in it: nothing to carry over
	}
	if err != nil {
		return err
	}
	want, err := rec.GetAddress()
	if err != nil {
		return err
	}
	const armorPass = "osmosis-rekey" // the armor never leaves this function
	armor, err := src.ExportPrivKeyArmor(KeyName, armorPass)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, ".rekey-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	dst, err := Open(tmp, newPass)
	if err != nil {
		return err
	}
	if err := dst.ImportPrivKey(KeyName, armor, armorPass); err != nil {
		return err
	}
	got, err := dst.Key(KeyName)
	if err != nil {
		return err
	}
	if a, _ := got.GetAddress(); !a.Equals(want) {
		return fmt.Errorf("re-encrypting the Osmosis key gave another address")
	}
	live := filepath.Join(dir, "keyring-file")
	aside := live + ".old"
	if err := os.RemoveAll(aside); err != nil {
		return err
	}
	if err := os.Rename(live, aside); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(tmp, "keyring-file"), live); err != nil {
		if rerr := os.Rename(aside, live); rerr != nil {
			return fmt.Errorf("%v; and putting the old Osmosis keyring back failed too (it is at %s): %v", err, aside, rerr)
		}
		return err
	}
	return os.RemoveAll(aside)
}
