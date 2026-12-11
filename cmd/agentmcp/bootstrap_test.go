package main

import (
	"context"
	"flag"
	"path/filepath"
	"testing"
	"time"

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

// The miner and the payment tools sign from one account: each picks the
// sequence after the other's last, so neither reuses one the node has
// already taken (the node refuses that with code 32, losing the find or
// the payment).
func TestBootstrap_MinerAndPaymentsShareTheSequence(t *testing.T) {
	origFile := stateFile
	t.Cleanup(func() { stateFile = origFile; minerNextSeq = map[string]uint64{} })
	stateFile = filepath.Join(t.TempDir(), "state.json")
	const addr = "aether1agent"

	// A payment at 7 is in the mempool; the chain still says 5.
	st, err := loadState()
	require.NoError(t, err)
	st.Sends["pay"] = &sendRecord{From: addr, Sequence: 7, Accepted: true, CreatedAt: time.Now()}
	require.NoError(t, st.save())

	var got []uint64
	sequence := minerSequence(addr)
	sequence(5, func(seq uint64) bool { got = append(got, seq); return true })
	require.Equal(t, []uint64{8}, got, "the find goes after the payment")

	// The next payment goes after the find.
	require.Equal(t, uint64(9), st.nextSequence(addr, 5))

	// A find the node refused uses no sequence.
	sequence(5, func(seq uint64) bool { got = append(got, seq); return false })
	sequence(5, func(seq uint64) bool { got = append(got, seq); return true })
	require.Equal(t, []uint64{8, 9, 9}, got)

	// Once the chain is past them all, its sequence wins.
	require.Equal(t, uint64(20), st.nextSequence(addr, 20))
}
