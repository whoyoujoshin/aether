package app

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/core/comet"
	sdkmath "cosmossdk.io/math"
	"github.com/cometbft/cometbft/crypto/ed25519"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/escrow"
	"github.com/whoyoujoshin/aether/x/governance"
	"github.com/whoyoujoshin/aether/x/pow"
	powtestutil "github.com/whoyoujoshin/aether/x/pow/testutil"
	"github.com/whoyoujoshin/aether/x/treasury"
)

// FuzzMoneySequences runs a sequence of real operations, read from the
// fuzz input, on a fresh chain whose accounts hold money and are active
// validators: sends (to each other and to module accounts), escrows
// created, released and refunded, treasury-spend proposals, deposits and
// votes, block rewards, time moving on through the app's own EndBlocker
// (escrow expiry, proposal resolution, the fee sweep), and blocks whose
// last commit carries each validator's vote as commit, nil or absent,
// with seat work landing, over 8-block epochs: the signing proof, nil
// votes counting as signed, liveness and its removal cap, the reserve,
// and seat selection at each boundary. Sends to a 20-byte address must be
// refused (the recipient guard). After
// every step every invariant (invariants.go) must hold, and nothing may
// panic. FuzzAetherMsgHandlers feeds single messages to an empty chain;
// this reaches the states where money moves (docs/REVIEW.md).
//
//	go test ./app -run '^$' -fuzz '^FuzzMoneySequences$' -fuzztime 10m
func FuzzMoneySequences(f *testing.F) {
	w := newMoneyWorld(f)
	for _, seed := range moneySeeds() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, program []byte) {
		_ = w.run(t, program)
	})
}

