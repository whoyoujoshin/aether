package agentauth

import (
	"context"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
)

// allowListGas is what x/bank's SendAuthorization charges per allow-list
// entry it looks at. Charging the same amount keeps a capped grant from
// being a cheaper way to scan a long list.
const allowListGas = uint64(10)

var _ authz.Authorization = &CappedSendAuthorization{}

// NewSendGrant builds the authorization behind a send grant.
//
// With per-payment and daily both empty it is a plain bank
// SendAuthorization, which is what every grant is today. Otherwise it is
// a CappedSendAuthorization. total may be empty only when at least one
// of the new caps is set. allow entries are bech32 account addresses.
func NewSendGrant(total, perPayment, daily sdk.Coins, allow []string) (authz.Authorization, error) {
	total = sdk.NewCoins(total...)
	perPayment = sdk.NewCoins(perPayment...)
	daily = sdk.NewCoins(daily...)
	if len(perPayment) == 0 && len(daily) == 0 {
		addrs := make([]sdk.AccAddress, len(allow))
		for i, a := range allow {
			addr, err := sdk.AccAddressFromBech32(a)
			if err != nil {
				return nil, sdkerrors.ErrInvalidAddress.Wrapf("allow list: %s", err)
			}
			addrs[i] = addr
		}
		auth := banktypes.NewSendAuthorization(total, addrs)
		if err := auth.ValidateBasic(); err != nil {
			return nil, err
		}
		return auth, nil
	}
	auth := &CappedSendAuthorization{
		SpendLimit:      total,
		AllowList:       append([]string(nil), allow...),
		PerPaymentLimit: perPayment,
		DailyLimit:      daily,
	}
	if err := auth.ValidateBasic(); err != nil {
		return nil, err
	}
	return auth, nil
}

// MsgTypeURL is the message this grant authorizes: bank MsgSend, the
// same key a SendAuthorization uses, so a pair of accounts still has
// one send grant.
func (a CappedSendAuthorization) MsgTypeURL() string {
	return sdk.MsgTypeURL(&banktypes.MsgSend{})
}

// ValidateBasic checks a grant a granter is submitting. spent_today and
// day are state Accept overwrites when the day changes; a granter who
// pre-fills them can only reduce what the grant will allow.
func (a CappedSendAuthorization) ValidateBasic() error {
	if err := validCoins("spend limit", a.SpendLimit); err != nil {
		return err
	}
	if err := validCoins("per-payment limit", a.PerPaymentLimit); err != nil {
		return err
	}
	if err := validCoins("daily limit", a.DailyLimit); err != nil {
		return err
	}
	if err := validCoins("spent today", a.SpentToday); err != nil {
		return err
	}
	if len(a.SpendLimit) == 0 && len(a.PerPaymentLimit) == 0 && len(a.DailyLimit) == 0 {
		return sdkerrors.ErrInvalidRequest.Wrap("a capped send grant needs a total, per-payment or daily limit")
	}
	if err := atMost("per-payment limit", a.PerPaymentLimit, "daily limit", a.DailyLimit); err != nil {
		return err
	}
	if err := atMost("per-payment limit", a.PerPaymentLimit, "total limit", a.SpendLimit); err != nil {
		return err
	}
	if err := atMost("daily limit", a.DailyLimit, "total limit", a.SpendLimit); err != nil {
		return err
	}
	return validAllowList(a.AllowList)
}

func validCoins(name string, coins sdk.Coins) error {
	if len(coins) == 0 {
		return nil
	}
	if err := coins.Validate(); err != nil {
		return sdkerrors.ErrInvalidCoins.Wrapf("%s: %s", name, err)
	}
	return nil
}

// atMost requires each denom that appears in both lists to be no larger
// in small than in large. A denom in only one list is not compared:
// a missing denom in a non-empty limit means that denom cannot be sent.
func atMost(smallName string, small sdk.Coins, largeName string, large sdk.Coins) error {
	if len(small) == 0 || len(large) == 0 {
		return nil
	}
	for _, c := range small {
		if !hasDenom(large, c.Denom) {
			continue
		}
		if c.Amount.GT(large.AmountOf(c.Denom)) {
			return sdkerrors.ErrInvalidRequest.Wrapf("%s for %s (%s) is above the %s (%s)",
				smallName, c.Denom, c.Amount, largeName, large.AmountOf(c.Denom))
		}
	}
	return nil
}

func validAllowList(list []string) error {
	seen := make(map[string]struct{}, len(list))
	for _, a := range list {
		if _, err := sdk.AccAddressFromBech32(a); err != nil {
			return sdkerrors.ErrInvalidAddress.Wrapf("allow list: %s", err)
		}
		if _, ok := seen[a]; ok {
			return sdkerrors.ErrInvalidRequest.Wrapf("duplicate allow list entry %s", a)
		}
		seen[a] = struct{}{}
	}
	return nil
}

func hasDenom(coins sdk.Coins, denom string) bool {
	for _, c := range coins {
		if c.Denom == denom {
			return true
		}
	}
	return false
}

// UTCDay is the UTC calendar day of t, unix seconds divided by 86400.
func UTCDay(t time.Time) uint64 {
	return uint64(t.Unix() / 86400)
}

