package main

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/whoyoujoshin/aether/opener"
	"github.com/whoyoujoshin/aether/wallet"
)

// newOpenAccountCmd asks the network's account opener to open an address:
// a new miner's account has to exist before its first find can be sent.
// The opener sends 0.001 AETH once, to an address the chain has never
// seen. This solves the opener's small /challenge proof of work first, as
// the desktop app and agentmcp do (opener.Ask).
func newOpenAccountCmd() *cobra.Command {
	var url string
	cmd := &cobra.Command{
		Use:   "open-account <address>",
		Short: "Open a new address through the account opener (0.001 AETH, once), so a miner can send its first find",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if url == "" {
				url = wallet.MainnetNetwork.Opener
			}
			if url == "" {
				return fmt.Errorf("no account opener for this network: pass --opener")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Minute)
			defer cancel()
			r, err := opener.Ask(ctx, &http.Client{Timeout: time.Minute}, url, args[0])
			if err != nil {
				return err
			}
			switch {
			case r.Code == "account_exists":
				fmt.Printf("%s already has an account: nothing to open.\n", args[0])
			case r.Success:
				fmt.Printf("Opened %s: 0.001 AETH sent (tx %s).\n", args[0], r.TxHash)
			default:
				fmt.Printf("Sent, not yet in a block (%s): tx %s. Check the balance in a minute.\n", r.Code, r.TxHash)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&url, "opener", "", "the opener's /request URL (default: aether-1's, https://open.aethchain.org/request)")
	return cmd
}
