package escrow

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

func FuzzParseBondTerms(f *testing.F) {
	f.Add("bond:aether1seller")
	f.Add("bond:aether1seller:aether1arb")
	f.Add("bond:aether1seller:aether1a,aether1b")
	f.Add("bond:")
	f.Add("job:0123456789abcdef")
	f.Add("")
	f.Fuzz(func(t *testing.T, terms string) {
		seller, arbiters, ok := ParseBondTerms(terms)
		if !ok {
			return
		}
		if seller == "" {
			t.Fatal("ok with empty seller")
		}
		if BondTerms(seller, arbiters...) != terms && !(len(arbiters) == 0 && BondTerms(seller) == terms) {
			// BondTerms is canonical; ParseBondTerms may accept the same
			// string BondTerms would write. A mismatch is only a failure
			// if rebuilding changes meaning.
			s2, a2, ok2 := ParseBondTerms(BondTerms(seller, arbiters...))
			if !ok2 || s2 != seller || len(a2) != len(arbiters) {
				t.Fatalf("round trip lost %q -> %q", terms, BondTerms(seller, arbiters...))
			}
		}
		if len(arbiters) > MaxBondArbiters {
			t.Fatalf("accepted %d arbiters", len(arbiters))
		}
	})
}

func FuzzEscrowValidate(f *testing.F) {
	f.Add(payer, payee, arbiter, int64(5_000_000), start.Add(time.Hour).Unix(), "invoice")
	f.Add("", "", "", int64(0), int64(0), "")
	f.Fuzz(func(t *testing.T, p, e, a string, amount, expires int64, terms string) {
		esc := Escrow{
			Payer: p, Payee: e, Arbiter: a, Terms: terms, ExpiresAt: expires,
			OnExpiry: ON_EXPIRY_REFUND,
		}
		if amount > 0 {
			esc.Amount = sdk.NewCoins(sdk.NewCoin("uaeth", math.NewInt(amount)))
		}
		_ = esc.validate()
	})
}

// FuzzEscrowSequences runs a program of creates, releases, refunds and
// expiries against the escrow keeper and checks the module invariants
// after every step. A panic or a broken invariant fails.
func FuzzEscrowSequences(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5})
	f.Add([]byte{1, 1, 1, 2, 0, 3, 3, 3})
	f.Fuzz(func(t *testing.T, program []byte) {
		if len(program) > 64 {
			program = program[:64]
		}
		fx := setupFuzz(t)
		fx.k = fx.k.WithBondRule(board, func(sdk.Context) bool { return true })
		fx.srv = NewMsgServerImpl(fx.k)
		ids := []uint64{}
		now := start
		for _, op := range program {
			now = now.Add(time.Minute)
			ctx := fx.ctx.WithBlockTime(now).WithEventManager(sdk.NewEventManager())
			switch op % 6 {
			case 0:
				res, err := fx.srv.CreateEscrow(ctx, fx.msg(func(m *MsgCreateEscrow) {
					m.ExpiresAt = now.Add(time.Hour).Unix()
					m.Amount = aeth(1_000 + int64(op)*10)
				}))
				if err == nil {
					ids = append(ids, res.Id)
				}
			case 1:
				if len(ids) == 0 {
					continue
				}
				id := ids[int(op)%len(ids)]
				_, _ = fx.srv.ReleaseEscrow(ctx, &MsgReleaseEscrow{Sender: payer, Id: id})
			case 2:
				if len(ids) == 0 {
					continue
				}
				id := ids[int(op)%len(ids)]
				_, _ = fx.srv.RefundEscrow(ctx, &MsgRefundEscrow{Sender: payee, Id: id})
			case 3:
				fx.k.ProcessExpired(ctx.WithBlockTime(now.Add(2 * time.Hour)))
			case 4:
				// seller bond + hire, then arbiter refund
				_, _ = fx.srv.CreateEscrow(ctx, &MsgCreateEscrow{
					Payer: payee, Payee: board.String(), Amount: aeth(5_000),
					ExpiresAt: now.Add(24 * time.Hour).Unix(), OnExpiry: ON_EXPIRY_REFUND,
					Terms: BondTerms(payee, arbiter),
				})
				res, err := fx.srv.CreateEscrow(ctx, fx.msg(func(m *MsgCreateEscrow) {
					m.ExpiresAt = now.Add(time.Hour).Unix()
					m.Terms = "job:0123456789abcdef"
					m.Amount = aeth(1_000)
				}))
				if err == nil {
					_, _ = fx.srv.RefundEscrow(ctx, &MsgRefundEscrow{Sender: arbiter, Id: res.Id})
				}
			case 5:
				if len(ids) == 0 {
					continue
				}
				id := ids[int(op)%len(ids)]
				_, _ = fx.srv.ReleaseEscrow(ctx, &MsgReleaseEscrow{Sender: other, Id: id})
			}
			if msg := fx.k.CheckInvariants(fx.ctx.WithBlockTime(now), fx.bank); msg != "" {
				t.Fatalf("invariant: %s (program %x)", msg, program)
			}
		}
	})
}

func setupFuzz(t *testing.T) *fixture {
	t.Helper()
	f := setup(t)
	f.bank.balances[payee] = aeth(1_000_000_000)
	return f
}
