package app

import (
	"context"
	"encoding/json"
	"fmt"
	nodeservice "github.com/cosmos/cosmos-sdk/client/grpc/node"
	"io"
	"os"
	"path/filepath"
	"strings"

	"cosmossdk.io/log"
	storetypes "cosmossdk.io/store/types"
	"cosmossdk.io/x/feegrant"
	feegrantkeeper "cosmossdk.io/x/feegrant/keeper"
	feegrantmodule "cosmossdk.io/x/feegrant/module"
	signing "cosmossdk.io/x/tx/signing"
	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/grpc/cmtservice"
	"github.com/cosmos/cosmos-sdk/codec"
	"github.com/cosmos/cosmos-sdk/codec/address"
	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/server/api"
	"github.com/cosmos/cosmos-sdk/server/config"
	"github.com/cosmos/cosmos-sdk/server/types"
	"github.com/cosmos/cosmos-sdk/std"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	txsigning "github.com/cosmos/cosmos-sdk/types/tx/signing"
	"github.com/cosmos/cosmos-sdk/x/auth"
	authante "github.com/cosmos/cosmos-sdk/x/auth/ante"
	authkeeper "github.com/cosmos/cosmos-sdk/x/auth/keeper"
	"github.com/cosmos/cosmos-sdk/x/auth/tx"
	authtx "github.com/cosmos/cosmos-sdk/x/auth/tx"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	authzkeeper "github.com/cosmos/cosmos-sdk/x/authz/keeper"
	authzmodule "github.com/cosmos/cosmos-sdk/x/authz/module"
	"github.com/cosmos/cosmos-sdk/x/bank"
	bankkeeper "github.com/cosmos/cosmos-sdk/x/bank/keeper"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/cosmos/cosmos-sdk/x/consensus"
	consensuskeeper "github.com/cosmos/cosmos-sdk/x/consensus/keeper"
	"github.com/cosmos/gogoproto/grpc"
	"github.com/cosmos/gogoproto/proto"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/ligase"
	"github.com/whoyoujoshin/aether/x/accountauth"
	"github.com/whoyoujoshin/aether/x/agentauth"
	"github.com/whoyoujoshin/aether/x/escrow"
	"github.com/whoyoujoshin/aether/x/governance"
	"github.com/whoyoujoshin/aether/x/inflowcap"
	"github.com/whoyoujoshin/aether/x/pow"
	"github.com/whoyoujoshin/aether/x/treasury"

	capability "github.com/cosmos/ibc-go/modules/capability"
	capabilitykeeper "github.com/cosmos/ibc-go/modules/capability/keeper"
	capabilitytypes "github.com/cosmos/ibc-go/modules/capability/types"
	ica "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts"
	icacontroller "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/controller"
	icacontrollerkeeper "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/controller/keeper"
	icacontrollertypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/controller/types"
	icahostkeeper "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host/keeper"
	icahosttypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host/types"
	icatypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/types"
	transfer "github.com/cosmos/ibc-go/v8/modules/apps/transfer"
	ibctransferkeeper "github.com/cosmos/ibc-go/v8/modules/apps/transfer/keeper"
	ibctransfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	ibc "github.com/cosmos/ibc-go/v8/modules/core"
	porttypes "github.com/cosmos/ibc-go/v8/modules/core/05-port/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"
	ibckeeper "github.com/cosmos/ibc-go/v8/modules/core/keeper"
	ibctm "github.com/cosmos/ibc-go/v8/modules/light-clients/07-tendermint"
)

const Name = "aether"

// DefaultNodeHome is ~/.aether, or empty when $HOME isn't set (a systemd
// unit without User= or Environment=HOME). Only aetherd needs it, and it
// refuses to start without one; the other programs that import this
// package (paywall, faucet, agentservices...) never use it.
var DefaultNodeHome string

func init() {
	if home, err := os.UserHomeDir(); err == nil {
		DefaultNodeHome = filepath.Join(home, ".aether")
	}
}

// Bech32MainPrefix is Aether's own real account address prefix,
// replacing the SDK's generic default ("cosmos") everywhere an
// address codec is constructed.
const Bech32MainPrefix = "aether"

// SetAddressPrefixes configures the SDK's global bech32 address
// encoding to use Aether's real prefixes, then seals the config.
// Every separate binary in this project (aetherd, and every
// standalone cmd/ tool that constructs or displays an address) is
// its own independent process with its own independent copy of the
// SDK's global config -- setting this in one binary has zero effect
// on any other. This function exists as the single, shared
// implementation every binary's own init() calls, rather than
// duplicating the same literal prefix strings across many files.
func SetAddressPrefixes() {
	config := sdk.GetConfig()
	config.SetBech32PrefixForAccount(Bech32MainPrefix, Bech32MainPrefix+"pub")
	config.SetBech32PrefixForValidator(Bech32MainPrefix+"valoper", Bech32MainPrefix+"valoperpub")
	config.SetBech32PrefixForConsensusNode(Bech32MainPrefix+"valcons", Bech32MainPrefix+"valconspub")
	config.Seal()
}

