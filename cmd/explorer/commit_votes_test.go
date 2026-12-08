package main

import (
	"testing"

	cmttypes "github.com/cometbft/cometbft/types"

	"github.com/whoyoujoshin/aether/x/pow"
)

func TestCommitVotes_NilCountsFromTheChainsHeight(t *testing.T) {
	commit := cmttypes.Address{0x01}
	nilv := cmttypes.Address{0x02}
	absent := cmttypes.Address{0x03}
	sigs := []cmttypes.CommitSig{
		{BlockIDFlag: cmttypes.BlockIDFlagCommit, ValidatorAddress: commit},
		{BlockIDFlag: cmttypes.BlockIDFlagNil, ValidatorAddress: nilv},
		{BlockIDFlag: cmttypes.BlockIDFlagAbsent, ValidatorAddress: absent},
	}
	H := pow.NilSignedHeight
	for _, tc := range []struct {
		name     string
		chain    string
		h        int64
		nilCount bool
	}{
		// Block h's commit is block h+1's LastCommit.
		{"aether-1, commit read before H", "aether-1", H - 2, false},
		{"aether-1, commit read at H", "aether-1", H - 1, true},
		{"aether-1, after H", "aether-1", H + 100, true},
		{"rehearsal chain", "aether-rc-1", 5, true},
		{"retired testnet", "aether-testnet-1", H + 100, false},
	} {
		signed, voted := commitVotes(tc.chain, tc.h, sigs)
		if !signed[commit.String()] {
			t.Errorf("%s: a commit vote must count", tc.name)
		}
		if signed[nilv.String()] != tc.nilCount {
			t.Errorf("%s: nil counted %v, want %v", tc.name, signed[nilv.String()], tc.nilCount)
		}
		if !voted[nilv.String()] || voted[commit.String()] {
			t.Errorf("%s: nil votes marked wrong: %v", tc.name, voted)
		}
		if signed[absent.String()] || voted[absent.String()] {
			t.Errorf("%s: an absent vote must never count", tc.name)
		}
	}
}
