package main

import (
	"flag"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/osmo"
	"github.com/whoyoujoshin/aether/wallet"
)

func walletFlags(t *testing.T, args ...string) (*flag.FlagSet, *wallet.USDCSetting) {
	t.Helper()
	orig := []string{chainID, grpcEndpoint, rpcEndpoint, explorerURL, keyringBackend, network, openerURL, osmosisChannel}
	t.Cleanup(func() {
		chainID, grpcEndpoint, rpcEndpoint, explorerURL, keyringBackend, network, openerURL, osmosisChannel = orig[0], orig[1], orig[2], orig[3], orig[4], orig[5], orig[6], orig[7]
	})
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.StringVar(&chainID, "chain-id", wallet.DefaultNetwork.ChainID, "")
	fs.StringVar(&grpcEndpoint, "grpc", wallet.DefaultNetwork.GRPC, "")
	fs.StringVar(&rpcEndpoint, "rpc", wallet.DefaultNetwork.RPC, "")
	fs.StringVar(&explorerURL, "explorer", mainnetExplorer, "")
	fs.StringVar(&keyringBackend, "keyring-backend", "file", "")
	fs.StringVar(&openerURL, "opener", "", "")
	fs.StringVar(&osmosisChannel, "osmosis-channel", "", "")
	usdc := wallet.USDCFlags(fs, wallet.USDCSetting{})
	require.NoError(t, fs.Parse(args))
	return fs, usdc
}

func TestNetwork_Mainnet(t *testing.T) {
	// The retired testnet is refused, never pointed at its old servers.
	fs, usdc := walletFlags(t)
	require.ErrorContains(t, applyNetwork(fs, "testnet", usdc), "retired")

	// Mainnet: its public node and explorer unless given, and only the
	// encrypted keyring (the default now).
	fs, usdc = walletFlags(t)
	require.False(t, flagGiven(fs, "chain-id"))
	require.NoError(t, applyNetwork(fs, "mainnet", usdc))
	require.Equal(t, wallet.MainnetNetwork.GRPC, grpcEndpoint)
	require.Equal(t, wallet.MainnetNetwork.RPC, rpcEndpoint)
	require.Equal(t, mainnetExplorer, explorerURL)
	code, out := call(t, handleNetwork, "GET", "/api/network", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "mainnet", out["name"])
	require.Equal(t, wallet.MainnetNetwork.Opener, openerURL, "mainnet's account opener unless given")
	require.Equal(t, true, out["opener"])
	require.Equal(t, mainnetOsmosisChannel, osmosisChannel)
	require.Equal(t, "channel-0", mainnetOsmosisChannel, "aether-1's channel to osmosis-1, opened 2026-12-08")
	require.Equal(t, map[string]any{"channel": "channel-0", "chainId": "osmosis-1", "prefix": "osmo",
		"escrow": "aether1a53udazy8ayufvy0s434pfwjcedzqv34jm3gwx", "pool": "3737", "usdc": osmo.Mainnet().USDC, "aethDenom": "ibc/62C9E4AC40315320C5A0FA458DD40855F0980CA8D11B03BC790C6260FBD88E87"}, out["osmosis"],
		"the AETH/USDC pool the USDC account buys in")
	fs, usdc = walletFlags(t, "--opener", "http://localhost:8080/request", "--osmosis-channel", "channel-9")
	require.NoError(t, applyNetwork(fs, "mainnet", usdc))
	require.Equal(t, "http://localhost:8080/request", openerURL)
	require.Equal(t, "channel-9", osmosisChannel)
	_, out = call(t, handleNetwork, "GET", "/api/network", "")
	require.Equal(t, "channel-9", out["osmosis"].(map[string]any)["channel"])
	fs, usdc = walletFlags(t, "--grpc", "localhost:9090", "--rpc", "http://localhost:26657", "--keyring-backend", "test")
	require.ErrorContains(t, applyNetwork(fs, "mainnet", usdc), "encrypted keyring")
	fs, usdc = walletFlags(t, "--grpc", "localhost:9090", "--rpc", "http://localhost:26657", "--explorer", "", "--usdc-path", "transfer/channel-7")
	require.NoError(t, applyNetwork(fs, "mainnet", usdc))
	require.Equal(t, "aether-1", chainID)
	require.Equal(t, "localhost:9090", grpcEndpoint)
	require.Empty(t, explorerURL, "an explorer given (empty: the Mine tab reads the node) wins")
	require.Equal(t, wallet.MainnetUSDC("channel-7"), *usdc)
	_, out = call(t, handleNetwork, "GET", "/api/network", "")
	require.Equal(t, "mainnet", out["name"])
	require.Equal(t, true, out["real"])
	require.Equal(t, "", out["faucet"])

	fs, usdc = walletFlags(t, "--chain-id", "aether-testnet-1")
	require.ErrorContains(t, applyNetwork(fs, "mainnet", usdc), "is chain aether-1")
}
