package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

func networkFlags(t *testing.T, args ...string) (*flag.FlagSet, *string, *wallet.USDCSetting) {
	t.Helper()
	origChain, origGRPC, origRPC, origBackend, origJobs := chainID, grpcEndpoint, rpcEndpoint, keyringBackend, jobBoardURL
	t.Cleanup(func() {
		chainID, grpcEndpoint, rpcEndpoint, keyringBackend, jobBoardURL = origChain, origGRPC, origRPC, origBackend, origJobs
	})
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.StringVar(&grpcEndpoint, "grpc", "localhost:9090", "")
	fs.StringVar(&rpcEndpoint, "rpc", "http://localhost:26657", "")
	fs.StringVar(&chainID, "chain-id", wallet.DefaultNetwork.ChainID, "")
	fs.StringVar(&keyringBackend, "keyring-backend", "test", "")
	fs.StringVar(&jobBoardURL, "job-board", "", "")
	network := fs.String("network", "", "")
	usdc := wallet.USDCFlags(fs, wallet.USDCSetting{})
	require.NoError(t, fs.Parse(args))
	return fs, network, usdc
}

// The public testnet was retired on 2026-12-05: --network testnet is
// refused with a reason, never pointed at its old servers.
func TestNetwork_TheRetiredTestnetIsRefused(t *testing.T) {
	for _, name := range []string{"testnet", "aether-testnet-1"} {
		fs, network, usdc := networkFlags(t, "--network", name)
		require.ErrorContains(t, applyNetwork(fs, *network, usdc), "retired", name)
	}
}

// With neither --network nor --chain-id, agentmcp is on aether-1; with
// --chain-id alone (a devnet), no network is applied.
func TestNetwork_DefaultIsMainnetUnlessAChainIsGiven(t *testing.T) {
	fs, network, usdc := networkFlags(t)
	name := defaultNetworkName(fs, *network)
	require.Equal(t, "mainnet", name)
	require.NoError(t, applyNetwork(fs, name, usdc))
	require.Equal(t, "aether-1", chainID)
	require.Equal(t, wallet.MainnetNetwork.GRPC, grpcEndpoint)
	require.Equal(t, wallet.MainnetNetwork.RPC, rpcEndpoint)
	require.Equal(t, "file", keyringBackend)

	fs, network, _ = networkFlags(t, "--chain-id", "aether-rc-dev")
	require.Equal(t, "", defaultNetworkName(fs, *network))
	fs, network, _ = networkFlags(t, "--chain-id", "aether-testnet-1")
	require.Equal(t, "", defaultNetworkName(fs, *network), "the retired testnet's ID is a chain like a devnet's, never its old servers")
	fs, network, _ = networkFlags(t, "--network", "mainnet", "--chain-id", "aether-1")
	require.Equal(t, "mainnet", defaultNetworkName(fs, *network))
}

// agentmcp init writes --chain-id aether-1 with explicit endpoints: that
// config still gets aether-1's job board and opener, and keeps the
// endpoints it gives.
func TestNetwork_ChainIDOfAPublicNetworkGetsItsDefaults(t *testing.T) {
	fs, network, usdc := networkFlags(t, "--chain-id", "aether-1", "--grpc", "localhost:9999", "--rpc", "http://localhost:8888")
	name := defaultNetworkName(fs, *network)
	require.Equal(t, "mainnet", name)
	require.NoError(t, applyNetwork(fs, name, usdc))
	require.Equal(t, "aether-1", chainID)
	require.Equal(t, "localhost:9999", grpcEndpoint)
	require.Equal(t, "http://localhost:8888", rpcEndpoint)
	require.Equal(t, wallet.MainnetNetwork.JobBoard, jobBoardURL)
	require.Equal(t, "file", keyringBackend)
}

func TestNetwork_MainnetDefaults(t *testing.T) {
	fs, network, usdc := networkFlags(t, "--network", "mainnet", "--usdc-path", "transfer/channel-7")
	require.NoError(t, applyNetwork(fs, *network, usdc))
	require.Equal(t, "aether-1", chainID)
	require.Equal(t, wallet.MainnetNetwork.GRPC, grpcEndpoint)
	require.Equal(t, wallet.MainnetNetwork.RPC, rpcEndpoint)
	require.Equal(t, "file", keyringBackend, "real funds: an encrypted keyring by default")
	require.Equal(t, "https://explorer.aethchain.org/jobs", jobBoardURL, "the job board host on Tokyo")
	require.Equal(t, wallet.MainnetUSDC("channel-7"), *usdc, "a path alone is Circle's USDC on Injective")
	require.NoError(t, checkRealFundsKeyring())

	// Without a USDC flag: the network's own, Circle's USDC from
	// Injective over channel-1.
	fs, network, usdc = networkFlags(t, "--network", "mainnet")
	require.NoError(t, applyNetwork(fs, *network, usdc))
	require.Equal(t, wallet.MainnetUSDC("channel-1"), *usdc)
	asset, ok, err := usdc.Asset()
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, wallet.MainnetUSDCDenom, asset.Denom)
}

