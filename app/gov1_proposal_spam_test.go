package app

import (
	"strings"
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

	"github.com/whoyoujoshin/aether/x/governance"
)

// govEndBlockGas is what x/governance's EndBlock work costs in store gas
// (reads and iterator steps) on the state in ctx. EndBlock is not
// metered on a node; the meter here only counts the work.
func govEndBlockGas(w *moneyWorld, ctx sdk.Context) (gas uint64, took time.Duration) {
	metered := ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())
	cache, _ := metered.CacheContext()
	start := time.Now()
	w.app.GovernanceKeeper.ProcessProposalLifecycle(cache)
	return metered.GasMeter().GasConsumed(), time.Since(start)
}

// An account that is no validator and puts down no deposit submits
// proposals. Each stays in the store for good, and x/governance's
// EndBlock loads every proposal ever submitted, in every block, long
// after they have expired. The work a block does must not grow with
// proposals that are over.
func TestGOV1_DeadProposalsAreReadEveryBlock(t *testing.T) {
	w := newMoneyWorld(t)
	ctx, _ := w.base.CacheContext()
	router := w.app.MsgServiceRouter()
	run := func(c sdk.Context, msg sdk.Msg) (uint64, error) {
		m := c.WithGasMeter(storetypes.NewInfiniteGasMeter())
		_, err := router.Handler(msg)(m, msg)
		return m.GasMeter().GasConsumed(), err
	}

	outsider := sdk.AccAddress("gov1_outsider_no_validator______")
	if len(outsider) != 32 {
		t.Fatal("outsider address must be 32 bytes")
	}
	if w.app.PowKeeper.IsActiveValidator(ctx, outsider) {
		t.Fatal("outsider is a validator")
	}
	if _, err := run(ctx, &banktypes.MsgSend{FromAddress: w.people[0].String(), ToAddress: outsider.String(), Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000))}); err != nil {
		t.Fatal(err)
	}
	before := w.app.BankKeeper.GetBalance(ctx, outsider, "uaeth")

	baseGas, _ := govEndBlockGas(w, ctx)

	// The outsider's spam: no deposit at all. (A fix may refuse these;
	// what must hold either way is the bound at the end.)
	const n = 5000
	var submitGas uint64
	accepted := 0
	for i := 0; i < n; i++ {
		g, err := run(ctx, &governance.MsgSubmitProposal{Proposer: outsider.String(), Recipient: outsider.String(), Amount: "1", Deposit: "0"})
		if err != nil {
			continue
		}
		accepted++
		submitGas += g
	}
	// One more whose amount is 200 kB of leading zeros: still a valid integer.
	big := strings.Repeat("0", 200_000) + "1"
	if bigGas, err := run(ctx, &governance.MsgSubmitProposal{Proposer: outsider.String(), Recipient: outsider.String(), Amount: big, Deposit: "0"}); err == nil {
		accepted++
		t.Logf("the 200 kB proposal: %d handler gas (%.0f uaeth at 0.0001uaeth/gas)", bigGas, float64(bigGas)*0.0001)
	}
	if after := w.app.BankKeeper.GetBalance(ctx, outsider, "uaeth"); !after.Equal(before) {
		t.Fatalf("the outsider put money down: %s -> %s", before, after)
	}
	if accepted > 0 {
		t.Logf("%d zero-deposit proposals accepted from a non-validator: %d handler gas each (%.1f uaeth at 0.0001uaeth/gas)",
			accepted, submitGas/uint64(accepted), float64(submitGas/uint64(accepted))*0.0001)
	}
	// Proposals with real deposits too, so the bound is also checked on
	// ones that were genuinely open: 20 in voting (25 AETH), 20 short of
	// it (5 AETH).
	funded := 0
	for i := 0; i < 40; i++ {
		deposit := "25000000"
		if i%2 == 1 {
			deposit = "5000000"
		}
		if _, err := run(ctx, &governance.MsgSubmitProposal{Proposer: w.people[1].String(), Recipient: outsider.String(), Amount: "1", Deposit: deposit}); err != nil {
			t.Fatalf("a funded proposal was refused: %v", err)
		}
		funded++
	}

	// Fifteen days on, past the 14-day deposit period: every one expires.
	ctx = ctx.WithBlockHeight(ctx.BlockHeight() + 1).WithBlockTime(ctx.BlockTime().Add(15 * 24 * time.Hour))
	if _, err := w.app.EndBlocker(ctx); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, p := range w.app.GovernanceKeeper.IterateProposals(ctx) {
		total++
		if p.Status != governance.ProposalStatus_PROPOSAL_STATUS_EXPIRED && p.Status != governance.ProposalStatus_PROPOSAL_STATUS_FAILED_QUORUM {
			t.Fatalf("proposal %d is %s, want EXPIRED or FAILED_QUORUM", p.Id, p.Status)
		}
	}
	if total != accepted+funded {
		t.Fatalf("%d proposals stored, want %d", total, accepted+funded)
	}
	if err := w.app.CheckInvariants(ctx); err != nil {
		t.Fatal(err)
	}

	// Any later block: nothing is open, nothing can change.
	ctx = ctx.WithBlockHeight(ctx.BlockHeight() + 1).WithBlockTime(ctx.BlockTime().Add(6 * time.Second))
	gas, took := govEndBlockGas(w, ctx)
	t.Logf("x/governance EndBlock store gas: %d with no proposals, %d with %d finished ones (took %s)", baseGas, gas, total, took)
	if gas > baseGas+10_000 {
		t.Fatalf("x/governance's EndBlock still reads every finished proposal in every block: %d store gas against %d with none (%d proposals, none open)", gas, baseGas, total)
	}
}
