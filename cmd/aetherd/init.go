package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/server"
	genutilcli "github.com/cosmos/cosmos-sdk/x/genutil/client/cli"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/mainnet"
)

// newInitCmd is the SDK's init, plus aether-1's own setup: with
// --chain-id aether-1 a new node gets the published genesis (instead of
// a default one it could never sync with), the public seeds and the
// chain's commit timeout, so it can start and find the network as it is.
// Any other chain ID gets the SDK's init unchanged.
func newInitCmd() *cobra.Command {
	cmd := genutilcli.InitCmd(app.ModuleBasics, app.DefaultNodeHome)
	run := cmd.RunE
	cmd.RunE = func(c *cobra.Command, args []string) error {
		chainID, _ := c.Flags().GetString(flags.FlagChainID)
		if chainID != mainnet.ChainID {
			return run(c, args)
		}
		cfg := server.GetServerContextFromCmd(c).Config
		if strings.TrimSpace(cfg.P2P.Seeds) == "" {
			cfg.P2P.Seeds = strings.Join(mainnet.Seeds, ",")
		}
		timeout, err := time.ParseDuration(mainnet.TimeoutCommit)
		if err != nil {
			return err
		}
		cfg.Consensus.TimeoutCommit = timeout
		if err := run(c, args); err != nil {
			return err
		}
		if err := os.WriteFile(cfg.GenesisFile(), mainnet.Genesis, 0o644); err != nil {
			return fmt.Errorf("writing aether-1's genesis: %w", err)
		}
		sum := sha256.Sum256(mainnet.Genesis)
		fmt.Fprintf(c.ErrOrStderr(), "\naether-1: wrote the published genesis to %s (sha256 %s),\nseeds %s and timeout_commit %s; app.toml's minimum-gas-prices is %s.\n",
			cfg.GenesisFile(), hex.EncodeToString(sum[:]), cfg.P2P.Seeds, mainnet.TimeoutCommit, mainnet.MinGasPrices)
		return nil
	}
	return cmd
}