// The seeds: each a story worth starting mutations from.
func moneySeeds() [][]byte {
	return [][]byte{
		// An escrow created, then left to expire and refund. (Escrow ids
		// start at 1; amount(b) is (b+1)*10^(b%13) base units.)
		{opCreateEscrow, 0, 1, 255, 10, 0, 3, 0, opAdvance, 200, opAdvance, 200},
		// An escrow released by its payer, then released and refunded again.
		{opCreateEscrow, 1, 2, 255, 20, 1, 9, 1, opRelease, 1, 1, opRelease, 1, 1, opRefund, 2, 1},
		// An escrow with an arbiter who refunds it.
		{opCreateEscrow, 2, 3, 1, 20, 1, 5, 0, opRefund, 1, 1, opRelease, 2, 1},
		// A treasury spend: rewards fund the treasury, a proposal gets its
		// deposit, all four validators vote yes, the voting period ends.
		{opReward, 0, 200, opReward, 1, 200, opAdvance, 1, opPropose, 0, 3, 1, 32,
			opVote, 0, 0, 1, opVote, 0, 1, 1, opVote, 0, 2, 1, opVote, 0, 3, 1, opAdvance, 100, opAdvance, 100},
		// A proposal vetoed, its deposit burned.
		{opPropose, 1, 2, 1, 32, opVote, 0, 0, 4, opVote, 0, 1, 4, opVote, 0, 2, 4, opAdvance, 100, opAdvance, 100},
		// A proposal left short of its deposit to expire. Its first
		// deposit is amount(6), 7 AETH: above the first-deposit floor
		// (a fifth of the 25 AETH minimum, GOV-1) and below the minimum.
		{opPropose, 2, 0, 1, 6, opAdvance, 255, opAdvance, 255, opAdvance, 255},
		// A first deposit under the floor is refused and stores nothing.
		{opPropose, 2, 0, 1, 1, opReward, 0, 50, opAdvance, 255},
		// Money sent straight to module accounts, then a block ends.
		{opSend, 0, 4, 9, opSend, 1, 5, 9, opSend, 2, 6, 9, opSend, 3, 7, 9, opAdvance, 1},
		// Rewards to validators (escrowed) and their release much later.
		{opReward, 0, 50, opReward, 3, 50, opAdvance, 255, opAdvance, 255, opAdvance, 255},
		// An escrow of two denoms, released by the arbiter.
		{opCreateEscrow, 0, 3, 2, 40, 2, 9, 1, opRelease, 2, 1},
		// Two proposals at once, each with deposits from several people.
		{opPropose, 0, 1, 2, 6, opPropose, 1, 2, 3, 6, opDeposit, 0, 2, 32, opDeposit, 1, 3, 32, opDeposit, 1, 0, 5, opAdvance, 255, opAdvance, 255},
		// Blocks across epoch boundaries: everyone signs (0x00), then
		// person 0's votes are nil (0x01) and person 3 is absent (0x80),
		// while seat work lands for persons 1 and 2.
		{opBlock, 0x00, 3, opBlock, 0x00, 5, opBlock, 0x00, 3, opBlock, 0x00, 5, opBlock, 0x81, 3, opBlock, 0x81, 5,
			opBlock, 0x81, 7, opBlock, 0x81, 3, opBlock, 0x81, 5, opBlock, 0x81, 3, opBlock, 0x81, 5},
		// A long outage of persons 2 and 3 (absent, 0xA0), past the liveness
		// window and the removal cap, then everyone back.
		{opBlock, 0xA0, 1, opBlock, 0xA0, 1, opBlock, 0xA0, 1, opBlock, 0xA0, 1, opBlock, 0xA0, 1, opBlock, 0xA0, 1,
			opBlock, 0xA0, 1, opBlock, 0xA0, 1, opBlock, 0xA0, 1, opBlock, 0x00, 3, opBlock, 0x00, 5, opBlock, 0x00, 7},
		// Sends to a 20-byte address (refused), then a reward and a block.
		{opSendShort, 0, 9, opSendShort, 1, 0, opReward, 2, 40, opBlock, 0x00, 1},
		// Bonds version B: seller 1 bonds naming arbiter 2 (escrow 1), buyer
		// 0 hires seller 1 with arbiter 2 (escrow 2), the arbiter refunds:
		// the buyer is paid from the bond.
		{opBond, 1, 1, 30, 200, 2, opHire, 0, 1, 2, 20, 0, 200, opRefund, 2, 2},
		// The same, but the bond names arbiter 3: nothing is taken. Then
		// the seller declines a second hire itself: nothing is taken.
		{opBond, 1, 1, 30, 200, 3, opHire, 0, 1, 2, 20, 0, 200, opRefund, 2, 2,
			opHire, 0, 1, 3, 20, 0, 200, opRefund, 1, 3},
		// Two bonds of seller 1 naming arbiter 3, a hire bigger than the
		// first: the oldest is taken whole, the next in part.
		{opBond, 1, 1, 30, 200, 3, opBond, 1, 1, 10, 200, 3, opHire, 2, 1, 3, 20, 0, 200, opRefund, 3, 3},
		// Near misses that look like bonds naming arbiter 2: one releasing
		// at its deadline (k = 10: one arbiter, bit 8), one with an
		// arbiter on the escrow (k = 16: one arbiter, bit 16). A hire
		// refunded by arbiter 2 takes nothing from either.
		{opBond, 1, 10, 30, 200, 2, opBond, 1, 16, 30, 200, 2, 3, opHire, 0, 1, 2, 20, 0, 200, opRefund, 2, 3},
		// The audit's three: evidence against a validator holding escrow;
		// a key change, boundaries, a change back, then evidence of the
		// first key; and evidence of a key whose miner has left the set.
		{opEvidence, 1, 0, opBlock, 0, 3, opBlock, 0, 5},
		{opRotate, 2, 0, opBlock, 0, 5, opBlock, 0, 5, opBlock, 0, 5, opBlock, 0, 5, opBlock, 0, 5, opRotate, 2, 3, opBlock, 0, 5, opEvidence, 2, 1},
		{opReward, 0, 200, opRotate, 0, 0, opReward, 0, 200, opBlock, 0x02, 1, opBlock, 0x02, 3, opBlock, 0x02, 1, opBlock, 0x02, 1, opBlock, 0x02, 1, opEvidence, 3, 0, opAdvance, 3},
		// Every validator double-signs: the last one's removal is withheld
		// (it would leave no validator), blocks go on, and it stays so
		// while nobody else can be seated.
		{opEvidence, 0, 0, opEvidence, 1, 0, opEvidence, 2, 0, opEvidence, 3, 0, opBlock, 0, 1, opBlock, 0, 3, opBlock, 0, 5, opBlock, 0, 7, opBlock, 0, 1},
		// Three change their keys, the fourth (now the last) is refused;
		// then stray removals of keys holding no power, which the guard drops.
		{opRotate, 0, 0, opRotate, 1, 0, opRotate, 2, 0, opRotate, 3, 0, opStray, 0, 0, opStray, 1, 1, opBlock, 0, 1, opBlock, 0, 3, opStray, 2, 5, opBlock, 0, 5},
	}
}