// Accept implements authz.Authorization. Checks run allow-list, then
// denom, then per payment, then daily, then total. The first failure
// is returned and nothing is deducted. The updated counters are handed
// back for authz to store before the bank send runs; if that send fails,
// the whole transaction fails and the counters are discarded with it.
func (a CappedSendAuthorization) Accept(ctx context.Context, msg sdk.Msg) (authz.AcceptResponse, error) {
	send, ok := msg.(*banktypes.MsgSend)
	if !ok {
		return authz.AcceptResponse{}, sdkerrors.ErrInvalidType.Wrap("type mismatch")
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	if err := a.allow(sdkCtx, send.ToAddress); err != nil {
		return authz.AcceptResponse{}, err
	}

	today := UTCDay(sdkCtx.BlockTime())
	spent := a.spentOn(today)
	amount := sdk.Coins(send.Amount)
	for _, coin := range amount {
		if err := a.checkCoin(coin, spent, today); err != nil {
			return authz.AcceptResponse{}, err
		}
	}

	var left sdk.Coins
	if len(a.SpendLimit) > 0 {
		var negative bool
		left, negative = a.SpendLimit.SafeSub(amount...)
		if negative {
			return authz.AcceptResponse{}, sdkerrors.ErrInsufficientFunds.Wrap("requested amount is more than spend limit")
		}
	}

	updated := &CappedSendAuthorization{
		SpendLimit:      left,
		AllowList:       a.AllowList,
		PerPaymentLimit: a.PerPaymentLimit,
		DailyLimit:      a.DailyLimit,
	}
	if len(a.DailyLimit) > 0 {
		updated.SpentToday = spent.Add(amount...)
		updated.Day = today
	}
	emitAccepted(sdkCtx, send, updated)

	if len(a.SpendLimit) > 0 && left.IsZero() {
		return authz.AcceptResponse{Accept: true, Delete: true}, nil
	}
	return authz.AcceptResponse{Accept: true, Updated: updated}, nil
}

func (a CappedSendAuthorization) spentOn(today uint64) sdk.Coins {
	if len(a.DailyLimit) == 0 || a.Day != today {
		return nil
	}
	return a.SpentToday
}

func (a CappedSendAuthorization) allow(ctx sdk.Context, to string) error {
	if len(a.AllowList) == 0 {
		return nil
	}
	for _, addr := range a.AllowList {
		ctx.GasMeter().ConsumeGas(allowListGas, "send authorization")
		if addr == to {
			return nil
		}
	}
	return sdkerrors.ErrUnauthorized.Wrapf("cannot send to %s address", to)
}

func (a CappedSendAuthorization) checkCoin(coin sdk.Coin, spent sdk.Coins, today uint64) error {
	for _, limit := range []sdk.Coins{a.PerPaymentLimit, a.DailyLimit, a.SpendLimit} {
		if len(limit) > 0 && !hasDenom(limit, coin.Denom) {
			return ErrDenomNotAllowed.Wrapf("denom %s is not covered by this allowance", coin.Denom)
		}
	}
	if len(a.PerPaymentLimit) > 0 && coin.Amount.GT(a.PerPaymentLimit.AmountOf(coin.Denom)) {
		return ErrPerPaymentExceeded.Wrapf("per-payment limit exceeded: %s is more than %s%s", coin.Amount, a.PerPaymentLimit.AmountOf(coin.Denom), coin.Denom)
	}
	if len(a.DailyLimit) > 0 {
		used := spent.AmountOf(coin.Denom).Add(coin.Amount)
		if used.GT(a.DailyLimit.AmountOf(coin.Denom)) {
			reset := time.Unix(int64(today+1)*86400, 0).UTC().Format(time.RFC3339)
			return ErrDailyLimitExceeded.Wrapf("daily limit exceeded for %s: resets at %s", coin.Denom, reset)
		}
	}
	return nil
}

func emitAccepted(ctx sdk.Context, send *banktypes.MsgSend, updated *CappedSendAuthorization) {
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		"capped_send_accepted",
		sdk.NewAttribute("granter", send.FromAddress),
		sdk.NewAttribute("recipient", send.ToAddress),
		sdk.NewAttribute("amount", sdk.Coins(send.Amount).String()),
		sdk.NewAttribute("spent_today", updated.SpentToday.String()),
		sdk.NewAttribute("remaining_today", remainingCoins(updated.DailyLimit, updated.SpentToday).String()),
		sdk.NewAttribute("remaining_total", updated.SpendLimit.String()),
	))
}

// RemainingCoins is limit minus spent, per denom, omitting denoms that
// are used up. An empty limit stays empty (that cap is off).
func RemainingCoins(limit, spent sdk.Coins) sdk.Coins {
	return remainingCoins(limit, spent)
}

func remainingCoins(limit, spent sdk.Coins) sdk.Coins {
	if len(limit) == 0 {
		return nil
	}
	var out sdk.Coins
	for _, c := range limit {
		used := spent.AmountOf(c.Denom)
		if !used.IsNil() && used.GTE(c.Amount) {
			continue
		}
		left := c.Amount
		if !used.IsNil() {
			left = c.Amount.Sub(used)
		}
		out = append(out, sdk.NewCoin(c.Denom, left))
	}
	return sdk.NewCoins(out...)
}
