package app

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"cosmossdk.io/core/comet"
	storetypes "cosmossdk.io/store/types"
	"github.com/cometbft/cometbft/crypto/ed25519"
	cmttypes "github.com/cometbft/cometbft/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"

	"github.com/whoyoujoshin/aether/x/escrow"
	"github.com/whoyoujoshin/aether/x/pow"
	powtestutil "github.com/whoyoujoshin/aether/x/pow/testutil"
)

// The audit harness (December 2026 consensus audit): FuzzMoneySequences
// with CometBFT's own validator set beside the app. Every block's
// validator updates are applied to a real cmttypes.ValidatorSet, as
// CometBFT's state.updateState does; an update it refuses is the halt the
// audit found twice (evidence against a key that had left the set, and a
// rotation by the last validator). After each block the app's active
// validators, CometBFT's set and x/pow's record of the keys holding
// power (set_guard.go) must agree.
type audit struct {
	w      *moneyWorld
	mirror *cmttypes.ValidatorSet
	keys   [][]ed25519.PrivKey // every consensus key each person has held
}

func (w *moneyWorld) newAudit(t *testing.T, ctx sdk.Context) *audit {
	a := &audit{w: w}
	var vals []*cmttypes.Validator
	for i, p := range w.people {
		key := ed25519.GenPrivKeyFromSecret([]byte(fmt.Sprintf("seqfuzz consensus key %d", i)))
		a.keys = append(a.keys, []ed25519.PrivKey{key})
		if w.app.PowKeeper.IsActiveValidator(ctx, p) {
			vals = append(vals, cmttypes.NewValidator(key.PubKey(), pow.ValidatorVotingPower))
		}
	}
	a.mirror = cmttypes.NewValidatorSet(vals)
	return a
}

// votes is a last commit of the mirror's validators; two bits of flags
// for each person's validator (whichever of its keys holds the seat):
// 0 commit, 1 nil, 2 absent, 3 commit.
func (a *audit) votes(flags byte) powtestutil.FakeVoteInfos {
	var votes powtestutil.FakeVoteInfos
	for _, v := range a.mirror.Validators {
		person := 0
		for p, keys := range a.keys {
			for _, key := range keys {
				if bytes.Equal(key.PubKey().Address(), v.Address) {
					person = p
				}
			}
		}
		flag := comet.BlockIDFlagCommit
		switch (flags >> (2 * (person % 4))) & 3 {
		case 1:
			flag = comet.BlockIDFlagNil
		case 2:
			flag = comet.BlockIDFlagAbsent
		}
		votes = append(votes, powtestutil.FakeVoteInfo{Voter: powtestutil.FakeValidator{Addr: v.Address, Pow: v.VotingPower}, Flag: flag})
	}
	return votes
}