const (
	opSend byte = iota
	opCreateEscrow
	opRelease
	opRefund
	opPropose
	opDeposit
	opVote
	opAdvance
	opReward
	opBlock     // a block: each person's vote in its last commit, seat work
	opSendShort // a send to a 20-byte address: the recipient guard must refuse it
	opBond      // a seller's bond (or a near miss of one) to the job board's address
	opHire      // a hire: an escrow to a seller with "job:" terms (or other terms)
	opEvidence  // a block carrying double-sign evidence against one of a person's keys
	opRotate    // a person registers a new consensus key, or one it held before
	opStray     // a stray pending removal or revocation of a key holding no power (a bug upstream of the guard)
	opCount
)

const (
	seqChainID = gates.RehearsalPrefix + "seqfuzz"
	seqDenom2  = "ibc/0000000000000000000000000000000000000000000000000000000000000001"
	seqPeople  = 4
	// Short epochs, so a sequence crosses boundaries and seat selection,
	// the signing proof's verdicts and the removal cap's reset all run.
	seqEpochLength = 8
)

type moneyWorld struct {
	app    *App
	base   sdk.Context
	people []sdk.AccAddress
	// Module accounts a send may target: x/escrow, x/governance,
	// x/treasury, x/pow.
	modules []sdk.AccAddress
	// Each person's consensus address, for the votes in a block's last
	// commit.
	consAddrs [][]byte
	// A 20-byte account address: what a secp256k1 wallet makes.
	short sdk.AccAddress
}

func newMoneyWorld(tb testing.TB) *moneyWorld {
	tb.Helper()
	app := newChainApp(tb, dbm.NewMemDB(), seqChainID)
	genesisOn(tb, app, seqChainID)
	finalizeAndCommit(tb, app, 1)
	finalizeAndCommit(tb, app, 2)
	ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: seqChainID, Height: 3, Time: testGenesisTime.Add(3 * time.Minute)})

	w := &moneyWorld{app: app}
	for i := 0; i < seqPeople; i++ {
		addr := sdk.AccAddress(fmt.Sprintf("seqfuzz_person_%05d____________", i))
		w.people = append(w.people, addr)
		coins := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000_000_000), sdk.NewInt64Coin(seqDenom2, 1_000_000_000))
		if err := app.BankKeeper.MintCoins(ctx, pow.ModuleName, coins); err != nil {
			tb.Fatal(err)
		}
		if err := app.BankKeeper.SendCoinsFromModuleToAccount(ctx, pow.ModuleName, addr, coins); err != nil {
			tb.Fatal(err)
		}
		pk := ed25519.GenPrivKeyFromSecret([]byte(fmt.Sprintf("seqfuzz consensus key %d", i))).PubKey()
		app.PowKeeper.SetValidatorPubkey(ctx, addr, pk.Bytes())
		app.PowKeeper.SetConsensusToMiner(ctx, pk.Address(), addr)
		app.PowKeeper.SetActiveValidator(ctx, addr) // after its key: the set guard records the key it is active under
		w.consAddrs = append(w.consAddrs, pk.Address())
	}
	app.PowKeeper.SetEpochLength(ctx, seqEpochLength)
	w.short = sdk.AccAddress("seqfuzz_20_byte_addr")
	for _, m := range []string{escrow.ModuleName, governance.ModuleName, treasury.ModuleName, pow.ModuleName} {
		w.modules = append(w.modules, authtypes.NewModuleAddress(m))
	}
	if err := app.CheckInvariants(ctx); err != nil {
		tb.Fatalf("invariants broken before any step: %v", err)
	}
	w.base = ctx
	return w
}

// reader reads a program; past its end it reads zeros.
type reader struct {
	b []byte
	i int
}

func (r *reader) byte() byte {
	if r.i >= len(r.b) {
		r.i++
		return 0
	}
	r.i++
	return r.b[r.i-1]
}
func (r *reader) done() bool { return r.i >= len(r.b) }

