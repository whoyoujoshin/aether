package pow_test

import (
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/pow"
)

// REVIEW FINDING 1 (below-height equivalence, consensus split).
//
// removal_key.go's keepRemovalOnOldKey has no height and runs inside
// every MsgRegisterValidatorPubkey. On aether-1 (and aether-rc-*)
// RotationRevocationActivationHeight is open from block 1, so it always
// reaches `store.Has(pending)`, and Has on the gas KVStore costs
// HasCost = 1,000 gas (cosmossdk.io/store gaskv.Store.Has). An ordinary
// registration, with no removal pending, therefore uses 1,000 more gas
// than on a634b0b. gas_used is in the transaction's ExecTxResult, which
// CometBFT hashes into LastResultsHash: a 5d5453a node and an a634b0b
// node disagree on the block after any block that carries a key
// registration, and a 5d5453a node replaying aether-1 from genesis
// disagrees with the chain at the first registration (block 4,790).
//
// The numbers below are what a634b0b charges for the same calls in this
// same harness (measured by running this file's measure* helpers at
// a634b0b: `git worktree add --detach /tmp/base a634b0b`, copy this file
// there, `go test ./x/pow/ -run TestReview_RegistrationGas -v`).
const (
	// measured at a634b0b with this file
	baseFirstRegistrationGas  = uint64(11_185)
	baseSecondRegistrationGas = uint64(12_281)
)

func measureRegistrationGas(t *testing.T, chainID string) (first, second uint64) {
	t.Helper()
	k, ctx, _ := setupKeeper(t)
	ctx = ctx.WithChainID(chainID).WithBlockHeight(300_000).WithBlockTime(time.Unix(1_800_000_000, 0))
	srv := pow.NewMsgServerImpl(k)
	miner := sdk.AccAddress("review_gas_miner____")
	k1, k2 := newConsensusKey(t), newConsensusKey(t)

	c := ctx.WithGasMeter(storetypes.NewGasMeter(10_000_000))
	require.NoError(t, register(srv, c, miner, k1))
	first = c.GasMeter().GasConsumed()

	// The same miner, not active, moving to another key.
	c = ctx.WithGasMeter(storetypes.NewGasMeter(10_000_000))
	require.NoError(t, register(srv, c, miner, k2))
	second = c.GasMeter().GasConsumed()
	return first, second
}

func TestReview_RegistrationGasUnchangedOnAether1(t *testing.T) {
	first, second := measureRegistrationGas(t, "aether-1")
	t.Logf("gas used: first registration %d, second registration %d", first, second)
	require.Equal(t, baseFirstRegistrationGas, first,
		"a miner's first key registration on aether-1 uses different gas than on a634b0b: gas_used is in the tx result, so the two binaries split at any block carrying one")
	require.Equal(t, baseSecondRegistrationGas, second,
		"a non-active miner's key change on aether-1 uses different gas than on a634b0b")
}
