package wallet

import (
	"context"
	"fmt"
	"strconv"

	txtypes "github.com/cosmos/cosmos-sdk/types/tx"

	"github.com/whoyoujoshin/aether/x/escrow"
)

// BondTake is one escrow_bond_taken event: an arbiter's refund of a hire
// took Amount from the seller's bond BondID and paid it to the buyer
// (x/escrow/bonds.go, from app.BondTakeHeight).
type BondTake struct {
	BondID  uint64 `json:"bondId"`
	HireID  uint64 `json:"hireId"`
	Seller  string `json:"seller"`
	Buyer   string `json:"buyer"`
	Arbiter string `json:"arbiter"`
	Amount  string `json:"amount"` // coins, e.g. "2000000uaeth"
	TxHash  string `json:"txHash"`
	Height  int64  `json:"height"`
}

// BondTakes returns every bond take at or above sinceHeight, oldest
// first, reading all result pages; ErrTooMuchHistory (with what it has)
// past maxResults. Repeat calls ask the node only for what's new
// (scancache.go).
func (c *Client) BondTakes(ctx context.Context, sinceHeight int64, maxResults int) ([]BondTake, error) {
	s := txtypes.NewServiceClient(c.conn)
	return bondTakeScans.scan(c.conn.Target()+"|bondtakes", sinceHeight, maxResults,
		func(t BondTake) int64 { return t.Height },
		func(from int64, max int) ([]BondTake, error) {
			return bondTakes(ctx, s, from, max)
		})
}

func bondTakes(ctx context.Context, s txSearcher, sinceHeight int64, maxResults int) ([]BondTake, error) {
	if sinceHeight < 1 {
		sinceHeight = 1
	}
	// Every take names its seller, an Aether address.
	query := fmt.Sprintf("%s.%s CONTAINS 'aether1' AND tx.height>=%d", escrow.EventTypeBondTaken, escrow.AttributeSeller, sinceHeight)
	var out []BondTake
	for page := uint64(1); ; page++ {
		resp, err := s.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{
			Query: query, OrderBy: txtypes.OrderBy_ORDER_BY_ASC, Page: page, Limit: txSearchPageSize,
		})
		if err != nil {
			return out, fmt.Errorf("failed to search bond takes: %w", err)
		}
		for _, r := range resp.TxResponses {
			if r.Code != 0 {
				continue
			}
			for _, ev := range r.Events {
				if ev.Type != escrow.EventTypeBondTaken {
					continue
				}
				attrs := map[string]string{}
				for _, a := range ev.Attributes {
					attrs[a.Key] = a.Value
				}
				bond, err1 := strconv.ParseUint(attrs[escrow.AttributeID], 10, 64)
				hire, err2 := strconv.ParseUint(attrs[escrow.AttributeHireID], 10, 64)
				if err1 != nil || err2 != nil {
					continue
				}
				out = append(out, BondTake{
					BondID: bond, HireID: hire, Seller: attrs[escrow.AttributeSeller], Buyer: attrs[escrow.AttributeBuyer],
					Arbiter: attrs[escrow.AttributeArbiter], Amount: attrs[escrow.AttributeAmount], TxHash: r.TxHash, Height: r.Height,
				})
			}
		}
		if len(out) >= maxResults {
			return out, ErrTooMuchHistory
		}
		if len(resp.TxResponses) < txSearchPageSize || page*txSearchPageSize >= resp.Total {
			return out, nil
		}
	}
}
