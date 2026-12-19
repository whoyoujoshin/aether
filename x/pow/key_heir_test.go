package pow

import (
	"errors"
	"testing"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/math"
	"cosmossdk.io/store"
	"cosmossdk.io/store/metrics"
	storetypes "cosmossdk.io/store/types"
	cometed25519 "github.com/cometbft/cometbft/crypto/ed25519"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/pow/testutil"
	"github.com/whoyoujoshin/aether/x/pow/types"
)

func newKeyHeirKeeper(t *testing.T) (Keeper, sdk.Context, *testutil.MockBankKeeper) {
	t.Helper()
	storeKey := storetypes.NewKVStoreKey(types.ModuleName)
	db := dbm.NewMemDB()
	ms := store.NewCommitMultiStore(db, log.NewNopLogger(), metrics.NewNoOpMetrics())
	ms.MountStoreWithDB(storeKey, storetypes.StoreTypeIAVL, db)
	require.NoError(t, ms.LoadLatestVersion())
	ctx := sdk.NewContext(ms, tmproto.Header{Time: time.Unix(1_900_000_000, 0)}, false, log.NewNopLogger())
	bank := testutil.NewMockBankKeeper()
	k := NewKeeper(codec.NewProtoCodec(codectypes.NewInterfaceRegistry()), storeKey, log.NewNopLogger(), bank, testutil.NewMockTreasuryKeeper(), testAuthority)
	return k, ctx, bank
}

// takenOver sets up a genesis validator (active under the address made from
// its consensus key) whose key a miner has since registered.
func takenOver(t *testing.T, k Keeper, ctx sdk.Context) (genesis, heir sdk.AccAddress) {
	pub := cometed25519.GenPrivKey().PubKey().Bytes()
	consAddr := cometed25519.PubKey(pub).Address()
	genesis = sdk.AccAddress(consAddr)
	k.SetValidatorPubkey(ctx, genesis, pub)
	k.SetActiveValidator(ctx, genesis)
	heir = sdk.AccAddress([]byte("the_founders_miner_account_32byt"))
	k.SetValidatorPubkey(ctx, heir, pub)
	k.SetConsensusToMiner(ctx, consAddr, heir)
	require.Equal(t, heir, k.keyHeir(ctx, genesis))
	return genesis, heir
}

func uaeth(n int64) sdk.Coins { return sdk.NewCoins(sdk.NewInt64Coin("uaeth", n)) }

// At the height, whatever a taken-over genesis address holds moves to its
// heir, once; an address with no heir and every other account stay put.
func TestKeyHeir_SweepAtHeight(t *testing.T) {
	defer func(h int64) { keyHeirHeight = h }(keyHeirHeight)
	keyHeirHeight = 140_000

	k, ctx, bank := newKeyHeirKeeper(t)
	ctx = ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(139_999)
	genesis, heir := takenOver(t, k, ctx)

	// A second genesis validator nobody has taken over.
	pub := cometed25519.GenPrivKey().PubKey().Bytes()
	lone := sdk.AccAddress(cometed25519.PubKey(pub).Address())
	k.SetValidatorPubkey(ctx, lone, pub)

	bank.Balances = map[string]sdk.Coins{
		string(genesis): uaeth(31_850_000),
		string(lone):    uaeth(5),
		string(heir):    uaeth(1_000),
	}

	k.SweepToKeyHeirs(ctx)
	require.Equal(t, uaeth(31_850_000), bank.Balances[string(genesis)], "nothing moves before the height")

	k.SweepToKeyHeirs(ctx.WithBlockHeight(140_000))
	require.True(t, bank.Balances[string(genesis)].IsZero())
	require.Equal(t, uaeth(31_851_000), bank.Balances[string(heir)])
	require.Equal(t, uaeth(5), bank.Balances[string(lone)], "no heir, untouched")

	bank.Balances[string(genesis)] = uaeth(7)
	k.SweepToKeyHeirs(ctx.WithBlockHeight(140_001))
	require.Equal(t, uaeth(7), bank.Balances[string(genesis)], "the sweep runs once")
}

// The sweep runs only on aether-1: not on the testnet or other devnets,
// and not on rehearsal chains (where rewards never reach a taken-over
// genesis address to begin with).
func TestKeyHeir_SweepOnlyOnMainnet(t *testing.T) {
	defer func(h int64) { keyHeirHeight = h }(keyHeirHeight)
	keyHeirHeight = 140_000
	for _, id := range []string{gates.TestnetChainID, "aether-rc-1", ""} {
		k, ctx, bank := newKeyHeirKeeper(t)
		ctx = ctx.WithChainID(id).WithBlockHeight(140_000)
		genesis, _ := takenOver(t, k, ctx)
		bank.Balances = map[string]sdk.Coins{string(genesis): uaeth(100)}
		k.SweepToKeyHeirs(ctx)
		require.Equal(t, uaeth(100), bank.Balances[string(genesis)], id)
	}
}