var ModuleBasics = module.NewBasicManager(
	auth.AppModuleBasic{},
	bank.AppModuleBasic{},
	consensus.AppModuleBasic{},
	pow.AppModuleBasic{},
	treasury.AppModuleBasic{},
	governance.AppModuleBasic{},
	// Client-side encoding and default genesis only -- the node's own
	// registry comes from the module manager in New(), which includes
	// these two only once AuthzFeegrantActivationHeight is reached.
	authzmodule.AppModuleBasic{},
	feegrantmodule.AppModuleBasic{},
	// Same story, gated on IBCActivationHeight instead: see app/ibc.go.
	// ibctm registers the 07-tendermint light client's own ClientState /
	// ConsensusState / Header Any types: core IBC's own RegisterInterfaces
	// does NOT include these (see the light-client-as-a-module split in
	// ibc-go v8), so any tx carrying one (e.g. MsgCreateClient) fails to
	// decode ("tx parse error": unable to resolve type URL) without this.
	capability.AppModuleBasic{},
	ibc.AppModuleBasic{},
	ibctm.AppModuleBasic{},
	transfer.AppModuleBasic{},
	ica.AppModuleBasic{},
	// Same story, gated on AccountAuthActivationHeight instead: see
	// app/accountauth.go.
	accountauth.AppModuleBasic{},
	// And on EscrowActivationHeight: see app/escrow.go.
	escrow.AppModuleBasic{},
	// And on InflowCapActivationHeight: see app/inflowcap.go.
	inflowcap.AppModuleBasic{},
)

type EncodingConfig struct {
	InterfaceRegistry cdctypes.InterfaceRegistry
	Codec             codec.Codec
	TxConfig          client.TxConfig
	Amino             *codec.LegacyAmino
}

func MakeEncodingConfig() EncodingConfig {
	interfaceRegistry, err := cdctypes.NewInterfaceRegistryWithOptions(cdctypes.InterfaceRegistryOptions{
		ProtoFiles: proto.HybridResolver,
		SigningOptions: signing.Options{
			AddressCodec:          address.NewBech32Codec(Bech32MainPrefix),
			ValidatorAddressCodec: address.NewBech32Codec(sdk.Bech32PrefixValAddr),
		},
	})
	if err != nil {
		panic(err)
	}
	std.RegisterInterfaces(interfaceRegistry)
	mldsa.RegisterInterfaces(interfaceRegistry)
	agentauth.RegisterInterfaces(interfaceRegistry)
	ModuleBasics.RegisterInterfaces(interfaceRegistry)

	appCodec := codec.NewProtoCodec(interfaceRegistry)
	legacyAmino := codec.NewLegacyAmino()
	std.RegisterLegacyAminoCodec(legacyAmino)
	mldsa.RegisterLegacyAminoCodec(legacyAmino)
	ModuleBasics.RegisterLegacyAminoCodec(legacyAmino)

	txCfg, err := tx.NewTxConfigWithOptions(appCodec, tx.ConfigOptions{
		EnabledSignModes: tx.DefaultSignModes,
		SigningOptions: &signing.Options{
			AddressCodec:          address.NewBech32Codec(Bech32MainPrefix),
			ValidatorAddressCodec: address.NewBech32Codec(sdk.Bech32PrefixValAddr),
		},
	})
	if err != nil {
		panic(err)
	}

	return EncodingConfig{
		InterfaceRegistry: interfaceRegistry,
		Codec:             appCodec,
		TxConfig:          txCfg,
		Amino:             legacyAmino,
	}
}

type consensusParamsStore struct {
	storeKey storetypes.StoreKey
}

func (s consensusParamsStore) Get(ctx context.Context) (tmproto.ConsensusParams, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	bz := sdkCtx.KVStore(s.storeKey).Get([]byte("consensus_params"))
	if bz == nil {
		return tmproto.ConsensusParams{}, nil
	}
	var params tmproto.ConsensusParams
	if err := params.Unmarshal(bz); err != nil {
		return tmproto.ConsensusParams{}, err
	}
	return params, nil
}

func (s consensusParamsStore) Set(ctx context.Context, params tmproto.ConsensusParams) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	bz, err := params.Marshal()
	if err != nil {
		return err
	}
	sdkCtx.KVStore(s.storeKey).Set([]byte("consensus_params"), bz)
	return nil
}

func (s consensusParamsStore) Has(ctx context.Context) (bool, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	return sdkCtx.KVStore(s.storeKey).Has([]byte("consensus_params")), nil
}

