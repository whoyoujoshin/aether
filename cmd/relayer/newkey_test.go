package main

import (
	"testing"

	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/counterparty"
	"github.com/whoyoujoshin/aether/crypto/ethsecp256k1"
	"github.com/whoyoujoshin/aether/relayer"
)

func TestNewCounterpartyKey(t *testing.T) {
	enc := counterparty.MakeEncodingConfig("inj")
	kr, err := relayer.OpenCounterpartyKeyring(keyring.BackendTest, t.TempDir(), nil, enc.Codec)
	require.NoError(t, err)

	rec, err := newCounterpartyKey(kr, "relayer", "eth_secp256k1")
	require.NoError(t, err)
	pk, err := rec.GetPubKey()
	require.NoError(t, err)
	require.Equal(t, ethsecp256k1.KeyType, pk.Type())

	_, err = newCounterpartyKey(kr, "relayer", "eth_secp256k1")
	require.ErrorContains(t, err, "already has a key")

	rec, err = newCounterpartyKey(kr, "osmo", "secp256k1")
	require.NoError(t, err)
	pk, err = rec.GetPubKey()
	require.NoError(t, err)
	require.Equal(t, "secp256k1", pk.Type())

	_, err = newCounterpartyKey(kr, "x", "ed25519")
	require.ErrorContains(t, err, "want secp256k1 or eth_secp256k1")
}
