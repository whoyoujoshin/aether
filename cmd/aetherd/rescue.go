package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	dbm "github.com/cometbft/cometbft-db"
	sm "github.com/cometbft/cometbft/state"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/server"
	"github.com/spf13/cobra"
)

// newRescueCmd is halt recovery's node-side step (docs/HALT-RECOVERY.md):
// with the node stopped, rewrite CometBFT's stored validator set for the
// next block without validators that are offline, so the ones online
// hold all of it. Every node does the same, and restarts on a binary
// whose x/pow rescue (x/pow/rescue.go) drops the same validators from the
// app's active set at that block. Nothing in the chain's history changes:
// only which validators CometBFT expects from the next block on.
func newRescueCmd() *cobra.Command {
	var expect int64
	var yes, moveWAL, resetSign bool
	cmd := &cobra.Command{
		Use:   "rescue-drop-validators <consensus address hex>...",
		Short: "Halt recovery: remove offline validators from the next block's validator set (node stopped; docs/HALT-RECOVERY.md)",
		Long: `With the node stopped, rewrite CometBFT's stored validator set for the
next block without the given validators (their consensus addresses, as
"aetherd comet show-address" or the explorer shows them in hex).

Only for a chain that has stopped because validators over a third of the
power are offline, when the operators of the validators still online have
agreed on it, and only together with a binary carrying the matching x/pow
rescue (x/pow/rescue.go). Every node, validator or not, must do both, or it
disagrees from the next block on.

Without --yes it changes nothing and prints what it would do.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			drop := map[string]bool{}
			for _, a := range args {
				a = strings.ToUpper(strings.TrimSpace(a))
				if bz, err := hex.DecodeString(a); err != nil || len(bz) != 20 {
					return fmt.Errorf("%q is not a consensus address (40 hex digits)", a)
				}
				drop[a] = true
			}
			cfg := server.GetServerContextFromCmd(cmd).Config
			db, err := dbm.NewDB("state", dbm.BackendType(cfg.DBBackend), cfg.DBDir())
			if err != nil {
				return fmt.Errorf("opening the state database (is the node stopped?): %w", err)
			}
			defer db.Close()
			store := sm.NewStore(db, sm.StoreOptions{DiscardABCIResponses: false})
			state, err := store.Load()
			if err != nil {
				return err
			}
			if state.IsEmpty() {
				return fmt.Errorf("no state in %s", cfg.DBDir())
			}
			next := state.LastBlockHeight + 1
			if expect != state.LastBlockHeight {
				return fmt.Errorf("this node's last block is %d, not --expect-height %d: every node must be at the halt height", state.LastBlockHeight, expect)
			}
			fmt.Printf("chain %s, last block %d: changing the validator set for blocks %d and %d\n", state.ChainID, state.LastBlockHeight, next, next+1)

			vals, err := withoutValidators(state.Validators, drop)
			if err != nil {
				return fmt.Errorf("validators for %d: %w", next, err)
			}
			nextVals, err := withoutValidators(state.NextValidators, drop)
			if err != nil {
				return fmt.Errorf("validators for %d: %w", next+1, err)
			}
			printSet("before", state.Validators, drop)
			printSet("after", vals, nil)
			fmt.Printf("validators hash for %d: %X -> %X\n", next, state.Validators.Hash(), vals.Hash())
			if !yes {
				fmt.Println("dry run: nothing written (add --yes)")
				return nil
			}

			state.Validators = vals
			state.NextValidators = nextVals
			state.LastHeightValidatorsChanged = next
			// Bootstrap writes the state and the validator sets for the
			// last block (unchanged), the next and the one after.
			if err := store.Bootstrap(state); err != nil {
				return fmt.Errorf("writing the state: %w", err)
			}
			fmt.Printf("written: block %d expects the %d validators above\n", next, vals.Size())
			if resetSign {
				if err := rewindSignState(cfg.PrivValidatorStateFile(), state.LastBlockHeight); err != nil {
					return err
				}
			}
			if moveWAL {
				wal := cfg.Consensus.WalFile()
				if _, err := os.Stat(wal); err == nil {
					if err := os.Rename(wal, wal+".pre-rescue"); err != nil {
						return fmt.Errorf("moving the consensus WAL: %w", err)
					}
					fmt.Printf("moved the consensus WAL to %s.pre-rescue (its votes are for the old set)\n", wal)
				}
			}
			return nil
		},
	}
	cmd.Flags().Int64Var(&expect, "expect-height", 0, "the halt height: the node's last block must be this one (required)")
	cmd.Flags().BoolVar(&yes, "yes", false, "write the change (without it: a dry run)")
	cmd.Flags().BoolVar(&moveWAL, "move-wal", true, "move the consensus WAL aside: its votes for the next block are by the old set")
	cmd.Flags().BoolVar(&resetSign, "reset-sign-state", false, "on a validator: rewind its last-signed state (data/priv_validator_state.json) to the halt height, so it may vote at the next block again; the rescue binary forgives evidence there. A validator with a remote signer rewinds the signer's state file instead")
	_ = cmd.MarkFlagRequired("expect-height")
	return cmd
}

// withoutValidators is vs with the validators in drop removed, refusing a
// name that isn't in it and a result that would be empty.
func withoutValidators(vs *cmttypes.ValidatorSet, drop map[string]bool) (*cmttypes.ValidatorSet, error) {
	if vs == nil || vs.IsNilOrEmpty() {
		return nil, fmt.Errorf("no validator set")
	}
	var removals []*cmttypes.Validator
	for addr := range drop {
		bz, _ := hex.DecodeString(addr)
		_, v := vs.GetByAddress(bz)
		if v == nil {
			return nil, fmt.Errorf("%s is not in the set", addr)
		}
		removals = append(removals, cmttypes.NewValidator(v.PubKey, 0))
	}
	if len(removals) >= vs.Size() {
		return nil, fmt.Errorf("that would remove every validator")
	}
	out := vs.Copy()
	if err := out.UpdateWithChangeSet(removals); err != nil {
		return nil, err
	}
	// UpdateWithChangeSet keeps the stored proposer even when it was
	// removed ("proposer not in validator set" at the next start): pick
	// it again, from the priorities every node computes the same.
	out.Proposer = nil
	out.GetProposer()
	if err := out.ValidateBasic(); err != nil {
		return nil, fmt.Errorf("the new set doesn't check out: %w", err)
	}
	return out, nil
}

func printSet(label string, vs *cmttypes.ValidatorSet, mark map[string]bool) {
	total := vs.TotalVotingPower()
	rows := make([]*cmttypes.Validator, len(vs.Validators))
	copy(rows, vs.Validators)
	sort.Slice(rows, func(i, j int) bool { return rows[i].VotingPower > rows[j].VotingPower })
	fmt.Printf("%s (total %d):\n", label, total)
	for _, v := range rows {
		note := ""
		if mark[strings.ToUpper(hex.EncodeToString(v.Address))] {
			note = "  <- dropped"
		}
		fmt.Printf("  %X  %12d  %5.2f%%%s\n", v.Address, v.VotingPower, float64(v.VotingPower)*100/float64(total), note)
	}
}

// rewindSignState sets a validator's last-signed state to the start of
// the halt height, so it may sign at the next block again. It refuses a
// state past the next block (the node signed somewhere it shouldn't
// have), and keeps the old file as .pre-rescue.
func rewindSignState(path string, haltHeight int64) error {
	bz, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading the signer state %s: %w", path, err)
	}
	var st struct {
		Height string `json:"height"`
	}
	if err := json.Unmarshal(bz, &st); err != nil {
		return fmt.Errorf("reading the signer state %s: %w", path, err)
	}
	h, err := strconv.ParseInt(st.Height, 10, 64)
	if err != nil {
		return fmt.Errorf("signer state height %q: %w", st.Height, err)
	}
	if h > haltHeight+1 {
		return fmt.Errorf("the signer state is at %d, past the next block %d: not rewinding", h, haltHeight+1)
	}
	if err := os.WriteFile(path+".pre-rescue", bz, 0o600); err != nil {
		return err
	}
	out := fmt.Sprintf("{\n  \"height\": \"%d\",\n  \"round\": 0,\n  \"step\": 0\n}", haltHeight)
	if err := os.WriteFile(path, []byte(out), 0o600); err != nil {
		return err
	}
	fmt.Printf("rewound the signer state from %d to %d (old one kept as %s.pre-rescue)\n", h, haltHeight, path)
	return nil
}