type App struct {
	*baseapp.BaseApp
	cdc               codec.Codec
	interfaceRegistry cdctypes.InterfaceRegistry
	keys              map[string]*storetypes.KVStoreKey
	memKeys           map[string]*storetypes.MemoryStoreKey
	txConfig          client.TxConfig

	AccountKeeper         authkeeper.AccountKeeper
	BankKeeper            bankkeeper.BaseKeeper
	PowKeeper             pow.Keeper
	TreasuryKeeper        treasury.Keeper
	GovernanceKeeper      governance.Keeper
	ConsensusParamsKeeper consensuskeeper.Keeper
	// Zero-valued (unusable) until authzFeegrantWired -- see
	// AuthzFeegrantActivationHeight.
	AuthzKeeper    authzkeeper.Keeper
	FeeGrantKeeper feegrantkeeper.Keeper

	authzFeegrantWired bool

	// Zero-valued (unusable) until ibcWired -- see IBCActivationHeight.
	// IBCKeeper must be a pointer, so its Router can be set after
	// construction (see New()).
	CapabilityKeeper          *capabilitykeeper.Keeper
	IBCKeeper                 *ibckeeper.Keeper
	TransferKeeper            ibctransferkeeper.Keeper
	ICAControllerKeeper       icacontrollerkeeper.Keeper
	ICAHostKeeper             icahostkeeper.Keeper
	ScopedIBCKeeper           capabilitykeeper.ScopedKeeper
	ScopedTransferKeeper      capabilitykeeper.ScopedKeeper
	ScopedICAControllerKeeper capabilitykeeper.ScopedKeeper
	ScopedICAHostKeeper       capabilitykeeper.ScopedKeeper

	ibcWired bool

	// Zero-valued (unusable) until accountAuthWired -- see
	// AccountAuthActivationHeight.
	AccountAuthKeeper accountauth.Keeper

	accountAuthWired bool

	// Zero-valued (unusable) until escrowWired -- see EscrowActivationHeight.
	EscrowKeeper escrow.Keeper

	escrowWired bool

	// Zero-valued (unusable) until inflowCapWired -- see
	// InflowCapActivationHeight.
	InflowCapKeeper inflowcap.Keeper

	inflowCapWired bool

	// When to check the invariants at the end of a block (invariants.go);
	// off unless AETHER_INVARIANTS_EVERY is set.
	invariants invariantCheck

	// The worker this node proposes relay transactions from; see
	// app/helicase.go.
	helicase helicaseState

	sm                 *module.Manager
	BasicModuleManager module.BasicManager
}