// From the height, escrow due to a taken-over genesis address is released
// to its heir, and new rewards credited to it are escrowed under the
// heir. Before it, both go to the genesis address, as they always have.
func TestKeyHeir_EscrowAndRewardsGoToHeir(t *testing.T) {
	defer func(h int64) { keyHeirHeight = h }(keyHeirHeight)
	keyHeirHeight = 140_000

	run := func(height int64) (released sdk.AccAddress, escrowedUnder sdk.AccAddress) {
		k, ctx, bank := newKeyHeirKeeper(t)
		ctx = ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(height)
		genesis, heir := takenOver(t, k, ctx)
		k.SetBondCooldown(ctx, 10)

		// Escrow from earlier, matured now.
		k.AddEscrow(ctx.WithBlockHeight(height-20), genesis, math.NewInt(650_000))
		k.ReleaseMaturedEscrows(ctx)
		require.Len(t, bank.SendCalls, 1)
		released = bank.SendCalls[0].RecipientAddr

		// A validator share credited to the (still active) genesis address.
		k.CreditTreasuryShareToValidators(ctx, math.NewInt(13_000))
		switch {
		case k.GetEscrowBalance(ctx, heir).IsPositive():
			escrowedUnder = heir
		case k.GetEscrowBalance(ctx, genesis).IsPositive():
			escrowedUnder = genesis
		}
		return released, escrowedUnder
	}

	k, ctx, _ := newKeyHeirKeeper(t)
	genesis, heir := takenOver(t, k, ctx.WithChainID(gates.MainnetChainID))
	_ = genesis

	rel, esc := run(139_999)
	require.NotEqual(t, heir, rel, "before the height escrow goes to the genesis address")
	require.NotEqual(t, heir, esc)

	rel, esc = run(140_000)
	require.Equal(t, heir.String(), rel.String(), "released to the heir")
	require.Equal(t, heir.String(), esc.String(), "escrowed under the heir")
}

// A genesis address nobody has taken over is paid as before, at any height.
func TestKeyHeir_NoHeirNoChange(t *testing.T) {
	defer func(h int64) { keyHeirHeight = h }(keyHeirHeight)
	keyHeirHeight = 1
	k, ctx, _ := newKeyHeirKeeper(t)
	ctx = ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(10)
	pub := cometed25519.GenPrivKey().PubKey().Bytes()
	lone := sdk.AccAddress(cometed25519.PubKey(pub).Address())
	k.SetValidatorPubkey(ctx, lone, pub)
	require.Equal(t, lone, k.payee(ctx, lone))
	other := sdk.AccAddress([]byte("an_ordinary_miner_account_32byte"))
	require.Equal(t, other, k.payee(ctx, other))
}

// The height is the agent rules release's H, an epoch start
// (docs/UPGRADE-AGENT-RULES.md).
func TestKeyHeir_Height(t *testing.T) {
	require.Equal(t, int64(331_200), KeyHeirHeight)
	require.Zero(t, KeyHeirHeight%1440, "an epoch start")
}

// A heir that has since registered a new consensus key gives up the
// genesis seat (keyHeir) but still receives what the genesis validator
// earned: the key → miner index names it for good.
func TestKeyHeir_HeirWithANewKeyStillInherits(t *testing.T) {
	defer func(h int64) { keyHeirHeight = h }(keyHeirHeight)
	keyHeirHeight = 140_000
	k, ctx, bank := newKeyHeirKeeper(t)
	ctx = ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(140_000)
	genesis, heir := takenOver(t, k, ctx)
	k.SetValidatorPubkey(ctx, heir, cometed25519.GenPrivKey().PubKey().Bytes())
	require.Nil(t, k.keyHeir(ctx, genesis), "no longer the seat's heir")

	bank.Balances = map[string]sdk.Coins{string(genesis): uaeth(31_850_000)}
	k.SweepToKeyHeirs(ctx)
	require.Equal(t, uaeth(31_850_000), bank.Balances[string(heir)])
	require.Equal(t, heir, k.payee(ctx, genesis))
}

// A banned heir (it double-signed) receives nothing more: no sweep, and
// the genesis address's escrow is released where it always was.
func TestKeyHeir_BannedHeirGetsNothing(t *testing.T) {
	defer func(h int64) { keyHeirHeight = h }(keyHeirHeight)
	keyHeirHeight = 140_000
	k, ctx, bank := newKeyHeirKeeper(t)
	ctx = ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(140_000)
	genesis, heir := takenOver(t, k, ctx)
	k.SetBanned(ctx, heir)

	bank.Balances = map[string]sdk.Coins{string(genesis): uaeth(100)}
	k.SweepToKeyHeirs(ctx)
	require.Equal(t, uaeth(100), bank.Balances[string(genesis)])
	require.Equal(t, genesis, k.payee(ctx, genesis))
}

// A refused send (a send restriction) changes nothing and doesn't stop
// the block.
func TestKeyHeir_RefusedSendChangesNothing(t *testing.T) {
	defer func(h int64) { keyHeirHeight = h }(keyHeirHeight)
	keyHeirHeight = 140_000
	k, ctx, bank := newKeyHeirKeeper(t)
	ctx = ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(140_000)
	genesis, _ := takenOver(t, k, ctx)
	bank.Balances = map[string]sdk.Coins{string(genesis): uaeth(100)}
	bank.SendErr = errors.New("refused by a send restriction")
	require.NotPanics(t, func() { k.SweepToKeyHeirs(ctx) })
	require.Equal(t, uaeth(100), bank.Balances[string(genesis)])
}
