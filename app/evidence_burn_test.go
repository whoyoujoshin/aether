package app

import (
	"testing"
	"time"

	"cosmossdk.io/core/comet"
	sdkmath "cosmossdk.io/math"
	"github.com/cometbft/cometbft/crypto/ed25519"

	powtestutil "github.com/whoyoujoshin/aether/x/pow/testutil"
)

// Double-sign evidence against a validator holding escrow burns the escrow
// and bans the validator; x/pow's account has no Burner permission, and the
// SDK's BurnCoins panics without it, so BeginBlock must not call it there.
func TestEvidence_AgainstABondedValidatorDoesNotPanic(t *testing.T) {
	w := newMoneyWorld(t)
	ctx, _ := w.base.CacheContext()

	// Person 0 is an active validator; a reward puts AETH in its bond.
	if err := w.app.PowKeeper.DistributeReward(ctx, w.people[0], sdkmath.NewInt(5_000_000)); err != nil {
		t.Fatal(err)
	}
	escrowed := w.app.PowKeeper.GetEscrowBalance(ctx, w.people[0])
	if !escrowed.IsPositive() {
		t.Fatal("setup: person 0 should hold escrow")
	}
	supplyBefore := w.app.BankKeeper.GetSupply(ctx, "uaeth").Amount

	key := ed25519.GenPrivKeyFromSecret([]byte("seqfuzz consensus key 0"))
	ev := powtestutil.FakeEvidence{MisbehaviorType: comet.MisbehaviorType(1),
		OffendingValidator: powtestutil.FakeValidator{Addr: key.PubKey().Address(), Pow: 1},
		AtHeight:           ctx.BlockHeight() - 1, AtTime: ctx.BlockTime(), VotingPowerTotal: 4}
	ctx = ctx.WithBlockHeight(ctx.BlockHeight() + 1).WithBlockTime(ctx.BlockTime().Add(6 * time.Second)).
		WithCometInfo(powtestutil.FakeBlockInfo{LastCommit: powtestutil.FakeCommitInfo{VoteList: powtestutil.FakeVoteInfos{}}, Evidence: powtestutil.FakeEvidenceList{ev}})

	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("BeginBlock panicked on double-sign evidence (every node halts at this block): %v", p)
		}
	}()
	if _, err := w.app.BeginBlocker(ctx); err != nil {
		t.Fatalf("BeginBlocker: %v", err)
	}
	if !w.app.PowKeeper.IsBanned(ctx, w.people[0]) {
		t.Fatal("the double-signer should be banned")
	}
	if got := w.app.PowKeeper.GetEscrowBalance(ctx, w.people[0]); !got.IsZero() {
		t.Fatalf("the double-signer's escrow should be cleared, holds %s", got)
	}
	// The forfeited escrow is burned, not left anywhere.
	if burned := supplyBefore.Sub(w.app.BankKeeper.GetSupply(ctx, "uaeth").Amount); !burned.Equal(escrowed) {
		t.Fatalf("burned %s, the escrow was %s", burned, escrowed)
	}
}

// burnerModule in x/pow names governance's account; it must have Burner.
func TestEvidence_BurnerModuleHasBurner(t *testing.T) {
	w := newMoneyWorld(t)
	acc := w.app.AccountKeeper.GetModuleAccount(w.base, "governance")
	if acc == nil || !acc.HasPermission("burner") {
		t.Fatal("governance's module account must hold the Burner permission")
	}
}
