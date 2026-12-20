package wallet

import (
	"context"
	"fmt"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"

	"github.com/whoyoujoshin/aether/x/pow"
)

// findTopUp is the top-up a find in a transaction pays address at the end
// of its block if no find on the other track lands in that block
// (x/pow/find_settle.go): the transaction's pow_find event names it as
// topup_if_alone. other is the other track's name ("native" or "aux").
// The top-up itself is paid in EndBlock, where a transaction search can't
// see it.
func findTopUp(address string, events []abci.Event) (topUp sdk.Coin, other string, ok bool) {
	for _, e := range events {
		if e.Type != pow.EventTypeFind {
			continue
		}
		attrs := map[string]string{}
		for _, a := range e.Attributes {
			attrs[a.Key] = a.Value
		}
		if attrs["recipient"] != address || attrs["topup_if_alone"] == "" {
			continue
		}
		coin, err := sdk.ParseCoinNormalized(attrs["topup_if_alone"])
		if err != nil || !coin.IsPositive() {
			continue
		}
		other = "aux"
		if attrs["track"] == "aux" {
			other = "native"
		}
		return coin, other, true
	}
	return sdk.Coin{}, "", false
}

// trackFoundAt reports whether a find on track was accepted at height.
func trackFoundAt(ctx context.Context, s txSearcher, track string, height int64) (bool, error) {
	resp, err := s.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{
		Query:   fmt.Sprintf("%s.track='%s' AND tx.height=%d", pow.EventTypeFind, track, height),
		OrderBy: txtypes.OrderBy_ORDER_BY_ASC, Page: 1, Limit: 10,
	})
	if err != nil {
		return false, err
	}
	for _, r := range resp.TxResponses {
		if r.Code == 0 {
			return true, nil
		}
	}
	return false, nil
}

// withFindTopUp adds a find's top-up to a received amount when the other
// track found nothing in its block, so the history shows what the find
// paid in all. When the node can't answer, the amount stays as the
// transaction shows it.
func withFindTopUp(ctx context.Context, s txSearcher, address string, height int64, amount string, events []abci.Event) string {
	topUp, other, ok := findTopUp(address, events)
	if !ok {
		return amount
	}
	found, err := trackFoundAt(ctx, s, other, height)
	if err != nil || found {
		return amount
	}
	coins, err := sdk.ParseCoinsNormalized(amount)
	if err != nil {
		return amount
	}
	return coins.Add(topUp).String()
}