func (a *audit) endBlock(t *testing.T, ctx sdk.Context, trace []string) {
	t.Helper()
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("AUDIT after %s: %s", strings.Join(trace, "; "), fmt.Sprintf(format, args...))
	}
	res, err := a.w.app.EndBlocker(ctx)
	if err != nil {
		fail("EndBlocker: %v", err)
	}
	if len(res.ValidatorUpdates) > 0 {
		changes, err := cmttypes.PB2TM.ValidatorUpdates(res.ValidatorUpdates)
		if err != nil {
			fail("validator updates: %v", err)
		}
		if err := a.mirror.UpdateWithChangeSet(changes); err != nil {
			fail("CometBFT refuses block %d's validator updates (a halt): %v", ctx.BlockHeight(), err)
		}
	}
	k := a.w.app.PowKeeper
	// Nothing owed or held past the block that owed it.
	if owed := k.OwedTotal(ctx); !owed.IsZero() {
		fail("payouts still owed after EndBlock: %s", owed)
	}
	if n := k.FindTopUpsHeld(ctx); n != 0 {
		fail("%d find top-ups held after EndBlock", n)
	}
	// The app's active validators are CometBFT's, with its powers.
	active := k.IterateActiveValidators(ctx)
	seen := map[string]bool{}
	for _, addr := range active {
		pub, ok := k.GetValidatorPubkey(ctx, addr)
		if !ok {
			fail("active validator %s has no consensus key", addr)
		}
		_, v := a.mirror.GetByAddress(ed25519.PubKey(pub).Address())
		if v == nil {
			fail("active validator %s's key is not in CometBFT's set", addr)
		}
		want := int64(pow.ValidatorVotingPower)
		if p, ok := k.GetValidatorPower(ctx, addr); ok {
			want = p
		}
		if v.VotingPower != want {
			fail("validator %s: CometBFT power %d, the app's %d", addr, v.VotingPower, want)
		}
		seen[string(v.Address)] = true
	}
	// A key CometBFT holds that no active validator has is one whose
	// removal the guard withheld (it would have emptied the set), and
	// nothing else.
	held := map[string]bool{}
	for _, pub := range k.HeldRemovals(ctx) {
		held[string(ed25519.PubKey(pub).Address())] = true
	}
	for _, v := range a.mirror.Validators {
		if !seen[string(v.Address)] && !held[string(v.Address)] {
			fail("CometBFT's set holds key %X (power %d) that no active validator has and no removal is withheld for", v.Address, v.VotingPower)
		}
	}
	if len(held) > 0 && len(active) > 0 {
		fail("a removal is still withheld (%d) though %d validators are active", len(held), len(active))
	}
	// x/pow's record of the keys holding power is CometBFT's set.
	record := k.CometKeys(ctx)
	if len(record) != a.mirror.Size() {
		fail("x/pow records %d keys holding power, CometBFT's set has %d", len(record), a.mirror.Size())
	}
	for _, pub := range record {
		if _, v := a.mirror.GetByAddress(ed25519.PubKey(pub).Address()); v == nil {
			fail("x/pow records key %X as holding power; CometBFT's set doesn't have it", pub)
		}
	}
	if a.mirror.Size() == 0 {
		fail("CometBFT's set is empty")
	}
	a.checkBondIndex(t, ctx, fail)
}

// checkBondIndex: the bond index (x/escrow 0x06) lists exactly the open
// escrows shaped as bonds, once per arbiter named.
func (a *audit) checkBondIndex(t *testing.T, ctx sdk.Context, fail func(string, ...any)) {
	t.Helper()
	store := ctx.KVStore(a.w.app.keys[escrow.StoreKey])
	have := map[string]bool{}
	it := storetypes.KVStorePrefixIterator(store, escrow.KeyBondPrefix)
	for ; it.Valid(); it.Next() {
		have[string(it.Key())] = true
	}
	it.Close()
	want := map[string]bool{}
	board := jobBoardAddress()
	eit := storetypes.KVStorePrefixIterator(store, escrow.KeyEscrowPrefix)
	for ; eit.Valid(); eit.Next() {
		var e escrow.Escrow
		a.w.app.AppCodec().MustUnmarshal(eit.Value(), &e)
		if e.Arbiter != "" || e.OnExpiry != escrow.ON_EXPIRY_REFUND {
			continue
		}
		seller, arbiters, ok := escrow.ParseBondTerms(e.Terms)
		if !ok || seller != e.Payer || len(arbiters) == 0 {
			continue
		}
		if payee, err := sdk.AccAddressFromBech32(e.Payee); err != nil || !payee.Equals(board) {
			continue
		}
		payer := sdk.MustAccAddressFromBech32(e.Payer)
		for _, arb := range arbiters {
			ab, err := sdk.AccAddressFromBech32(arb)
			if err != nil {
				continue
			}
			key := append(append(append(bytes.Clone(escrow.KeyBondPrefix), address.MustLengthPrefix(payer)...), address.MustLengthPrefix(ab)...), sdk.Uint64ToBigEndian(e.Id)...)
			want[string(key)] = true
		}
	}
	eit.Close()
	for key := range want {
		if !have[key] {
			fail("an open bond is missing from the bond index: %X", key)
		}
	}
	for key := range have {
		if !want[key] {
			fail("the bond index lists %X, which is no open bond", key)
		}
	}
}