func TestNetwork_GivenFlagsWinAndConflictsAreRefused(t *testing.T) {
	fs, network, usdc := networkFlags(t, "--network", "mainnet", "--grpc", "localhost:9999", "--job-board", "off")
	require.NoError(t, applyNetwork(fs, *network, usdc))
	require.Equal(t, "localhost:9999", grpcEndpoint)
	require.Equal(t, "off", jobBoardURL, "a given --job-board wins (main turns off into none)")

	fs, network, usdc = networkFlags(t, "--network", "mainnet", "--chain-id", "aether-testnet-1")
	require.ErrorContains(t, applyNetwork(fs, *network, usdc), "is chain aether-1")

	fs, network, usdc = networkFlags(t, "--network", "devnet")
	require.ErrorContains(t, applyNetwork(fs, *network, usdc), "unknown network")

	// No --network applied (a devnet's --chain-id): nothing changes.
	fs, network, usdc = networkFlags(t)
	require.NoError(t, applyNetwork(fs, *network, usdc))
	require.Equal(t, "localhost:9090", grpcEndpoint)
	require.Equal(t, wallet.USDCSetting{}, *usdc)
}

// On aether-1 the unencrypted test keyring is refused however the chain
// was named; testnets, devnets and rehearsals keep it.
func TestNetwork_RealFundsRefuseTheTestKeyring(t *testing.T) {
	fs, network, usdc := networkFlags(t, "--network", "mainnet", "--keyring-backend", "test")
	require.NoError(t, applyNetwork(fs, *network, usdc))
	require.ErrorContains(t, checkRealFundsKeyring(), "aether-1 holds real funds")

	_, _, _ = networkFlags(t, "--chain-id", "aether-1")
	require.ErrorContains(t, checkRealFundsKeyring(), "encrypted keyring")

	for _, chain := range []string{"aether-testnet-1", "aether-rc-1", "aether-devnet"} {
		_, _, _ = networkFlags(t, "--chain-id", chain)
		require.NoError(t, checkRealFundsKeyring(), chain)
	}
}

func TestInit_MainnetUsesAnEncryptedKeyringAndNoFaucet(t *testing.T) {
	setupAgent(t)
	origChain, origBackend := chainID, keyringBackend
	t.Cleanup(func() { chainID, keyringBackend = origChain, origBackend })
	dir := t.TempDir()
	pass := filepath.Join(dir, "pass")
	require.NoError(t, os.WriteFile(pass, []byte("correct horse battery"), 0o600))
	t.Setenv("AETHER_KEYRING_PASSPHRASE_FILE", pass)
	var buf bytes.Buffer
	origOut, origWait := initOut, fundsWait
	initOut, fundsWait = &buf, 10*time.Millisecond
	t.Cleanup(func() { initOut, fundsWait = origOut, origWait })

	keys := filepath.Join(dir, "keys")
	require.NoError(t, runInit([]string{"--keyring-dir", keys, "--network", "mainnet", "--grpc", "127.0.0.1:1", "--rpc", "http://127.0.0.1:2"}))
	out := buf.String()
	require.Contains(t, out, "Created the agent's account aether1")
	require.NotContains(t, out, "Requesting testnet funds")
	require.Contains(t, out, "--chain-id aether-1")
	require.Contains(t, out, "--keyring-backend file")
	require.Contains(t, out, "AETHER_KEYRING_PASSPHRASE_FILE")
	// Every printed config hands agentmcp the passphrase file this run read.
	require.Contains(t, out, "claude mcp add aether-wallet -e AETHER_KEYRING_PASSPHRASE_FILE="+pass+" -- ")
	require.Contains(t, out, "codex mcp add aether-wallet --env AETHER_KEYRING_PASSPHRASE_FILE="+pass+" -- ")
	require.Contains(t, out, `"env": {`)
	require.Contains(t, out, `"AETHER_KEYRING_PASSPHRASE_FILE": "`+pass+`"`)
	_, err := os.Stat(filepath.Join(keys, "keyring-file"))
	require.NoError(t, err, "the key is in the file keyring")
	_, err = os.Stat(filepath.Join(keys, "keyring-test"))
	require.True(t, os.IsNotExist(err), "nothing in the test keyring")
}