func New(
	logger log.Logger,
	db dbm.DB,
	traceStore io.Writer,
	loadLatest bool,
	skipUpgradeHeights map[int64]bool,
	homePath string,
	invCheckPeriod uint,
	appOpts types.AppOptions,
	baseAppOptions ...func(*baseapp.BaseApp),
) types.Application {

	interfaceRegistry, err := cdctypes.NewInterfaceRegistryWithOptions(cdctypes.InterfaceRegistryOptions{
		ProtoFiles: proto.HybridResolver,
		SigningOptions: signing.Options{
			AddressCodec:          address.NewBech32Codec(Bech32MainPrefix),
			ValidatorAddressCodec: address.NewBech32Codec(sdk.Bech32PrefixValAddr),
		},
	})
	if err != nil {
		panic(err)
	}
	std.RegisterInterfaces(interfaceRegistry)
	mldsa.RegisterInterfaces(interfaceRegistry)
	agentauth.RegisterInterfaces(interfaceRegistry)
	appCodec := codec.NewProtoCodec(interfaceRegistry)

	bApp := baseapp.NewBaseApp(Name, logger, db, nil, baseAppOptions...)
	bApp.SetVersion("0.1")

	app := &App{
		invariants:        invariantsFromEnv(),
		BaseApp:           bApp,
		cdc:               appCodec,
		interfaceRegistry: interfaceRegistry,
		keys: map[string]*storetypes.KVStoreKey{
			authtypes.StoreKey:  storetypes.NewKVStoreKey(authtypes.StoreKey),
			banktypes.StoreKey:  storetypes.NewKVStoreKey(banktypes.StoreKey),
			pow.StoreKey:        storetypes.NewKVStoreKey(pow.StoreKey),
			treasury.StoreKey:   storetypes.NewKVStoreKey(treasury.StoreKey),
			governance.StoreKey: storetypes.NewKVStoreKey(governance.StoreKey),
			"consensus":         storetypes.NewKVStoreKey("consensus"),
		},
	}
	app.SetInterfaceRegistry(app.interfaceRegistry)

	// Which height-gated stores to mount follows the last height saved on
	// disk (storePlanHeight), or every one of them on a node about to
	// restore a state-sync snapshot.
	planHeight := storePlanHeight(db, appOpts)

	authzFeegrant := planAuthzFeegrant(planHeight, gates.Height(bApp.ChainID(), authzFeegrantActivationHeight))
	app.authzFeegrantWired = authzFeegrant.wire
	if authzFeegrant.wire {
		for _, name := range authzFeegrantStoreKeys {
			app.keys[name] = storetypes.NewKVStoreKey(name)
		}
	}

	ibcCutover := planIBC(planHeight, gates.Height(bApp.ChainID(), ibcActivationHeight))
	app.ibcWired = ibcCutover.wire
	if ibcCutover.wire {
		for _, name := range ibcStoreKeys {
			app.keys[name] = storetypes.NewKVStoreKey(name)
		}
	}

	accountAuthCutover := planAccountAuth(planHeight, gates.Height(bApp.ChainID(), accountAuthActivationHeight))
	app.accountAuthWired = accountAuthCutover.wire
	if accountAuthCutover.wire {
		for _, name := range accountAuthStoreKeys {
			app.keys[name] = storetypes.NewKVStoreKey(name)
		}
	}

	escrowCutover := planEscrow(planHeight, gates.Height(bApp.ChainID(), escrowActivationHeight))
	app.escrowWired = escrowCutover.wire
	if escrowCutover.wire {
		for _, name := range escrowStoreKeys {
			app.keys[name] = storetypes.NewKVStoreKey(name)
		}
	}

	inflowCapCutover := planInflowCap(planHeight, gates.Height(bApp.ChainID(), inflowCapActivationHeight))
	app.inflowCapWired = inflowCapCutover.wire
	if inflowCapCutover.wire {
		for _, name := range inflowCapStoreKeys {
			app.keys[name] = storetypes.NewKVStoreKey(name)
		}
	}

	app.MountKVStores(app.keys)

	// Memory stores are transient (never committed, no AppHash effect,
	// rebuilt fresh every process start), so unlike ibcStoreKeys they
	// don't need height-gating: always mount them. They simply go
	// unused until IBC (capability) is wired.
	app.memKeys = map[string]*storetypes.MemoryStoreKey{}
	for _, name := range ibcMemoryStoreKeys {
		app.memKeys[name] = storetypes.NewMemoryStoreKey(name)
	}
	app.MountMemoryStores(app.memKeys)

	maccPerms := map[string][]string{
		authtypes.FeeCollectorName: nil,
		pow.ModuleName:             {authtypes.Minter},
		treasury.ModuleName:        nil,
		governance.ModuleName:      {authtypes.Burner},
		// Registered unconditionally (harmless before IBC activates -- see
		// IBCActivationHeight): AccountKeeper is constructed once, early,
		// and ibctransferkeeper.NewKeeper / icahostkeeper.NewKeeper panic if
		// their module account isn't a recognized name here.
		ibctransfertypes.ModuleName: {authtypes.Minter, authtypes.Burner},
		icatypes.ModuleName:         nil,
		// Holds escrowed money. Registered unconditionally for the same
		// reason; the account itself is created at EscrowActivationHeight.
		escrow.ModuleName: nil,
	}

	app.AccountKeeper = authkeeper.NewAccountKeeper(
		appCodec,
		runtime.NewKVStoreService(app.keys[authtypes.StoreKey]),
		authtypes.ProtoBaseAccount,
		maccPerms,
		address.NewBech32Codec(Bech32MainPrefix),
		Bech32MainPrefix,
		authtypes.NewModuleAddress("gov").String(),
	)

	app.BankKeeper = bankkeeper.NewBaseKeeper(
		appCodec,
		runtime.NewKVStoreService(app.keys[banktypes.StoreKey]),
		app.AccountKeeper,
		nil,
		authtypes.NewModuleAddress("gov").String(),
		logger,
	)
	// From RecipientGuardHeight, nothing credits an address no Aether key
	// can sign for (app/recipient_guard.go).
	app.BankKeeper.AppendSendRestriction(app.recipientGuardRestriction)
	// Initialize keepers
	app.TreasuryKeeper = treasury.NewKeeper(appCodec, app.keys[treasury.StoreKey], app.BankKeeper)
	app.PowKeeper = pow.NewKeeper(appCodec, app.keys[pow.StoreKey], logger, app.BankKeeper, app.TreasuryKeeper, authtypes.NewModuleAddress(governance.ModuleName).String())

	// authority is governance's own module account -- a module account
	// has no private key, so MsgUpdateParams can only ever be invoked
	// from inside governance's own execution path (see
	// SubmitParamChangeProposal/ResolveProposal), never by a real,
	// externally-signed tx.
	app.ConsensusParamsKeeper = consensuskeeper.NewKeeper(
		appCodec,
		runtime.NewKVStoreService(app.keys["consensus"]),
		authtypes.NewModuleAddress(governance.ModuleName).String(),
		runtime.EventService{},
	)
	// See consensus.go: this wraps the real keeper's store with a
	// fallback to the pre-existing hand-rolled consensusParamsStore, so
	// swapping storage backends for something read every single block
	// can't ever risk a block seeing zero-valued consensus params.
	app.SetParamStore(consensusParamsMigratingStore{
		newStore: &app.ConsensusParamsKeeper.ParamsStore,
		oldStore: consensusParamsStore{storeKey: app.keys["consensus"]},
	})

	app.GovernanceKeeper = governance.NewKeeper(appCodec, app.keys[governance.StoreKey], app.BankKeeper, app.PowKeeper, app.TreasuryKeeper, newMsgRouter(bApp.MsgServiceRouter()))

	// SetBankKeeper is the SDK's own (self-described "ugly") v0.50
	// compatibility hook; both keepers need it for SendAuthorization
	// and allowance checks.
	var feegrantKeeper authante.FeegrantKeeper
	if authzFeegrant.wire {
		app.AuthzKeeper = authzkeeper.NewKeeper(
			runtime.NewKVStoreService(app.keys[authzkeeper.StoreKey]),
			appCodec,
			newMsgRouter(bApp.MsgServiceRouter()),
			app.AccountKeeper,
		).SetBankKeeper(app.BankKeeper)
		app.FeeGrantKeeper = feegrantkeeper.NewKeeper(
			appCodec,
			runtime.NewKVStoreService(app.keys[feegrant.StoreKey]),
			app.AccountKeeper,
		).SetBankKeeper(app.BankKeeper)
		feegrantKeeper = app.FeeGrantKeeper
	}

	// Capability + core IBC + ICS-20 transfer, gated on
	// IBCActivationHeight (see app/ibc.go for why: same reasoning as
	// authz/feegrant above).
	if ibcCutover.wire {
		app.CapabilityKeeper = capabilitykeeper.NewKeeper(appCodec, app.keys[capabilitytypes.StoreKey], app.memKeys[capabilitytypes.MemStoreKey])
		app.ScopedIBCKeeper = app.CapabilityKeeper.ScopeToModule(ibcexported.ModuleName)
		app.ScopedTransferKeeper = app.CapabilityKeeper.ScopeToModule(ibctransfertypes.ModuleName)
		app.ScopedICAControllerKeeper = app.CapabilityKeeper.ScopeToModule(icacontrollertypes.SubModuleName)
		app.ScopedICAHostKeeper = app.CapabilityKeeper.ScopeToModule(icahosttypes.SubModuleName)
		// Every module that will ever call ScopeToModule against this
		// keeper must do so before this line -- a later ScopeToModule
		// panics. This is every scope this chain has.
		app.CapabilityKeeper.Seal()

		app.IBCKeeper = ibckeeper.NewKeeper(
			appCodec,
			app.keys[ibcexported.StoreKey],
			noLegacyParamSubspace{},
			selfConsensusStakingShim{app: app},
			newNoIBCSoftwareUpgrades(),
			app.ScopedIBCKeeper,
			authtypes.NewModuleAddress(governance.ModuleName).String(),
		)

		app.TransferKeeper = ibctransferkeeper.NewKeeper(
			appCodec,
			app.keys[ibctransfertypes.StoreKey],
			noLegacyParamSubspace{},
			// ICS4Wrapper: no fee middleware, so the base channel keeper,
			// behind the inflow cap's record of vouchers in flight.
			inflowcap.NewICS4Wrapper(app.IBCKeeper.ChannelKeeper, inflowCapHost{app}),
			app.IBCKeeper.ChannelKeeper,
			app.IBCKeeper.PortKeeper,
			app.AccountKeeper,
			app.BankKeeper,
			app.ScopedTransferKeeper,
			authtypes.NewModuleAddress(governance.ModuleName).String(),
		)

		app.ICAControllerKeeper = icacontrollerkeeper.NewKeeper(
			appCodec,
			app.keys[icacontrollertypes.StoreKey],
			noLegacyParamSubspace{},
			app.IBCKeeper.ChannelKeeper, // ICS4Wrapper: no fee middleware
			app.IBCKeeper.ChannelKeeper,
			app.IBCKeeper.PortKeeper,
			app.ScopedICAControllerKeeper,
			newMsgRouter(app.MsgServiceRouter()),
			authtypes.NewModuleAddress(governance.ModuleName).String(),
		)
		app.ICAHostKeeper = icahostkeeper.NewKeeper(
			appCodec,
			app.keys[icahosttypes.StoreKey],
			noLegacyParamSubspace{},
			app.IBCKeeper.ChannelKeeper,
			app.IBCKeeper.ChannelKeeper,
			app.IBCKeeper.PortKeeper,
			app.AccountKeeper,
			app.ScopedICAHostKeeper,
			newMsgRouter(app.MsgServiceRouter()),
			authtypes.NewModuleAddress(governance.ModuleName).String(),
		)
		// Needed for the host's own module-safe query passthrough
		// (MsgModuleQuerySafe): without it, RegisterServices panics with
		// "query router must not be nil" the moment IBC wires up.
		app.ICAHostKeeper.WithQueryRouter(app.GRPCQueryRouter())

		ibcRouter := porttypes.NewRouter()
		// Ligase wraps transfer: a transfer to the Ligase address can carry
		// an instruction for x/escrow (see app/ligase.go). The inflow cap
		// wraps both, so it sees every received transfer before Ligase
		// acts on it (see app/inflowcap.go).
		// Outermost of all, escrowIndexModule records a new transfer
		// channel's escrow address for the recipient guard
		// (app/escrow_lookup.go).
		ibcRouter.AddRoute(ibctransfertypes.ModuleName, escrowIndexModule{IBCModule: inflowcap.NewIBCModule(
			ligase.NewIBCModule(transfer.NewIBCModule(app.TransferKeeper), ligaseHost{app}),
			inflowCapHost{app}), app: app})
		// nil: no custom authentication module wraps the controller --
		// every icacontroller.IBCMiddleware callback checks "im.app !=
		// nil" before delegating (see ibc-go's ibc_middleware.go), so
		// this is the documented way to let any account register and
		// control its own interchain account directly through the
		// controller's own Msg service, with no auth-module gatekeeping.
		ibcRouter.AddRoute(icacontrollertypes.SubModuleName, icacontroller.NewIBCMiddleware(nil, app.ICAControllerKeeper))
		// The host sits behind a gate that turns it off on aether-1 from
		// ICAHostOffHeight (app/ica_host_gate.go).
		ibcRouter.AddRoute(icahosttypes.SubModuleName, newICAHostGate(app.ICAHostKeeper))
		app.IBCKeeper.SetRouter(ibcRouter)
	}

	// Pluggable account abstraction, gated on AccountAuthActivationHeight
	// (see app/accountauth.go for why: same reasoning as authz/feegrant
	// and IBC above).
	if accountAuthCutover.wire {
		app.AccountAuthKeeper = accountauth.NewKeeper(appCodec, app.keys[accountauth.StoreKey], newMsgRouter(app.MsgServiceRouter())).WithAccountKeeper(app.AccountKeeper).WithBankKeeper(app.BankKeeper)
	}
	if escrowCutover.wire {
		app.EscrowKeeper = escrow.NewKeeper(appCodec, app.keys[escrow.StoreKey], app.BankKeeper, logger).WithPayeeCheck(app.checkRecipient).WithBondRule(jobBoardAddress(), bondTakeOn).WithBondAddressCompare(bondAddressCompareOn)
	}
	if inflowCapCutover.wire {
		app.InflowCapKeeper = inflowcap.NewKeeper(appCodec, app.keys[inflowcap.StoreKey], app.BankKeeper, authtypes.NewModuleAddress(governance.ModuleName).String()).WithSpreadLock(app.GovernanceKeeper.CheckSpreadInflowCap)
	}

	// Module manager
	powModule := pow.NewAppModule(appCodec, app.PowKeeper)

	governanceModule := governance.NewAppModule(appCodec, app.GovernanceKeeper)
	consensusModule := consensus.NewAppModule(appCodec, app.ConsensusParamsKeeper)

	modules := []module.AppModule{
		auth.NewAppModule(appCodec, app.AccountKeeper, nil, nil),
		bank.NewAppModule(appCodec, app.BankKeeper, app.AccountKeeper, nil),
		consensusModule,
		powModule,
		treasury.NewAppModule(appCodec, app.TreasuryKeeper),
		governanceModule,
	}
	// Appended last so the existing modules' genesis and begin/end-block
	// order is unchanged.
	if authzFeegrant.wire {
		modules = append(modules,
			// With message servers that retire grants made by a key the
			// granter no longer has (app/key_change_revokes.go).
			retiringAuthzModule{
				AppModule: authzmodule.NewAppModule(appCodec, app.AuthzKeeper, app.AccountKeeper, app.BankKeeper, app.interfaceRegistry),
				keeper:    app.AuthzKeeper, aa: &app.AccountAuthKeeper, cdc: appCodec,
			},
			retiringFeegrantModule{
				AppModule: feegrantmodule.NewAppModule(appCodec, app.AccountKeeper, app.BankKeeper, app.FeeGrantKeeper, app.interfaceRegistry),
				keeper:    app.FeeGrantKeeper, aa: &app.AccountAuthKeeper,
			},
		)
	}
	if ibcCutover.wire {
		modules = append(modules,
			capability.NewAppModule(appCodec, *app.CapabilityKeeper, false),
			ibc.NewAppModule(app.IBCKeeper),
			ibctm.NewAppModule(),
			transfer.NewAppModule(app.TransferKeeper),
			ica.NewAppModule(&app.ICAControllerKeeper, &app.ICAHostKeeper),
		)
	}
	if accountAuthCutover.wire {
		modules = append(modules, accountauth.NewAppModule(app.AccountAuthKeeper))
	}
	if escrowCutover.wire {
		modules = append(modules, escrow.NewAppModule(app.EscrowKeeper))
	}
	if inflowCapCutover.wire {
		modules = append(modules, inflowcap.NewAppModule(app.InflowCapKeeper))
	}
	app.sm = module.NewManager(modules...)

	app.BasicModuleManager = module.NewBasicManagerFromManager(app.sm, nil)
	app.BasicModuleManager.RegisterInterfaces(app.interfaceRegistry)

	configurator := module.NewConfigurator(appCodec, app.MsgServiceRouter(), app.GRPCQueryRouter())
	app.sm.RegisterServices(configurator)

	txConfig, err := tx.NewTxConfigWithOptions(appCodec, tx.ConfigOptions{
		EnabledSignModes: tx.DefaultSignModes,
		SigningOptions: &signing.Options{
			AddressCodec:          address.NewBech32Codec(Bech32MainPrefix),
			ValidatorAddressCodec: address.NewBech32Codec(sdk.Bech32PrefixValAddr),
		},
	})
	if err != nil {
		panic(err)
	}
	bApp.SetTxDecoder(txConfig.TxDecoder())
	// PrepareProposal re-encodes each transaction it takes from the
	// app-side mempool (app.toml mempool.max-txs >= 0).
	bApp.SetTxEncoder(txConfig.TxEncoder())
	app.txConfig = txConfig

	// The SDK's ante handler with key rotation's SetPubKeyDecorator
	// (app/rotation_ante.go).
	stdAnteHandler, err := newAnteChain(authante.HandlerOptions{
		AccountKeeper:   app.AccountKeeper,
		BankKeeper:      app.BankKeeper,
		SignModeHandler: txConfig.SignModeHandler(),
		FeegrantKeeper:  retiringFeegrant(feegrantKeeper, &app.AccountAuthKeeper),
		// The minimum gas price, except for a lone native mining
		// submission with valid proof-of-work (app/mining_fee.go).
		TxFeeChecker: miningFeeChecker(app.PowKeeper),
		SigGasConsumer: func(meter storetypes.GasMeter, sig txsigning.SignatureV2, params authtypes.Params) error {
			switch sig.PubKey.(type) {
			case *mldsa.PubKey:
				// Deliberate, modest cost reflecting real measured ML-DSA-44
				// verification speed (microseconds, per design research) --
				// not scaled up to match its larger byte size, since that
				// cost is already charged separately via tx_size_cost_per_byte.
				meter.ConsumeGas(2000, "ante verify: mldsa44")
				return nil
			default:
				return authante.DefaultSigVerificationGasConsumer(meter, sig, params)
			}
		},
	})
	if err != nil {
		panic(err)
	}

	// Wrap with our PostQuantumDecorator (outermost)
	// The decorator calls next (the standard handler) after its own logic.
	pqDecorator := NewPostQuantumDecorator()
	anteHandler := func(ctx sdk.Context, tx sdk.Tx, simulate bool) (newCtx sdk.Context, err error) {
		// A proposer-included relay transaction has no signature to check
		// (see app/helicase.go); everything else is signed and must be
		// ML-DSA-44.
		if app.helicaseActive(ctx.BlockHeight()) && isHelicaseTx(tx) {
			return helicaseAnteHandle(ctx, tx, simulate)
		}
		if err := app.checkCappedGrants(ctx, tx); err != nil {
			return ctx, err
		}
		if err := app.checkRotationMsgs(ctx, tx); err != nil {
			return ctx, err
		}
		if err := app.checkProposalFloor(ctx, tx); err != nil {
			return ctx, err
		}
		newCtx, err = pqDecorator.AnteHandle(ctx, tx, simulate, stdAnteHandler)
		if err == nil && simulate {
			consumeSimulatedMLDSASigGas(newCtx, tx, app.AccountKeeper.GetParams(newCtx).TxSizeCostPerByte)
			app.consumeSimulatedFeeGas(newCtx, tx)
		}
		return newCtx, err
	}

	app.SetAnteHandler(anteHandler)
	wrapHelicaseMempool(bApp)
	proposals := baseapp.NewDefaultProposalHandler(bApp.Mempool(), bApp)
	app.SetPrepareProposal(app.helicasePrepareProposal(app.fairFindsPrepareProposal(proposals.PrepareProposalHandler())))
	app.SetProcessProposal(app.helicaseProcessProposal(proposals.ProcessProposalHandler()))
	app.SetInitChainer(app.InitChainer)
	app.SetBeginBlocker(app.BeginBlocker)
	app.SetEndBlocker(app.EndBlocker)
	if authzFeegrant.addStores || ibcCutover.addStores || accountAuthCutover.addStores || escrowCutover.addStores || inflowCapCutover.addStores {
		var added []string
		if authzFeegrant.addStores {
			added = append(added, authzFeegrantStoreKeys...)
		}
		if ibcCutover.addStores {
			added = append(added, ibcStoreKeys...)
		}
		if accountAuthCutover.addStores {
			added = append(added, accountAuthStoreKeys...)
		}
		if escrowCutover.addStores {
			added = append(added, escrowStoreKeys...)
		}
		if inflowCapCutover.addStores {
			added = append(added, inflowCapStoreKeys...)
		}
		app.SetStoreLoader(func(ms storetypes.CommitMultiStore) error {
			return ms.LoadLatestVersionAndUpgrade(&storetypes.StoreUpgrades{Added: added})
		})
	}
	if loadLatest {
		if err := app.LoadLatestVersion(); err != nil {
			panic(fmt.Errorf("error loading last version: %w", err))
		}
	}

	return app
}

