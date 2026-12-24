package jobs

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSellerRecord_DeliverySpeed(t *testing.T) {
	const s = "aether1seller"
	hire := func(id string, at int64, deliveries ...int64) Job {
		j := Job{ID: id, Poster: "aether1poster", State: StateDelivered, Hire: &Hire{EscrowID: uint64(at), Seller: s, Height: at}}
		for _, h := range deliveries {
			j.Deliveries = append(j.Deliveries, Delivery{Height: h})
		}
		return j
	}
	open := func(Hire) (EscrowState, error) { return EscrowState{Status: EscrowOpen}, nil }

	// Took 10, 4 (the earlier of two deliveries), 30 and 0 (a delivery
	// recorded before the hire counts as 0); one hire not delivered.
	board := []Job{hire("a", 100, 110), hire("b", 200, 220, 204), hire("c", 300, 330), hire("d", 400, 390), hire("e", 500)}
	r := SellerRecordOf(board, s, open)
	require.Equal(t, 4, r.Delivered)
	require.Equal(t, int64(4), r.MedianDeliveryBlocks, "sorted 0 4 10 30: the lower middle")
	require.Equal(t, int64(30), r.SlowestDeliveryBlocks)

	r = SellerRecordOf(board[:3], s, open)
	require.Equal(t, int64(10), r.MedianDeliveryBlocks, "sorted 4 10 30")

	r = SellerRecordOf([]Job{hire("e", 500)}, s, open)
	require.Zero(t, r.MedianDeliveryBlocks)
	require.Zero(t, r.SlowestDeliveryBlocks)
}
