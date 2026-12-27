package pow

import (
	"context"
	"cosmossdk.io/math"
	"encoding/json"
	abci "github.com/cometbft/cometbft/abci/types"
	crypto "github.com/cometbft/cometbft/proto/tendermint/crypto"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/grpc-ecosystem/grpc-gateway/runtime"

	"github.com/whoyoujoshin/aether/gates"
)

var (
	_ module.AppModule      = AppModule{}
	_ module.AppModuleBasic = AppModuleBasic{}
)

type AppModuleBasic struct{}

func (AppModuleBasic) Name() string {
	return ModuleName
}

func (AppModuleBasic) RegisterLegacyAminoCodec(cdc *codec.LegacyAmino) {}

func (AppModuleBasic) RegisterInterfaces(registry cdctypes.InterfaceRegistry) {
	registry.RegisterImplementations((*sdk.Msg)(nil), &MsgSubmitPoW{})
	registry.RegisterImplementations((*sdk.Msg)(nil), &MsgRegisterValidatorPubkey{})
	registry.RegisterImplementations((*sdk.Msg)(nil), &MsgUpdateParams{})
}

func (AppModuleBasic) DefaultGenesis(cdc codec.JSONCodec) json.RawMessage {
	genState := DefaultGenesisState()
	bz, _ := json.Marshal(&genState)
	return bz
}

func (AppModuleBasic) ValidateGenesis(cdc codec.JSONCodec, config client.TxEncodingConfig, bz json.RawMessage) error {
	var genState GenesisState
	return json.Unmarshal(bz, &genState)
}

func (AppModuleBasic) RegisterGRPCGatewayRoutes(ctx client.Context, mux *runtime.ServeMux) {}

type AppModule struct {
	AppModuleBasic
	keeper Keeper
	cdc    codec.Codec
}

func NewAppModule(cdc codec.Codec, keeper Keeper) AppModule {
	return AppModule{
		AppModuleBasic: AppModuleBasic{},
		keeper:         keeper,
		cdc:            cdc,
	}
}

func (am AppModule) IsAppModule() {}

func (am AppModule) IsOnePerModuleType() {}

func (am AppModule) RegisterServices(cfg module.Configurator) {
	RegisterMsgServer(cfg.MsgServer(), NewMsgServerImpl(am.keeper))
	RegisterQueryServer(cfg.QueryServer(), NewQueryServerImpl(am.keeper))
}

func (am AppModule) ConsensusVersion() uint64 {
	return 1
}

func (am AppModule) InitGenesis(ctx sdk.Context, cdc codec.JSONCodec, data json.RawMessage) []abci.ValidatorUpdate {
	var genState GenesisState
	json.Unmarshal(data, &genState)

	am.keeper.SetDifficulty(ctx, math.NewInt(int64(genState.Params.Difficulty)))
	am.keeper.SetMinDifficulty(ctx, int64(genState.Params.MinDifficulty))
	am.keeper.SetMaxDifficulty(ctx, int64(genState.Params.MaxDifficulty))
	am.keeper.SetTargetBlockTime(ctx, genState.Params.TargetBlockTime)
	am.keeper.SetEpochLength(ctx, genState.Params.EpochLength)
	am.keeper.SetTopKSize(ctx, genState.Params.TopKSize)
	am.keeper.SetBondCooldown(ctx, genState.Params.BondCooldown)
	am.keeper.SetRecencyWindowK(ctx, genState.Params.RecencyWindowK)
	am.keeper.SetBeaconRoundsPerBlock(ctx, genState.Params.BeaconRoundsPerBlock)
	am.keeper.initRewardSchedule(ctx, genState.RewardScheduleStart)

	// This ValidatorUpdate is a genuinely dummy placeholder -- a zeroed
	// ed25519 key with an arbitrary large power -- never actually used as
	// real validator data. At genesis specifically, CometBFT's own
	// consensus engine takes its authoritative initial validator set
	// directly from genesis.json's own "validators" section, not from a
	// module's InitGenesis return value; this return is functionally
	// inert at genesis. The REAL validator tracking (including the
	// genesis/bootstrap validator specifically) happens separately, in
	// app.go's InitChainer, via Keeper.BootstrapValidator -- see that
	// function's own documentation for the real logic. This dummy value
	// is kept only because InitGenesis's signature requires returning
	// SOME []abci.ValidatorUpdate; it is confirmed harmless in practice
	// but is fragile/confusing for any future tooling or explorer that
	// might naively parse InitGenesis's return value expecting it to
	// reflect real validator state.
	return []abci.ValidatorUpdate{
		{
			PubKey: crypto.PublicKey{
				Sum: &crypto.PublicKey_Ed25519{
					Ed25519: make([]byte, 32),
				},
			},
			Power: 1000000000000,
		},
	}
}

func (am AppModule) ExportGenesis(ctx sdk.Context, cdc codec.JSONCodec) json.RawMessage {
	genState := GenesisState{
		Params: Params{
			BlockReward: int(am.keeper.GetBlockReward(ctx).Int64()),
			Difficulty:  int(am.keeper.GetDifficulty(ctx).Int64()),
		},
	}
	if start, ok := am.keeper.GetRewardScheduleStart(ctx); ok {
		genState.RewardScheduleStart = start
	}
	bz, _ := json.Marshal(&genState)
	return bz
}