func (app *App) InitChainer(ctx sdk.Context, req *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
	fmt.Printf(">>> InitChainer called! Validators: %d\n", len(req.Validators))
	var genesisState map[string]json.RawMessage
	if err := json.Unmarshal(req.AppStateBytes, &genesisState); err != nil {
		return nil, err
	}
	// On a fresh chain every module is wired from the start (package
	// gates), and none waits for an activation block to run its genesis.
	// A module the genesis file leaves out starts from its defaults, as
	// it would have at its testnet activation height.
	if gates.Fresh(ctx.ChainID()) {
		for name, def := range app.BasicModuleManager.DefaultGenesis(app.cdc) {
			if _, ok := genesisState[name]; !ok {
				genesisState[name] = def
			}
		}
	}

	if _, err := app.sm.InitGenesis(ctx, app.cdc, genesisState); err != nil {
		// This chain has no x/staking module — validators come directly
		// from genesis.json's consensus.validators (req.Validators), not
		// from module-aggregated ValidatorUpdates. The module manager
		// treats an empty aggregated validator set as fatal by default;
		// that check doesn't apply to our design, so we tolerate exactly
		// this one known, expected error and let any other error through.
		if !strings.Contains(err.Error(), "validator set is empty after InitGenesis") {
			return nil, err
		}
	}

	for _, v := range req.Validators {
		if err := app.PowKeeper.BootstrapValidator(ctx, v.PubKey); err != nil {
			return nil, err
		}
	}

	if req.ConsensusParams != nil {
		if err := app.StoreConsensusParams(ctx, *req.ConsensusParams); err != nil {
			return nil, err
		}
	}

	return &abci.ResponseInitChain{
		ConsensusParams: req.ConsensusParams,
		Validators:      req.Validators,
		AppHash:         app.LastCommitID().Hash,
	}, nil
}
func (app *App) BeginBlocker(ctx sdk.Context) (sdk.BeginBlock, error) {
	if err := app.checkAuthzFeegrantActivation(ctx); err != nil {
		return sdk.BeginBlock{}, err
	}
	if err := app.checkIBCActivation(ctx); err != nil {
		return sdk.BeginBlock{}, err
	}
	if err := app.checkAccountAuthActivation(ctx); err != nil {
		return sdk.BeginBlock{}, err
	}
	if err := app.checkEscrowActivation(ctx); err != nil {
		return sdk.BeginBlock{}, err
	}
	if app.escrowWired {
		// Once, at BondTakeHeight: index the bonds already open (x/escrow/bonds.go).
		app.EscrowKeeper.IndexOpenBonds(ctx)
	}
	// Every module account exists from here (module_accounts.go).
	app.ensureModuleAccountsAt(ctx)
	if err := app.checkInflowCapActivation(ctx); err != nil {
		return sdk.BeginBlock{}, err
	}
	// Once, at EscrowLookupHeight: index the transfer channels already
	// open by escrow address (escrow_lookup.go).
	app.indexTransferEscrows(ctx)
	if err := app.MigrateConsensusParamsToNewStore(ctx); err != nil {
		return sdk.BeginBlock{}, err
	}
	app.PowKeeper.Heartbeat(ctx)
	app.TreasuryKeeper.Heartbeat(ctx)
	app.GovernanceKeeper.Heartbeat(ctx)
	return app.sm.BeginBlock(ctx)
}

