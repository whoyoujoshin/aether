package wallet

import (
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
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