func (am AppModule) EndBlock(ctx context.Context) ([]abci.ValidatorUpdate, error) {
	updates := am.endBlockUpdates(sdk.UnwrapSDKContext(ctx))
	updates, dropped := DedupeValidatorUpdates(updates)
	if dropped > 0 {
		am.keeper.logger.Error("validator updates named a consensus key more than once; kept the last update for each so the block can commit",
			"height", sdk.UnwrapSDKContext(ctx).BlockHeight(), "dropped", dropped)
	}
	// From ValidatorSetGuardHeight: nothing CometBFT would refuse for
	// the set's sake leaves here (set_guard.go).
	updates = am.keeper.GuardValidatorUpdates(sdk.UnwrapSDKContext(ctx), updates)
	return updates, nil
}

// endBlockUpdates does EndBlock's work and returns every validator
// update it produced, repeats and all.
func (am AppModule) endBlockUpdates(sdkCtx sdk.Context) []abci.ValidatorUpdate {

	am.keeper.applyRescue(sdkCtx)
	// Before PayOwed: a top-up to an active validator is owed like any
	// reward above its floor (find_settle.go).
	am.keeper.SettleFinds(sdkCtx)
	am.keeper.ReleaseMaturedEscrows(sdkCtx)
	am.keeper.PayOwed(sdkCtx)
	am.keeper.SweepToKeyHeirs(sdkCtx)
	am.keeper.RecordRecentBlock(sdkCtx)

	// Folds this block into the current epoch's randomness-beacon
	// accumulator (a no-op before RandomnessBeaconActivationHeight).
	// Run before this epoch's own ComputeValidatorUpdates call below,
	// though correctness doesn't actually depend on that ordering --
	// selection uses epoch-1's already-finalized seed, never this
	// epoch's own. See beacon.go.
	am.keeper.AdvanceBeacon(sdkCtx)

	// Immediate removals from misbehavior: unconditional, every block --
	// independent of epoch timing. A banned validator must lose voting
	// power the same block their ban is processed, not wait for the next
	// epoch boundary.
	var updates []abci.ValidatorUpdate
	for _, minerAddr := range am.keeper.IteratePendingRemovals(sdkCtx) {
		pubkey, ok := am.keeper.GetValidatorPubkey(sdkCtx, minerAddr)
		if ok {
			if update, ok := am.keeper.toValidatorUpdate(pubkey, 0, minerAddr); ok {
				updates = append(updates, update)
			}
		}
		am.keeper.ClearPendingRemoval(sdkCtx, minerAddr)
	}

	// Immediate revocation of an OLD consensus key's real CometBFT
	// voting power on rotation -- unconditional, every block,
	// independent of epoch timing, same as the removals above.
	// Height-gated (see RotationRevocationActivationHeight) for the
	// same reason as every other gate in this file: an unconditional
	// change to what gets emitted here is exactly the class of change
	// that has twice now broken fresh-node replay on this chain, even
	// though a live-history audit found this specific path was never
	// actually exercised.
	if gates.On(sdkCtx, RotationRevocationActivationHeight) {
		for _, entry := range am.keeper.IteratePendingKeyRevocations(sdkCtx) {
			if update, ok := am.keeper.toValidatorUpdate(entry.OldPubkey, 0, entry.MinerAddr); ok {
				updates = append(updates, update)
			}
			am.keeper.ClearPendingKeyRevocation(sdkCtx, entry.MinerAddr)
		}
	}

	// A genuine, one-time, live correction -- unconditional, every
	// block, independent of epoch timing -- for a real gap: the
	// genesis bootstrap validator's actual voting power was never
	// corrected down to the standard flat value. Height-gated (see
	// BootstrapPowerCorrectionHeight) so a node replaying history from
	// genesis applies it at the same real height a continuously-running
	// node did; a no-op at every other height.
	updates = append(updates, am.keeper.CorrectBootstrapPower(sdkCtx)...)

	epochLength := am.keeper.GetEpochLength(sdkCtx)
	if epochLength <= 0 {
		return updates
	}

	height := sdkCtx.BlockHeight()
	if (height+1)%epochLength != 0 {
		return updates
	}

	epoch := am.keeper.CurrentEpoch(sdkCtx)
	epochUpdates := am.keeper.ComputeValidatorUpdates(sdkCtx, epoch)
	updates = append(updates, epochUpdates...)
	return updates
}

func (am AppModule) BeginBlock(ctx context.Context) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	// Once, at ValidatorSetGuardHeight, before this block changes the
	// active set: record the consensus keys holding power (set_guard.go).
	am.keeper.SeedCometKeys(sdkCtx)
	am.keeper.StartSmoothRetarget(sdkCtx)
	am.keeper.ProcessMisbehavior(sdkCtx)
	am.keeper.CheckValidatorLiveness(sdkCtx)
	return nil
}