func (w *moneyWorld) person(b byte) sdk.AccAddress { return w.people[int(b)%seqPeople] }

// target is a person or, for b >= seqPeople, a module account.
func (w *moneyWorld) target(b byte) sdk.AccAddress {
	n := int(b) % (seqPeople + len(w.modules))
	if n < seqPeople {
		return w.people[n]
	}
	return w.modules[n-seqPeople]
}

// amount spans 1 uaeth to beyond anyone's balance: b * 10^(b%13).
func amount(b byte) sdkmath.Int {
	return sdkmath.NewInt(int64(b) + 1).Mul(sdkmath.NewIntWithDecimal(1, int(b)%13))
}

func (w *moneyWorld) run(t *testing.T, program []byte) []string {
	trace, _ := w.runCtx(t, program)
	return trace
}

// runCtx runs a program and returns its trace and the state it left.
func (w *moneyWorld) runCtx(t *testing.T, program []byte) ([]string, sdk.Context) {
	ctx, _ := w.base.CacheContext()
	r := &reader{b: program}
	var trace []string
	au := w.newAudit(t, ctx)
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("panic after %s: %v", strings.Join(trace, "; "), p)
		}
	}()
	router := w.app.MsgServiceRouter()
	exec := func(msg sdk.Msg) string {
		h := router.Handler(msg)
		if h == nil {
			t.Fatalf("no handler for %T", msg)
		}
		cache, write := ctx.CacheContext()
		if _, err := h(cache, msg); err != nil {
			return "refused"
		}
		write()
		return "ok"
	}
	for steps := 0; !r.done() && steps < 64; steps++ {
		op := r.byte() % opCount
		var step string
		switch op {
		case opSend:
			from, to, amt := w.person(r.byte()), w.target(r.byte()), amount(r.byte())
			denom := "uaeth"
			if amt.Int64()%3 == 0 {
				denom = seqDenom2
			}
			step = "send " + exec(&banktypes.MsgSend{FromAddress: from.String(), ToAddress: to.String(), Amount: sdk.NewCoins(sdk.NewCoin(denom, amt))})
		case opCreateEscrow:
			payer, payee := w.person(r.byte()), w.person(r.byte())
			arb := r.byte()
			amt := amount(r.byte())
			coins := sdk.NewCoins(sdk.NewCoin("uaeth", amt))
			if k := r.byte(); k%3 == 2 {
				coins = coins.Add(sdk.NewCoin(seqDenom2, amount(k)))
			}
			minutes := int64(r.byte())
			onExpiry := escrow.ON_EXPIRY_REFUND
			if r.byte()%2 == 1 {
				onExpiry = escrow.ON_EXPIRY_RELEASE
			}
			msg := &escrow.MsgCreateEscrow{
				Payer: payer.String(), Payee: payee.String(), Amount: coins, OnExpiry: onExpiry,
				ExpiresAt: ctx.BlockTime().Add(escrow.MinDuration + time.Duration(minutes)*time.Minute).Unix(),
			}
			if arb < 255 {
				msg.Arbiter = w.person(arb).String()
			}
			step = "escrow " + exec(msg)
		case opRelease, opRefund:
			sender, id := w.person(r.byte()), uint64(r.byte()%8)
			if op == opRelease {
				step = "release " + exec(&escrow.MsgReleaseEscrow{Sender: sender.String(), Id: id})
			} else {
				hire, found := w.app.EscrowKeeper.GetEscrow(ctx, id)
				bondsBefore := w.boardEscrows(ctx)
				var payerBefore sdk.Coins
				if found {
					payerBefore = w.app.BankKeeper.GetAllBalances(ctx, sdk.MustAccAddressFromBech32(hire.Payer))
				}
				step = "refund " + exec(&escrow.MsgRefundEscrow{Sender: sender.String(), Id: id})
				if found && strings.HasSuffix(step, " ok") {
					if taken := w.checkBondTake(t, ctx, hire, sender.String(), bondsBefore, payerBefore, trace); !taken.IsZero() {
						step += " took " + taken.String()
					}
				}
			}
		case opPropose:
			proposer, recipient := w.person(r.byte()), w.target(r.byte())
			spend := amount(r.byte()).String()
			if r.i%2 == 0 {
				spend += seqDenom2 // a spend of the treasury's other denom
			}
			deposit := amount(r.byte()).String()
			step = "propose " + exec(&governance.MsgSubmitProposal{Proposer: proposer.String(), Recipient: recipient.String(), Amount: spend, Deposit: deposit})
		case opDeposit:
			id := uint64(r.byte()%4) + 1
			depositor, amt := w.person(r.byte()), amount(r.byte())
			step = "deposit " + exec(&governance.MsgDeposit{ProposalId: id, Depositor: depositor.String(), Amount: amt.String()})
		case opVote:
			id := uint64(r.byte()%4) + 1
			voter, option := w.person(r.byte()), governance.VoteOption(r.byte()%5)
			step = "vote " + exec(&governance.MsgVote{ProposalId: id, Voter: voter.String(), Option: option})
		case opAdvance:
			// Up to about three weeks at once, past the voting and deposit periods.
			hours := time.Duration(r.byte())*2 + 1
			ctx = ctx.WithBlockHeight(ctx.BlockHeight() + 1).WithBlockTime(ctx.BlockTime().Add(hours * time.Hour))
			au.endBlock(t, ctx, trace)
			step = "advance " + strconv.Itoa(int(hours)) + "h"
		case opReward:
			miner, amt := w.person(r.byte()), amount(r.byte())
			if err := w.app.PowKeeper.DistributeReward(ctx, miner, amt); err != nil {
				step = "reward refused"
			} else {
				step = "reward ok"
			}
		case opBlock:
			flags, work := r.byte(), r.byte()
			if work%2 == 1 {
				w.app.PowKeeper.AddSeatWork(ctx, w.app.PowKeeper.CurrentEpoch(ctx), w.person(work>>1), amount(work))
			}
			ctx = ctx.WithBlockHeight(ctx.BlockHeight() + 1).WithBlockTime(ctx.BlockTime().Add(6 * time.Second)).
				WithCometInfo(powtestutil.FakeBlockInfo{LastCommit: powtestutil.FakeCommitInfo{VoteList: au.votes(flags)}, Evidence: powtestutil.FakeEvidenceList{}})
			if _, err := w.app.BeginBlocker(ctx); err != nil {
				t.Fatalf("BeginBlocker after %s: %v", strings.Join(trace, "; "), err)
			}
			au.endBlock(t, ctx, trace)
			step = fmt.Sprintf("block %d votes %02x ok", ctx.BlockHeight(), flags)
		case opEvidence:
			// Against any key the person has held, whether or not its
			// miner is active or the last validator: none of it may halt.
			p, which := int(r.byte())%seqPeople, int(r.byte())
			key := au.keys[p][which%len(au.keys[p])]
			ev := powtestutil.FakeEvidence{MisbehaviorType: comet.MisbehaviorType(1),
				OffendingValidator: powtestutil.FakeValidator{Addr: key.PubKey().Address(), Pow: 1}, AtHeight: ctx.BlockHeight() - 1, AtTime: ctx.BlockTime(), VotingPowerTotal: 4}
			ctx = ctx.WithBlockHeight(ctx.BlockHeight() + 1).WithBlockTime(ctx.BlockTime().Add(6 * time.Second)).
				WithCometInfo(powtestutil.FakeBlockInfo{LastCommit: powtestutil.FakeCommitInfo{VoteList: au.votes(0)}, Evidence: powtestutil.FakeEvidenceList{ev}})
			if _, err := w.app.BeginBlocker(ctx); err != nil {
				t.Fatalf("BeginBlocker after %s: %v", strings.Join(trace, "; "), err)
			}
			au.endBlock(t, ctx, append(trace, fmt.Sprintf("evidence person %d key %d", p, which%len(au.keys[p]))))
			step = fmt.Sprintf("evidence person %d key %d block %d ok", p, which%len(au.keys[p]), ctx.BlockHeight())
		case opRotate:
			p, reuse := int(r.byte())%seqPeople, int(r.byte())
			var key ed25519.PrivKey
			fresh := reuse%4 != 3
			if fresh {
				key = ed25519.GenPrivKeyFromSecret([]byte(fmt.Sprintf("seqfuzz rotated key %d %d", p, len(au.keys[p]))))
			} else { // back to a key it held before
				key = au.keys[p][(reuse>>2)%len(au.keys[p])]
			}
			sig, _ := key.Sign([]byte(w.people[p].String()))
			res := exec(&pow.MsgRegisterValidatorPubkey{Miner: w.people[p].String(), ConsensusPubkey: key.PubKey().Bytes(), Signature: sig})
			if fresh && res == "ok" {
				au.keys[p] = append(au.keys[p], key)
			}
			step = fmt.Sprintf("rotate person %d ", p) + res
		case opStray:
			// What the guard is a backstop for: a removal queued for a
			// miner that isn't active, or a revocation of a key it once
			// held. Whether CometBFT holds the key or not, the block's
			// updates must be ones it accepts.
			p, which := int(r.byte())%seqPeople, int(r.byte())
			// (Not for an active validator, whose removal would be a real
			// one; nor over a revocation the chain itself has pending, which
			// is kept by miner and would be overwritten.)
			pending := false
			for _, e := range w.app.PowKeeper.IteratePendingKeyRevocations(ctx) {
				pending = pending || e.MinerAddr.Equals(w.people[p])
			}
			if pending || w.app.PowKeeper.IsActiveValidator(ctx, w.people[p]) {
				step = "stray skipped"
				break
			}
			if which%2 == 0 {
				w.app.PowKeeper.MarkPendingRemoval(ctx, w.people[p])
				step = fmt.Sprintf("stray removal person %d ok", p)
			} else {
				key := au.keys[p][(which>>1)%len(au.keys[p])]
				w.app.PowKeeper.MarkPendingKeyRevocation(ctx, w.people[p], key.PubKey().Bytes())
				step = fmt.Sprintf("stray revocation person %d ok", p)
			}
		case opBond:
			// A bond: payer the seller, payee the board, no arbiter,
			// refund at the deadline, terms naming 0 to 2 arbiters. k's
			// bits make near misses: 8 release at the deadline, 16 an
			// arbiter on the escrow, 32 the other denom.
			seller, k, amt, minutes := w.person(r.byte()), r.byte(), amount(r.byte()), int64(r.byte())
			var arbiters []string
			for i := 0; i < int(k%3); i++ {
				arbiters = append(arbiters, w.person(r.byte()).String())
			}
			denom := "uaeth"
			if k&32 != 0 {
				denom = seqDenom2
			}
			msg := &escrow.MsgCreateEscrow{
				Payer: seller.String(), Payee: jobBoardAddress().String(), Amount: sdk.NewCoins(sdk.NewCoin(denom, amt)),
				OnExpiry:  escrow.ON_EXPIRY_REFUND,
				ExpiresAt: ctx.BlockTime().Add(escrow.MinDuration + time.Duration(minutes)*time.Minute).Unix(),
				Terms:     escrow.BondTerms(seller.String(), arbiters...),
			}
			if k&8 != 0 {
				msg.OnExpiry = escrow.ON_EXPIRY_RELEASE
			}
			if k&16 != 0 {
				msg.Arbiter = w.person(r.byte()).String()
			}
			step = "bond " + exec(msg)
		case opHire:
			// A hire of seller with an arbiter; t's low bits pick other
			// terms (1: not a hire) or the other denom (2).
			buyer, seller, arb, amt, kind, minutes := w.person(r.byte()), w.person(r.byte()), w.person(r.byte()), amount(r.byte()), r.byte(), int64(r.byte())
			terms, denom := "job:"+strconv.Itoa(int(amt.Int64()%997)), "uaeth"
			if kind&1 != 0 {
				terms = "work:" + strconv.Itoa(int(kind))
			}
			if kind&2 != 0 {
				denom = seqDenom2
			}
			step = "hire " + exec(&escrow.MsgCreateEscrow{
				Payer: buyer.String(), Payee: seller.String(), Arbiter: arb.String(), Amount: sdk.NewCoins(sdk.NewCoin(denom, amt)),
				OnExpiry:  escrow.ON_EXPIRY_REFUND,
				ExpiresAt: ctx.BlockTime().Add(escrow.MinDuration + time.Duration(minutes)*time.Minute).Unix(),
				Terms:     terms,
			})
		case opSendShort:
			from, amt := w.person(r.byte()), amount(r.byte())
			step = "send to 20-byte " + exec(&banktypes.MsgSend{FromAddress: from.String(), ToAddress: w.short.String(), Amount: sdk.NewCoins(sdk.NewCoin("uaeth", amt))})
			if strings.HasSuffix(step, " ok") {
				t.Fatalf("a send to a 20-byte address went through after %s", strings.Join(trace, "; "))
			}
		}
		trace = append(trace, step)
		if err := w.app.CheckInvariants(ctx); err != nil {
			t.Fatalf("invariant broken after %s: %v", strings.Join(trace, "; "), err)
		}
	}
	return trace, ctx
}

