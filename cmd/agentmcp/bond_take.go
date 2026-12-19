package main

import (
	"fmt"
	"strings"
	"time"

	"cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// An arbiter's refund of a hire also pays the buyer from the seller's
// bonds that name that arbiter (x/escrow/bonds.go, from BondTakeHeight).
// The chain can't see whether the seller ever agreed to the hire: anyone
// can open an escrow to a seller with job: terms, for any amount, naming
// an arbiter the seller's bond trusts. A seller that never saw such a
// hire delivers nothing, and an honest arbiter asked to refund it would
// pay the "buyer" from the bond. So before an arbiter refunds a hire whose
// seller has bonds naming it, refund_escrow checks the job board: the
// escrow is that job's hire, the seller offered on the job before it, and
// the hire is no more than the seller's offer. Anything else is refused
// with codeBondTakeUnchecked until the arbiter passes confirmBondTake.

const codeBondTakeUnchecked = "BOND_TAKE_UNCHECKED"

// bondTakeGas is the gas each bond an arbiter's refund takes from adds
// (about 28,500 measured with 20-byte addresses; Aether's are 32): a
// seller can name the arbiter in many small bonds, which the refund then
// works through one by one.
const bondTakeGas = 40_000

// bondTakeCheck is what an arbiter's refund of e would take from the
// seller's bonds (zero: nothing to check), how many bonds name the
// arbiter (the refund's gas grows with them) and what the board doesn't
// show about the hire.
func bondTakeCheck(c chain, e *escrow.Escrow, arbiter string) (upTo math.Int, takes int, problems []string, err error) {
	upTo = math.ZeroInt()
	jobID, isHire := strings.CutPrefix(e.Terms, escrow.HireTermsPrefix)
	hire := e.Amount.AmountOf(baseDenom)
	if !isHire || e.Arbiter != arbiter || !hire.IsPositive() {
		return upTo, 0, nil, nil
	}
	if tip, err := c.latestHeight(); err == nil && !gates.AfterLaunchAt(chainID, tip+1, app.BondTakeHeight) {
		return upTo, 0, nil, nil // the rule isn't on yet: the refund takes nothing
	}
	bonds, err := readBonds(c)
	if err != nil {
		return upTo, 0, nil, err
	}
	rec, err := bondsOf(c, bonds, e.Payee, time.Now())
	if err != nil || rec == nil {
		return upTo, 0, nil, err
	}
	held := math.ZeroInt()
	for _, b := range rec.Bonds {
		for _, a := range b.Arbiters {
			if a == arbiter {
				n, _ := math.NewIntFromString(b.Uaeth)
				held = held.Add(n)
				takes++
				break
			}
		}
	}
	if !held.IsPositive() {
		return upTo, takes, nil, nil
	}
	upTo = math.MinInt(hire, held)

	board, err := readBoard(c)
	if err != nil {
		return upTo, takes, nil, err
	}
	var job *jobs.Job
	for i := range board {
		if board[i].ID == jobID {
			job = &board[i]
			break
		}
	}
	switch {
	case job == nil:
		problems = append(problems, fmt.Sprintf("the job board has no job %q", jobID))
	case job.Hire == nil || job.Hire.EscrowID != e.Id:
		problems = append(problems, fmt.Sprintf("escrow %d isn't job %s's hire on the board (the hire is the poster's first escrow with the job's terms)", e.Id, jobID))
	default:
		offer := job.OfferOf(e.Payee)
		if offer == nil {
			problems = append(problems, fmt.Sprintf("the seller never offered on job %s before it was hired", jobID))
		} else if price, err := wallet.ParseAmount(offer.Price); err == nil && hire.GT(price) {
			problems = append(problems, fmt.Sprintf("the hire (%s AETH) is more than the seller's offer (%s)", wallet.FormatAeth(hire), offer.Price))
		}
	}
	return upTo, takes, problems, nil
}
