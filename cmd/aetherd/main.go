package main

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cast"
	"github.com/spf13/cobra"

	"cosmossdk.io/log"
	feegrantcli "cosmossdk.io/x/feegrant/client/cli"
	cmtcfg "github.com/cometbft/cometbft/config"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/client/keys"
	"github.com/cosmos/cosmos-sdk/client/rpc"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	"github.com/cosmos/cosmos-sdk/server"
	svrcmd "github.com/cosmos/cosmos-sdk/server/cmd"
	serverconfig "github.com/cosmos/cosmos-sdk/server/config"
	servertypes "github.com/cosmos/cosmos-sdk/server/types"
	authcmd "github.com/cosmos/cosmos-sdk/x/auth/client/cli"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	authzcli "github.com/cosmos/cosmos-sdk/x/authz/client/cli"
	bankcli "github.com/cosmos/cosmos-sdk/x/bank/client/cli"
	icacli "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/client/cli"
	ibctransfercli "github.com/cosmos/ibc-go/v8/modules/apps/transfer/client/cli"
	ibccli "github.com/cosmos/ibc-go/v8/modules/core/client/cli"
	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/mainnet"
	accountauthcli "github.com/whoyoujoshin/aether/x/accountauth/client/cli"
	agentauthcli "github.com/whoyoujoshin/aether/x/agentauth/client/cli"
	escrowcli "github.com/whoyoujoshin/aether/x/escrow/client/cli"
	governancecli "github.com/whoyoujoshin/aether/x/governance/client/cli"
	inflowcapcli "github.com/whoyoujoshin/aether/x/inflowcap/client/cli"
	powcli "github.com/whoyoujoshin/aether/x/pow/client/cli"
	treasurycli "github.com/whoyoujoshin/aether/x/treasury/client/cli"
)

var encodingConfig = app.MakeEncodingConfig()

var initClientCtx = client.Context{}.
	WithCodec(encodingConfig.Codec).
	WithInterfaceRegistry(encodingConfig.InterfaceRegistry).
	WithTxConfig(encodingConfig.TxConfig).
	WithLegacyAmino(encodingConfig.Amino).
	WithInput(os.Stdin).
	WithBroadcastMode(flags.BroadcastSync).
	WithHomeDir(app.DefaultNodeHome).
	WithViper("").
	WithAccountRetriever(authtypes.AccountRetriever{}).
	WithKeyringOptions(func(options *keyring.Options) {
		options.SupportedAlgos = append(options.SupportedAlgos, mldsa.Algo)
	})

func init() {
	app.SetAddressPrefixes()
}