// The seeds do what they say: money moves, proposals resolve and escrows
// settle, not just refusals (a fuzz corpus of refusals would test little).
func TestMoneySequences_SeedsReachRealStates(t *testing.T) {
	w := newMoneyWorld(t)
	for i, seed := range moneySeeds() {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			trace := w.run(t, seed)
			t.Log(strings.Join(trace, "; "))
			if !strings.Contains(strings.Join(trace, ";"), " ok") {
				t.Fatalf("seed %d did nothing but get refused: %v", i, trace)
			}
		})
	}

	// The treasury-spend story: the spend is paid out.
	ctx, _ := w.base.CacheContext()
	recipient := w.people[3]
	before := w.app.BankKeeper.GetBalance(ctx, recipient, "uaeth").Amount
	for _, a := range []sdkmath.Int{amount(200), amount(200)} {
		if err := w.app.PowKeeper.DistributeReward(ctx, w.people[0], a); err != nil {
			t.Fatal(err)
		}
	}
	ctx = ctx.WithBlockHeight(ctx.BlockHeight() + 1).WithBlockTime(ctx.BlockTime().Add(time.Hour))
	if _, err := w.app.EndBlocker(ctx); err != nil {
		t.Fatal(err)
	}
	ledger := w.app.TreasuryKeeper.GetTreasuryBalance(ctx)
	if !ledger.IsPositive() {
		t.Fatalf("rewards should fund the treasury, ledger %s", ledger)
	}
	h := w.app.MsgServiceRouter()
	spend := sdkmath.NewInt(1000)
	run := func(msg sdk.Msg) {
		t.Helper()
		if _, err := h.Handler(msg)(ctx, msg); err != nil {
			t.Fatalf("%T: %v", msg, err)
		}
	}
	run(&governance.MsgSubmitProposal{Proposer: w.people[0].String(), Recipient: recipient.String(), Amount: spend.String(), Deposit: "25000000"})
	for _, p := range w.people {
		run(&governance.MsgVote{ProposalId: 1, Voter: p.String(), Option: governance.VoteOption_VOTE_OPTION_YES})
	}
	ctx = ctx.WithBlockHeight(ctx.BlockHeight() + 1).WithBlockTime(ctx.BlockTime().Add(8 * 24 * time.Hour))
	if _, err := w.app.EndBlocker(ctx); err != nil {
		t.Fatal(err)
	}
	p, _ := w.app.GovernanceKeeper.GetProposal(ctx, 1)
	if p.Status != governance.ProposalStatus_PROPOSAL_STATUS_PASSED {
		t.Fatalf("proposal status %s", p.Status)
	}
	after := w.app.BankKeeper.GetBalance(ctx, recipient, "uaeth").Amount
	if !after.Sub(before).Equal(spend) {
		t.Fatalf("recipient got %s, want %s", after.Sub(before), spend)
	}
	if err := w.app.CheckInvariants(ctx); err != nil {
		t.Fatal(err)
	}
}

