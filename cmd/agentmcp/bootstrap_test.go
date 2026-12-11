package main

import (
	"context"
	"flag"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

// --network mainnet points open_account at the network's opener unless
// --opener says otherwise; a devnet's --chain-id alone sets none.
func TestBootstrap_OpenerFromNetwork(t *testing.T) {
	orig := openerURL
	t.Cleanup(func() { openerURL = orig })

	origChain, origGRPC, origRPC, origBackend := chainID, grpcEndpoint, rpcEndpoint, keyringBackend
	t.Cleanup(func() { chainID, grpcEndpoint, rpcEndpoint, keyringBackend = origChain, origGRPC, origRPC, origBackend })
	opened := func(args ...string) string {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		fs.StringVar(&grpcEndpoint, "grpc", "localhost:9090", "")
		fs.StringVar(&rpcEndpoint, "rpc", "http://localhost:26657", "")
		fs.StringVar(&chainID, "chain-id", wallet.DefaultNetwork.ChainID, "")
		fs.StringVar(&keyringBackend, "keyring-backend", "test", "")
		fs.StringVar(&openerURL, "opener", "", "")
		network := fs.String("network", "", "")
		require.NoError(t, fs.Parse(args))
		require.NoError(t, applyNetwork(fs, defaultNetworkName(fs, *network), nil))
		return openerURL
	}
	require.Equal(t, wallet.MainnetNetwork.Opener, opened())
	require.Equal(t, wallet.MainnetNetwork.Opener, opened("--network", "mainnet"))
	require.Equal(t, "http://127.0.0.1:8080/request", opened("--network", "mainnet", "--opener", "http://127.0.0.1:8080/request"))
	require.Equal(t, "", opened("--chain-id", "aether-rc-dev"))
}

// The owner decides how much CPU the agent may mine with: none at 0, and
// never more than --mining-max-threads. Both are refused before anything
// is read or started.
func TestBootstrap_MiningThreadsAreTheOwners(t *testing.T) {
	orig := miningMaxThreads
	t.Cleanup(func() { miningMaxThreads = orig })
	ctx := context.Background()

	miningMaxThreads = 0
	_, _, err := toolStartMining(ctx, nil, startMiningInput{})
	require.Equal(t, codeMiningDisabled, classify(err).Code)

	miningMaxThreads = 2
	for _, n := range []int{3, -1} {
		_, _, err = toolStartMining(ctx, nil, startMiningInput{Threads: n})
		require.Equal(t, codeInvalidArgument, classify(err).Code, n)
	}
}

// Idle, the status says so, with the owner's cap; while mining it works
// out the average wait for a find from the difficulty and the rate.
func TestBootstrap_MiningStatus(t *testing.T) {
	orig := miningMaxThreads
	t.Cleanup(func() { miningMaxThreads = orig })
	miningMaxThreads = 3
	idle := miningStatus(nil)
	require.False(t, idle.Running)
	require.Equal(t, 3, idle.MaxThreads)
	require.NotNil(t, idle.Submissions)
}