func (app *App) EndBlocker(ctx sdk.Context) (sdk.EndBlock, error) {
	res, err := app.sm.EndBlock(ctx)
	if err != nil {
		return res, err
	}
	// After every module's EndBlock, so it moves this block's fees too.
	// BaseApp reports only the events res carries, so the sweep's go on
	// the end of them.
	em := sdk.NewEventManager()
	if err := app.sweepFeesToTreasury(ctx.WithEventManager(em)); err != nil {
		return res, err
	}
	// Key rotations and recovery-set changes due at this height
	// (x/accountauth, from RotationActivationHeight).
	if app.accountAuthWired {
		app.AccountAuthKeeper.ApplyDueRotations(ctx.WithEventManager(em))
	}
	res.Events = append(res.Events, em.ABCIEvents()...)
	if err := app.checkInvariantsAtEnd(ctx); err != nil {
		return res, err
	}
	return res, nil
}

// Required methods
// RegisterAPIRoutes wires the REST API (the gRPC gateway) when a node's
// app.toml has [api] enable = true: every module's query routes, the tx
// service (simulate, broadcast, lookups), the CometBFT service (node
// info, blocks) and the node service. Wallets and apps such as Osmosis's
// read balances through it. Off by default, served from the node's own
// gRPC handlers; query-only, with no state or AppHash effect. Before it
// this was empty, so an enabled API answered 501 on every path.
func (app *App) RegisterAPIRoutes(apiSvr *api.Server, apiConfig config.APIConfig) {
	clientCtx := apiSvr.ClientCtx
	apiSvr.Router.Use(guardGatewayMethods)
	authtx.RegisterGRPCGatewayRoutes(clientCtx, apiSvr.GRPCGatewayRouter)
	cmtservice.RegisterGRPCGatewayRoutes(clientCtx, apiSvr.GRPCGatewayRouter)
	nodeservice.RegisterGRPCGatewayRoutes(clientCtx, apiSvr.GRPCGatewayRouter)
	app.BasicModuleManager.RegisterGRPCGatewayRoutes(clientCtx, apiSvr.GRPCGatewayRouter)
}

func (app *App) RegisterGRPCServerWithSkipCheckHeader(grpcSrv grpc.Server, skip bool) {}
func (app *App) RegisterTxService(clientCtx client.Context) {
	authtx.RegisterTxService(app.BaseApp.GRPCQueryRouter(), clientCtx, app.BaseApp.Simulate, app.interfaceRegistry)
}

// RegisterTendermintService serves cosmos.base.tendermint.v1beta1
// (latest block, node info) over gRPC. Query-only: no state or
// AppHash effect.
func (app *App) RegisterTendermintService(clientCtx client.Context) {
	cmtservice.RegisterTendermintService(clientCtx, app.BaseApp.GRPCQueryRouter(), app.interfaceRegistry, app.Query)
}

// RegisterNodeService serves cosmos.base.node.v1beta1 (the node's
// config, its minimum gas price among it) over gRPC, so wallets and
// services pay that price without being told it (wallet.FeeSetting).
// Query-only: no state or AppHash effect.
func (app *App) RegisterNodeService(clientCtx client.Context, cfg config.Config) {
	nodeservice.RegisterNodeService(clientCtx, app.GRPCQueryRouter(), cfg)
}
func (app *App) GetModuleManager() *module.Manager { return app.sm }
