package pow

import (
	"cosmossdk.io/core/comet"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// Nil precommits count as signed (docs/UPGRADE-NIL-SIGNED.md).
//
// While one validator holds more than two-thirds of the power it commits
// each block on its own votes, within milliseconds, and every node moves
// to the next height at once. A node one height behind is then sent only
// the finished commit's precommits, never that validator's prevote
// (CometBFT v0.38 consensus/reactor.go, "Special catchup logic"), and a
// node that receives +2/3 precommits without having seen a polka signs a
// nil precommit before it commits (consensus/state.go addVote ->
// enterPrecommit). So any other validator's vote lands in the next
// block's LastCommit as nil, even on blocks it proposed itself: on
// aether-1 in December 2026 the second validator's votes were 92.6% nil,
// 7.1% commit and 0.4% absent.
//
// The signing proof (signing_proof.go) and the downtime check counted only
// commit votes, so a validator above two-thirds could never be joined: the
// newcomer's share was held and it was removed for downtime again and
// again. A nil precommit is a signed vote at that height: the node is
// online and voting. The signing proof exists to stop a validator that
// never signs (offline) from being pushed past a third, and an absent
// vote still counts as missed. A nil in a committed block's LastCommit
// cost nothing: that commit held more than two-thirds of commit votes
// without it. Once no single validator holds more than two-thirds, the
// others' prevotes are needed before anyone precommits, the race above
// can't happen, and an honest validator votes commit.

// NilSignedHeight is the aether-1 height nil precommits count as signed
// from (chosen 2026-12-08 at tip 50,818: the start of epoch 46, about
// 8:05 PM CST on Tue 2026-12-08 at 4.92 s blocks; abort line 65,640).
// Rehearsal chains (aether-rc-*) have it from block 1; the retired
// testnet and other devnets never do (gates.AfterLaunch).
const NilSignedHeight int64 = 66_240

var nilSignedHeight = NilSignedHeight

func nilCountsAsSigned(ctx sdk.Context) bool { return gates.AfterLaunch(ctx, nilSignedHeight) }

// NilCountsAsSignedAt is whether the chain counted a nil precommit in the
// LastCommit of the block at height as signed: for clients and watchers
// (wallet.CommitSigners, minerwatch) that report signing as the chain
// counts it.
func NilCountsAsSignedAt(chainID string, height int64) bool {
	return gates.AfterLaunchAt(chainID, height, NilSignedHeight)
}

// countsAsSigned is whether a LastCommit vote with flag counts as the
// validator having signed that block, for the signing proof and the
// downtime check.
func countsAsSigned(ctx sdk.Context, flag comet.BlockIDFlag) bool {
	if flag == comet.BlockIDFlagCommit {
		return true
	}
	return flag == comet.BlockIDFlagNil && nilCountsAsSigned(ctx)
}
