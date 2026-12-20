package jobs

import (
	"fmt"

	"cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/wallet"
)

// An arbiter's refund of a hire also pays the buyer from the seller's
// bonds that name that arbiter (x/escrow/bonds.go, from the chain's bond
// rule). The chain can't see whether the seller ever agreed to the hire:
// anyone can open an escrow to a seller with job: terms, for any amount,
// naming an arbiter the seller's bond trusts. So before an arbiter
// refunds such a hire, its tools check the board with CheckHire, and
// refuse (BondTakeUnchecked) until the arbiter confirms.

// BondTakeUnchecked is the error code a refund tool answers when the board
// doesn't show the seller agreed to the hire it would take a bond for.
const BondTakeUnchecked = "BOND_TAKE_UNCHECKED"

// The problems CheckHire reports.
const (
	HireNoJob        = "no_job"         // the board has no job with that id
	HireNotTheHire   = "not_the_hire"   // the escrow isn't the job's hire
	HireNoOffer      = "no_offer"       // the seller never offered on the job
	HireOfferNotAeth = "offer_not_aeth" // the offer's price isn't in AETH, so the hire can't be held to it
	HireAboveOffer   = "above_offer"    // the hire is more than the seller's offer
)

// HireProblem is one thing the board doesn't show about a hire.
type HireProblem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// CheckHire is what the board doesn't show about escrow escrowID as job
// jobID's hire of seller for hireUaeth: none means the seller offered on
// that job, it is the job's hire, and the hire is no more than the
// seller's offer in AETH.
func CheckHire(board []Job, jobID string, escrowID uint64, seller string, hireUaeth math.Int) []HireProblem {
	var job *Job
	for i := range board {
		if board[i].ID == jobID {
			job = &board[i]
			break
		}
	}
	if job == nil {
		return []HireProblem{{HireNoJob, fmt.Sprintf("the job board has no job %q", jobID)}}
	}
	if job.Hire == nil || job.Hire.EscrowID != escrowID {
		return []HireProblem{{HireNotTheHire, fmt.Sprintf("escrow %d isn't job %s's hire on the board (the hire is the poster's first escrow with the job's terms)", escrowID, jobID)}}
	}
	offer := job.OfferOf(seller)
	if offer == nil {
		return []HireProblem{{HireNoOffer, fmt.Sprintf("the seller never offered on job %s before it was hired", jobID)}}
	}
	price, err := wallet.ParseAmount(offer.Price)
	if err != nil {
		return []HireProblem{{HireOfferNotAeth, fmt.Sprintf("the seller's offer (%s) isn't in AETH, so the hire can't be checked against it", offer.Price)}}
	}
	if hireUaeth.GT(price) {
		return []HireProblem{{HireAboveOffer, fmt.Sprintf("the hire (%s AETH) is more than the seller's offer (%s)", wallet.FormatAeth(hireUaeth), offer.Price)}}
	}
	return nil
}
