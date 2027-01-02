package main

import (
	"flag"
	"fmt"
	"net/http"

	"github.com/whoyoujoshin/aether/wallet"
)

// --network mainnet (wallet.Network): the chain this wallet uses, with
// its public node, explorer and USDC unless the flags give them. The
// desktop app passes it from its Settings; with neither --network nor
// --chain-id it is mainnet. A network with no public node needs --grpc
// and --rpc; mainnet holds real funds, so the keyring must be the
// encrypted one. The public testnet was retired on 2026-12-05.

// network is the network in use: "mainnet", or "" when the flags name a
// chain directly.
var network string

// mainnetExplorer is aether-1's public explorer (no wallet.Network field:
// only the wallet links to it), whose /api/mine/work the Mine tab reads.
const mainnetExplorer = "https://explorer.aethchain.org"

func applyNetwork(fs *flag.FlagSet, name string, usdc *wallet.USDCSetting) error {
	if name == "" {
		if n, ok := wallet.NetworkForChain(chainID); ok {
			network = n.Name
			if usdc != nil {
				*usdc = n.USDCWith(*usdc)
			}
		}
		return nil
	}
	n, err := wallet.NetworkByName(name)
	if err != nil {
		return fmt.Errorf("--network: %w", err)
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["chain-id"] && chainID != n.ChainID {
		return fmt.Errorf("--network %s is chain %s, but --chain-id is %s", n.Name, n.ChainID, chainID)
	}
	chainID, network = n.ChainID, n.Name
	for _, e := range []struct {
		flag, public string
		into         *string
	}{{"grpc", n.GRPC, &grpcEndpoint}, {"rpc", n.RPC, &rpcEndpoint}} {
		if set[e.flag] {
			continue
		}
		if e.public == "" {
			return fmt.Errorf("%s has no public node yet: give --grpc and --rpc for a node you trust", n.Name)
		}
		*e.into = e.public
	}
	if !set["opener"] {
		openerURL = n.Opener
	}
	if !set["osmosis-channel"] && n.Name == wallet.MainnetNetwork.Name {
		osmosisChannel = mainnetOsmosisChannel
	}
	if !set["explorer"] {
		explorerURL = ""
		if n.Name == wallet.MainnetNetwork.Name {
			explorerURL = mainnetExplorer
		}
	}
	if usdc != nil {
		*usdc = n.USDCWith(*usdc)
	}
	if n.Real && keyringBackend == "test" {
		return fmt.Errorf("%s holds real funds: the wallet's keys must be in the encrypted keyring (--keyring-backend file)", n.Name)
	}
	return nil
}

// GET /api/network -> the network this wallet is on, for the window: its
// name, chain, whether funds are real, its explorer and faucet ("" where
// there is none), whether an account opener runs, and the Osmosis path
// (null until there is one).
func handleNetwork(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"name": network, "chainId": chainID, "real": false, "explorer": explorerURL, "faucet": "", "opener": openerURL != "", "osmosis": osmosisInfo()}
	if n, ok := wallet.NetworkForChain(chainID); ok {
		out["real"], out["faucet"] = n.Real, n.Faucet
	}
	writeJSON(w, http.StatusOK, out)
}

// flagGiven reports whether the flag called name was set on fs.
func flagGiven(fs *flag.FlagSet, name string) bool {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == name })
	return given
}
