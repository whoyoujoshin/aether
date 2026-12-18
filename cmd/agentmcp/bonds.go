package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

// Bonds (docs/JOBS.md, "Bonds"): a seller locks AETH in an escrow to the
// job board's keyless address that only comes back at its deadline, so
// buyers can see what it has at stake.

// readBonds is every escrow created with bond terms, oldest first.
func readBonds(c chain) ([]wallet.EscrowCreated, error) {
	jc, ok := c.(jobChain)
	if !ok {
		return nil, newError(codeInternal, "this node connection can't search escrows")
	}
	return jc.escrowsWithTerms(jobs.BondTermsPrefix, 1, jobs.ScanLimit)
}

func bondsOf(c chain, escrows []wallet.EscrowCreated, seller string, now time.Time) (*jobs.BondRecord, error) {
	bonds, err := jobs.BondsOf(escrows, seller, now, func(id uint64) (bool, error) {
		st, err := hireEscrowState(c, id)
		return st.Status == jobs.EscrowOpen, err
	})
	if err != nil {
		return nil, err
	}
	return jobs.BondRecordOf(bonds), nil
}

// sellerBonds is the bond of each seller offering on or hired for j that
// has one.
func sellerBonds(c chain, j jobs.Job, now time.Time) (map[string]*jobs.BondRecord, error) {
	sellers := map[string]bool{}
	for _, o := range j.Offers {
		sellers[o.Seller] = true
	}
	if j.Hire != nil {
		sellers[j.Hire.Seller] = true
	}
	if len(sellers) == 0 {
		return nil, nil
	}
	escrows, err := readBonds(c)
	if err != nil {
		return nil, err
	}
	var out map[string]*jobs.BondRecord
	for s := range sellers {
		rec, err := bondsOf(c, escrows, s, now)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			if out == nil {
				out = map[string]*jobs.BondRecord{}
			}
			out[s] = rec
		}
	}
	return out, nil
}

type postBondInput struct {
	Amount         string `json:"amount" jsonschema:"how much AETH to lock, WITH its unit, e.g. \"25 AETH\""`
	LockFor        string `json:"lockFor,omitempty" jsonschema:"how long it stays locked, e.g. \"720h\" (30 days, the default); at least 168h, at most 8760h. It can't be taken back sooner"`
	IdempotencyKey string `json:"idempotencyKey" jsonschema:"unique per bond: retrying with the same key never locks money twice"`
	WaitSeconds    int    `json:"waitSeconds,omitempty" jsonschema:"how long to wait for its block (default 90, max 300)"`
}

type postBondOutput struct {
	escrowTxOutput
	Bond *jobs.BondRecord `json:"bond,omitempty" jsonschema:"all this account's open bonds after this one, as buyers see them in get_job"`
}

func toolPostBond(ctx context.Context, req *mcp.CallToolRequest, in postBondInput) (*mcp.CallToolResult, postBondOutput, error) {
	var out postBondOutput
	asset, _, err := parseAssetAmount(in.Amount)
	if err != nil {
		return nil, out, err
	}
	if asset.Denom != wallet.AETH.Denom {
		return nil, out, newError(codeInvalidArgument, "a bond is in AETH: buyers read it as what the seller has at stake on Aether")
	}
	lock := strings.TrimSpace(in.LockFor)
	if lock == "" {
		lock = "720h"
	}
	d, err := time.ParseDuration(lock)
	if err != nil || d < jobs.BondMinDuration || d > jobs.BondMaxDuration {
		return nil, out, newError(codeInvalidArgument, fmt.Sprintf("lockFor is a duration from %s to %s, e.g. \"720h\"; got %q", jobs.BondMinDuration, jobs.BondMaxDuration, in.LockFor))
	}
	self, err := me()
	if err != nil {
		return nil, out, err
	}
	_, tx, err := toolCreateEscrow(ctx, req, createEscrowInput{
		Payee: jobs.Address(), Amount: in.Amount, ExpiresIn: lock, OnExpiry: "refund",
		Terms: jobs.BondTerms(self), IdempotencyKey: "bond/" + in.IdempotencyKey, WaitSeconds: in.WaitSeconds,
	})
	out.escrowTxOutput = tx
	if err != nil {
		return nil, out, err
	}
	if tx.Status == statusConfirmed {
		if c, err := dialChain(); err == nil {
			if escrows, err := readBonds(c); err == nil {
				out.Bond, _ = bondsOf(c, escrows, self, time.Now())
			}
			c.close()
		}
		out.Message = fmt.Sprintf("bonded: %s locked until %s, shown beside your seller record in get_job. It comes back to you then, and nobody can take it sooner; releasing it early would destroy it", in.Amount, time.Now().Add(d).UTC().Format(time.RFC3339))
	}
	return nil, out, nil
}