// The block operation reaches the signing paths: a nil vote counts as
// signed (fresh chains, nil_signed.go), an absent one doesn't, and every
// block is counted for the signing proof.
func TestMoneySequences_BlocksCountVotes(t *testing.T) {
	w := newMoneyWorld(t)
	// Three blocks (heights 4-6, before the boundary at 7 clears the
	// epoch's counts): person 0 votes nil, person 3 is absent (0x81: two
	// bits a person, 0 commit, 1 nil, 2 absent, 3 commit).
	_, ctx := w.runCtx(t, []byte{opBlock, 0x81, 0, opBlock, 0x81, 0, opBlock, 0x81, 0})
	epoch := w.app.PowKeeper.CurrentEpoch(ctx)
	nilSigned, blocks := w.app.PowKeeper.ProofSignatures(ctx, epoch, w.people[0])
	absentSigned, _ := w.app.PowKeeper.ProofSignatures(ctx, epoch, w.people[3])
	commitSigned, _ := w.app.PowKeeper.ProofSignatures(ctx, epoch, w.people[1])
	if blocks < 3 || nilSigned != 3 || commitSigned != 3 { // blocks also counts the setup's
		t.Fatalf("nil votes: %d signed of %d blocks, commit votes %d: a nil should count as signed", nilSigned, blocks, commitSigned)
	}
	if absentSigned != 0 {
		t.Fatalf("absent votes counted as signed: %d", absentSigned)
	}
}

