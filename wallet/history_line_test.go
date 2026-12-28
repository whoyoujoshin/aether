package wallet

import (
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
)

func xferEvent(from, to, amount string) abci.Event {
	return abci.Event{Type: "transfer", Attributes: []abci.EventAttribute{
		{Key: "recipient", Value: to}, {Key: "sender", Value: from}, {Key: "amount", Value: amount}}}
}

// A validator's own find (vencibo's D0816895… at 76,853): it pays the fee,
// then pow pays it the miner's reward, the treasury its cut, and every
// validator its share, this miner included. The line is the reward plus
// its own share, not whichever transfer came last.
func TestHistoryLine_AValidatorsOwnFindAddsItsShare(t *testing.T) {
	const me, pow, feeCollector, treasury, founder = "me", "pow", "fees", "treasury", "founder"
	events := []abci.Event{
		xferEvent(me, feeCollector, "40uaeth"),
		xferEvent(pow, me, "4250000uaeth"),
		xferEvent(pow, treasury, "100000uaeth"),
		xferEvent(pow, founder, "325000uaeth"),
		xferEvent(pow, me, "325000uaeth"),
	}
	amount, direction, from := historyLine(me, "sent", events)
	if amount != "4575000uaeth" || direction != "received" || from != pow {
		t.Fatalf("got %q %q %q", amount, direction, from)
	}
}

func payoutEvent_(from, to, amount string) abci.Event {
	return abci.Event{Type: payoutEvent, Attributes: []abci.EventAttribute{
		{Key: "sender", Value: from}, {Key: "recipient", Value: to}, {Key: "amount", Value: amount}}}
}

// From x/pow's PayoutBatchHeight a validator above its bond floor is paid
// by EndBlock: its own find carries pow_payout events, not transfers, for
// its reward and its share. The line still adds them up.
func TestHistoryLine_AValidatorsOwnFindWithBatchedPayouts(t *testing.T) {
	const me, pow, feeCollector, treasury, founder = "me", "pow", "fees", "treasury", "founder"
	events := []abci.Event{
		xferEvent(me, feeCollector, "40uaeth"),
		payoutEvent_(pow, me, "4250000uaeth"),
		xferEvent(pow, treasury, "100000uaeth"),
		payoutEvent_(pow, founder, "325000uaeth"),
		payoutEvent_(pow, me, "325000uaeth"),
	}
	amount, direction, from := historyLine(me, "sent", events)
	if amount != "4575000uaeth" || direction != "received" || from != pow {
		t.Fatalf("got %q %q %q", amount, direction, from)
	}
}

// A miner that isn't a validator is still paid in its own transaction;
// the validators' payouts beside it aren't its money.
func TestHistoryLine_AMinersFindBesideBatchedPayouts(t *testing.T) {
	events := []abci.Event{
		xferEvent("me", "fees", "40uaeth"),
		xferEvent("pow", "me", "4250000uaeth"),
		payoutEvent_("pow", "founder", "325000uaeth"),
		payoutEvent_("pow", "vencibo", "325000uaeth"),
	}
	amount, direction, from := historyLine("me", "sent", events)
	if amount != "4250000uaeth" || direction != "received" || from != "pow" {
		t.Fatalf("got %q %q %q", amount, direction, from)
	}
	// And a validator's share in someone else's find.
	amount, direction, from = historyLine("vencibo", "received", events)
	if amount != "325000uaeth" || direction != "received" || from != "pow" {
		t.Fatalf("validator's share: got %q %q %q", amount, direction, from)
	}
}

// Someone else's find: only the validator share reaches this address.
func TestHistoryLine_AnotherMinersFindPaysTheShare(t *testing.T) {
	events := []abci.Event{
		xferEvent("miner", "fees", "40uaeth"),
		xferEvent("pow", "miner", "4250000uaeth"),
		xferEvent("pow", "me", "325000uaeth"),
	}
	amount, direction, from := historyLine("me", "received", events)
	if amount != "325000uaeth" || direction != "received" || from != "pow" {
		t.Fatalf("got %q %q %q", amount, direction, from)
	}
}

// An ordinary send shows its amount and recipient, not the fee.
func TestHistoryLine_ASendShowsItsAmountNotItsFee(t *testing.T) {
	events := []abci.Event{
		xferEvent("me", "fees", "40uaeth"),
		xferEvent("me", "friend", "1000000uaeth"),
	}
	amount, direction, to := historyLine("me", "sent", events)
	if amount != "1000000uaeth" || direction != "sent" || to != "friend" {
		t.Fatalf("got %q %q %q", amount, direction, to)
	}
}

// Signed, but moved someone else's money (authz MsgExec): the first transfer.
func TestHistoryLine_SignedForSomeoneElse(t *testing.T) {
	events := []abci.Event{xferEvent("granter", "shop", "5uaeth")}
	amount, direction, to := historyLine("me", "sent", events)
	if amount != "5uaeth" || direction != "sent" || to != "shop" {
		t.Fatalf("got %q %q %q", amount, direction, to)
	}
}

// USDC arriving from Injective: IBC's transfer module mints the voucher
// and pays it to the receiver in the relayer's transaction, so the line
// is a receipt from the transfer module, which the history names
// ("transfer") so a wallet can say "Arrived from Injective" instead of
// showing a module's address. Sent home, it goes back to the module.
func TestHistoryLine_USDCArrivingOverIBC(t *testing.T) {
	transfer := authtypes.NewModuleAddress("transfer").String()
	const me, relayer = "me", "relayer"
	events := []abci.Event{
		xferEvent(relayer, "fees", "40uaeth"),
		xferEvent(transfer, me, "1000000"+MainnetUSDCDenom),
	}
	amount, direction, from := historyLine(me, "received", events)
	if amount != "1000000"+MainnetUSDCDenom || direction != "received" || from != transfer {
		t.Fatalf("got %q %q %q", amount, direction, from)
	}
	if got := moduleAccountName(from); got != "transfer" {
		t.Fatalf("the transfer module is named %q", got)
	}
	amount, direction, to := historyLine(me, "sent", []abci.Event{
		xferEvent(me, "fees", "200"+MainnetUSDCDenom),
		xferEvent(me, transfer, "1000000"+MainnetUSDCDenom),
	})
	if amount != "1000000"+MainnetUSDCDenom || direction != "sent" || moduleAccountName(to) != "transfer" {
		t.Fatalf("got %q %q %q", amount, direction, to)
	}
	// A channel's escrow account (AETH to and from Osmosis) is not a
	// module account and keeps its own label.
	if got := moduleAccountName("aether1a53udazy8ayufvy0s434pfwjcedzqv34jm3gwx"); got != "" {
		t.Fatalf("an escrow account is named %q", got)
	}
}
