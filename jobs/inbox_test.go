package jobs

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// An escrow that can't be read is listed as if open, marked unknown, so an
// agent isn't told it has nothing to do because a node didn't answer.
func TestInbox_UnreadableEscrowIsListed(t *testing.T) {
	board := []Job{{ID: "a", Poster: "p", State: StateHired, Height: 5, Hire: &Hire{EscrowID: 3, Seller: "s"}}}
	broken := func(Hire) (EscrowState, error) { return EscrowState{}, errors.New("node down") }
	require.Equal(t, []InboxItem{{JobID: "a", Kind: InboxDeliver, Act: true, Height: 5, EscrowID: 3, Escrow: "unknown"}}, Inbox(board, "s", broken))
	require.Equal(t, []InboxItem{{JobID: "a", Kind: InboxAwaitingDelivery, Height: 5, EscrowID: 3, Escrow: "unknown"}}, Inbox(board, "p", broken))
	asked := 0
	counting := func(Hire) (EscrowState, error) { asked++; return EscrowState{Status: EscrowOpen}, nil }
	require.Empty(t, Inbox(board, "stranger", counting))
	require.Zero(t, asked, "a stranger's inbox reads no escrow")
}