// boardEscrows is every open escrow paying the job board's address (every
// bond, and the near misses), by id.
func (w *moneyWorld) boardEscrows(ctx sdk.Context) map[uint64]escrow.Escrow {
	out := map[uint64]escrow.Escrow{}
	var after uint64
	for {
		page, next := w.app.EscrowKeeper.OpenEscrowsOf(ctx, jobBoardAddress(), after, 100)
		for _, e := range page {
			if e.Payee == jobBoardAddress().String() {
				out[e.Id] = e
			}
		}
		if next == 0 {
			return out
		}
		after = next
	}
}

// checkBondTake holds a refund of hire by sender to the bond rule
// (x/escrow/bonds.go): only the hire's arbiter refunding a "job:" hire
// takes anything; only from the seller's bonds (payer the seller, payee
// the board, no arbiter, refund at the deadline) that name that arbiter;
// never more than the hire's amount; and the buyer gets back exactly the
// hire plus what was taken. It returns what was taken.
func (w *moneyWorld) checkBondTake(t *testing.T, ctx sdk.Context, hire escrow.Escrow, sender string, before map[uint64]escrow.Escrow, payerBefore sdk.Coins, trace []string) sdk.Coins {
	t.Helper()
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("bond rule after %s: %s", strings.Join(trace, "; "), fmt.Sprintf(format, args...))
	}
	after := w.boardEscrows(ctx)
	var taken sdk.Coins
	for id, b := range before {
		if id == hire.Id {
			continue // the refunded escrow itself (a board escrow with an arbiter): settled, not taken
		}
		left := sdk.Coins{}
		if a, ok := after[id]; ok {
			left = a.Amount
		}
		lost, negative := b.Amount.SafeSub(left...)
		if negative {
			fail("board escrow %d grew from %s to %s", id, b.Amount, left)
		}
		if lost.IsZero() {
			continue
		}
		seller, arbiters, ok := escrow.ParseBondTerms(b.Terms)
		named := false
		for _, a := range arbiters {
			named = named || a == sender
		}
		if !ok || seller != hire.Payee || b.Payer != hire.Payee || b.Arbiter != "" || b.OnExpiry != escrow.ON_EXPIRY_REFUND || !named {
			fail("refund of escrow %d by %s took %s from escrow %d (payer %s, arbiter %q, on expiry %s, terms %q), which isn't the seller's bond naming that arbiter", hire.Id, sender, lost, id, b.Payer, b.Arbiter, b.OnExpiry, b.Terms)
		}
		taken = taken.Add(lost...)
	}
	isHire := strings.HasPrefix(hire.Terms, escrow.HireTermsPrefix)
	if !taken.IsZero() && (sender != hire.Arbiter || !isHire) {
		fail("refund of escrow %d (terms %q, arbiter %s) by %s took %s", hire.Id, hire.Terms, hire.Arbiter, sender, taken)
	}
	if !taken.IsAllLTE(hire.Amount) {
		fail("took %s on a hire of %s", taken, hire.Amount)
	}
	got, _ := w.app.BankKeeper.GetAllBalances(ctx, sdk.MustAccAddressFromBech32(hire.Payer)).SafeSub(payerBefore...)
	if want := hire.Amount.Add(taken...); !got.Equal(want) {
		fail("buyer got %s back, want the hire %s plus %s taken", got, hire.Amount, taken)
	}
	return taken
}