func main() {
	if app.DefaultNodeHome == "" {
		// As before, when this was a panic in the app package: no guessing a home.
		fmt.Fprintln(os.Stderr, "aetherd: $HOME is not set (in a systemd unit: Environment=HOME=/root)")
		os.Exit(1)
	}
	rootCmd := &cobra.Command{
		Use:   "aetherd",
		Short: "Aether Network daemon",
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if err := client.SetCmdClientContextHandler(initClientCtx, cmd); err != nil {
				return err
			}
			if err := applySignsFor(cmd); err != nil {
				return err
			}
			customAppTemplate, customAppConfig := initAppConfig()
			return server.InterceptConfigsPreRunHandler(cmd, customAppTemplate, customAppConfig, cmtcfg.DefaultConfig())
		},
	}

	keysCmd := keys.Commands()
	for _, subCmd := range keysCmd.Commands() {
		if subCmd.Name() == "add" {
			keysCmd.RemoveCommand(subCmd)
			break
		}
	}
	keysCmd.AddCommand(NewAddMLDSAKeyCmd())

	rootCmd.AddCommand(
		newInitCmd(),
		keysCmd,
		newRescueCmd(),
	)
	server.AddCommands(
		rootCmd,
		app.DefaultNodeHome,
		createApp,
		nil,
		addHelicaseFlags,
	)

	txCmd := &cobra.Command{
		Use:                        "tx",
		Short:                      "Transactions subcommands",
		DisableFlagParsing:         true,
		SuggestionsMinimumDistance: 2,
		RunE:                       client.ValidateCmd,
	}
	txCmd.AddCommand(
		authcmd.GetSignCommand(),
		authcmd.GetBroadcastCommand(),
		powcli.NewTxCmd(),
		governancecli.NewTxCmd(),
		bankcli.NewTxCmd(addresscodec.NewBech32Codec(app.Bech32MainPrefix)),
		authzcli.GetTxCmd(addresscodec.NewBech32Codec(app.Bech32MainPrefix)),
		feegrantcli.GetTxCmd(addresscodec.NewBech32Codec(app.Bech32MainPrefix)),
		ibccli.GetTxCmd(),
		ibctransfercli.NewTxCmd(),
		icacli.NewTxCmd(),
		accountauthcli.NewTxCmd(),
		agentauthcli.NewTxCmd(),
		escrowcli.NewTxCmd(),
		inflowcapcli.NewTxCmd(),
	)
	setDefaultGas(txCmd, defaultGasLimit)
	wrapPositionalSenders(txCmd)
	rootCmd.AddCommand(txCmd)

	queryCmd := &cobra.Command{
		Use:                        "query",
		Aliases:                    []string{"q"},
		Short:                      "Querying subcommands",
		DisableFlagParsing:         true,
		SuggestionsMinimumDistance: 2,
		RunE:                       client.ValidateCmd,
	}
	queryCmd.AddCommand(
		rpc.ValidatorCommand(),
		authcmd.QueryTxCmd(),
		authcmd.QueryTxsByEventsCmd(),
	)
	queryCmd.AddCommand(powcli.GetQueryCmd())
	queryCmd.AddCommand(governancecli.GetQueryCmd())
	queryCmd.AddCommand(treasurycli.GetQueryCmd())
	queryCmd.AddCommand(accountauthcli.GetQueryCmd())
	queryCmd.AddCommand(escrowcli.GetQueryCmd())
	queryCmd.AddCommand(inflowcapcli.GetQueryCmd())
	queryCmd.AddCommand(bankQueryCmd(), authzQueryCmd(), feegrantQueryCmd())

	app.ModuleBasics.AddQueryCommands(queryCmd)
	rootCmd.AddCommand(queryCmd)

	if err := svrcmd.Execute(rootCmd, "AETHERD", app.DefaultNodeHome); err != nil {
		fmt.Fprintln(rootCmd.OutOrStderr(), err)
		os.Exit(1)
	}
}

// defaultGasLimit replaces the SDK's 200,000 default: with an ML-DSA-44
// signature (and, on an account's first transaction, its public key)
// charged per byte, a plain send with a memo can need more -- a devnet
// bank send with a short memo used 200,389 and failed out of gas. The
// repo's other tools (wallet, faucet, powminer, agentmcp) already use
// this. --gas still overrides it.
const defaultGasLimit = "400000"

// setDefaultGas sets the --gas default on every transaction command
// under cmd.
func setDefaultGas(cmd *cobra.Command, gas string) {
	if f := cmd.Flags().Lookup(flags.FlagGas); f != nil {
		f.DefValue = gas
		_ = f.Value.Set(gas)
	}
	for _, sub := range cmd.Commands() {
		setDefaultGas(sub, gas)
	}
}

func initAppConfig() (string, interface{}) {
	srvCfg := serverconfig.DefaultConfig()
	// The chain's minimum (mainnet.MinGasPrices). It was "0.0001aeth", a
	// denom nothing is paid in, so a node left on the default refused every
	// fee in uaeth.
	srvCfg.MinGasPrices = mainnet.MinGasPrices
	return serverconfig.DefaultConfigTemplate, srvCfg
}

func createApp(
	logger log.Logger,
	db dbm.DB,
	traceStore io.Writer,
	appOpts servertypes.AppOptions,
) servertypes.Application {
	skipUpgradeHeights := make(map[int64]bool)
	for _, h := range cast.ToIntSlice(appOpts.Get(server.FlagUnsafeSkipUpgrades)) {
		skipUpgradeHeights[int64(h)] = true
	}

	homePath := cast.ToString(appOpts.Get(flags.FlagHome))
	invCheckPeriod := cast.ToUint(appOpts.Get(server.FlagInvCheckPeriod))
	baseAppOptions := server.DefaultBaseappOptions(appOpts)
	// The priority mempool, so a fee over the minimum price is a tip
	// (app/tipping.go). It replaces DefaultBaseappOptions' mempool.
	baseAppOptions = append(baseAppOptions, app.TippingMempoolOption(appOpts))

	a := app.New(
		logger,
		db,
		traceStore,
		true,
		skipUpgradeHeights,
		homePath,
		invCheckPeriod,
		appOpts,
		baseAppOptions...,
	).(*app.App)
	startHelicase(a, appOpts, logger)
	return a
}
