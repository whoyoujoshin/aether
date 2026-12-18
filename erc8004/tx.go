package erc8004

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// LoadKey reads a key file: one line, 0x and 64 hex digits (the format of
// the sealed credential on Tokyo). Others must not be able to read it.
func LoadKey(path string) (*secp256k1.PrivateKey, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Mode().Perm()&0o007 != 0 {
		return nil, fmt.Errorf("%s is readable by others: chmod 600 it", path)
	}
	bz, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := strings.TrimSpace(string(bz))
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil || len(b) != 32 || !strings.HasPrefix(s, "0x") {
		return nil, errors.New(path + ": want 0x and 64 hex digits")
	}
	k := secp256k1.PrivKeyFromBytes(b)
	if k.Key.IsZero() {
		return nil, errors.New(path + ": zero key")
	}
	return k, nil
}

// Address is a key's EVM address, lower case.
func Address(k *secp256k1.PrivateKey) string {
	return "0x" + hex.EncodeToString(keccak(k.PubKey().SerializeUncompressed()[1:])[12:])
}

// Tx is an EIP-1559 (type 2) transaction.
type Tx struct {
	ChainID              uint64
	Nonce                uint64
	MaxPriorityFeePerGas *big.Int
	MaxFeePerGas         *big.Int
	Gas                  uint64
	To                   string
	Value                *big.Int
	Data                 []byte
}

func (t Tx) fields() ([]any, error) {
	to, err := decodeAddress(t.To)
	if err != nil {
		return nil, err
	}
	value := t.Value
	if value == nil {
		value = new(big.Int)
	}
	return []any{
		new(big.Int).SetUint64(t.ChainID), new(big.Int).SetUint64(t.Nonce),
		t.MaxPriorityFeePerGas, t.MaxFeePerGas, new(big.Int).SetUint64(t.Gas),
		to[:], value, t.Data, []any{},
	}, nil
}

// Sign returns the signed transaction's raw bytes (for
// eth_sendRawTransaction) and its hash.
func (t Tx) Sign(k *secp256k1.PrivateKey) (raw []byte, hash string, err error) {
	f, err := t.fields()
	if err != nil {
		return nil, "", err
	}
	payload, err := rlpEncode(f)
	if err != nil {
		return nil, "", err
	}
	digest := keccak([]byte{0x02}, payload)
	compact := ecdsa.SignCompact(k, digest, false) // 27/28 + r + s
	yParity := big.NewInt(int64(compact[0] - 27))
	r := new(big.Int).SetBytes(compact[1:33])
	s := new(big.Int).SetBytes(compact[33:65])
	signed, err := rlpEncode(append(f, yParity, r, s))
	if err != nil {
		return nil, "", err
	}
	raw = append([]byte{0x02}, signed...)
	return raw, "0x" + hex.EncodeToString(keccak(raw)), nil
}

// RLP, as much as a type-2 transaction needs: byte strings, big
// integers (minimal big-endian, zero as empty) and lists.

func rlpEncode(v any) ([]byte, error) {
	switch x := v.(type) {
	case []byte:
		if len(x) == 1 && x[0] < 0x80 {
			return []byte{x[0]}, nil
		}
		return append(rlpLength(len(x), 0x80), x...), nil
	case *big.Int:
		if x == nil || x.Sign() < 0 {
			return nil, errors.New("rlp: nil or negative integer")
		}
		return rlpEncode(x.Bytes())
	case []any:
		var body []byte
		for _, e := range x {
			b, err := rlpEncode(e)
			if err != nil {
				return nil, err
			}
			body = append(body, b...)
		}
		return append(rlpLength(len(body), 0xc0), body...), nil
	}
	return nil, fmt.Errorf("rlp: can't encode %T", v)
}

func rlpLength(n int, offset byte) []byte {
	if n < 56 {
		return []byte{offset + byte(n)}
	}
	l := new(big.Int).SetInt64(int64(n)).Bytes()
	return append([]byte{offset + 55 + byte(len(l))}, l...)
}
