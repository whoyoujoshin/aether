package main

import (
	"fmt"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	"github.com/stretchr/testify/require"
)

func TestClientAttention(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	require.Equal(t, "", clientAttention("Active", now.Add(48*time.Hour), now))
	require.Equal(t, "expiring", clientAttention("Active", now.Add(2*time.Hour), now))
	require.Equal(t, "expired", clientAttention("Active", now.Add(-time.Minute), now))
	require.Equal(t, "expired", clientAttention("Expired", time.Time{}, now))
	require.Equal(t, "frozen", clientAttention("Frozen", now.Add(48*time.Hour), now))
	require.Equal(t, "", clientAttention("Active", time.Time{}, now), "no consensus time is not guessed at")
	require.Equal(t, "", clientAttention("Unknown", time.Time{}, now))
}

func TestPickBridgeChannel_BusiestOpenPath(t *testing.T) {
	channels := []ibcChannelDTO{
		{PortID: "transfer", ChannelID: "channel-1", State: "STATE_OPEN", CounterpartyChainID: "osmo-test-5", PacketsSent: 5},
		{PortID: "transfer", ChannelID: "channel-2", State: "STATE_OPEN", CounterpartyChainID: "injective-888", PacketsSent: 100},
		{PortID: "transfer", ChannelID: "channel-3", State: "STATE_OPEN", CounterpartyChainID: "osmo-test-5", PacketsSent: 8},
		{PortID: "transfer", ChannelID: "channel-9", State: "STATE_CLOSED", CounterpartyChainID: "osmo-test-5", PacketsSent: 80},
	}
	got, ok := pickBridgeChannel(channels, "osmo-test-5")
	require.True(t, ok)
	require.Equal(t, "channel-3", got.ChannelID, "the reopened Osmosis path has carried more packets than channel-1")

	got, ok = pickBridgeChannel(channels, "injective-888")
	require.True(t, ok)
	require.Equal(t, "channel-2", got.ChannelID)

	_, ok = pickBridgeChannel(channels, "")
	require.False(t, ok)
	_, ok = pickBridgeChannel(channels, "noble-1")
	require.False(t, ok)
}

func TestDenomHoldings_OnlyWhatAetherHolds(t *testing.T) {
	held := transfertypes.DenomTrace{Path: "transfer/channel-2", BaseDenom: "uusdc"}
	idle := transfertypes.DenomTrace{Path: "transfer/channel-9", BaseDenom: "uatom"}
	rows := denomHoldings([]transfertypes.DenomTrace{held, idle}, map[string]string{
		held.IBCDenom(): "5000000",
		idle.IBCDenom(): "0",
		"ibc/DEADBEEF":  "9",
		"uaeth":         "100",
	})
	require.Len(t, rows, 2)
	require.Equal(t, held.IBCDenom(), rows[0].Denom)
	require.Equal(t, "transfer/channel-2", rows[0].Path)
	require.Equal(t, "uusdc", rows[0].Base)
	require.Equal(t, "5000000", rows[0].Amount)
	require.Equal(t, "ibc/DEADBEEF", rows[1].Denom)
	require.Empty(t, rows[1].Path, "a supply with no trace is still listed")
}

func TestSummarizeRelayers(t *testing.T) {
	t0 := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	hits := []relayHit{
		{address: "aether1relayer", action: "recv_packet", channel: "channel-3", height: 10, when: t0},
		{address: "aether1relayer", action: "acknowledge_packet", channel: "channel-3", height: 12, when: t0.Add(time.Minute)},
		{address: "aether1relayer", action: "recv_packet", channel: "channel-2", height: 11, when: t0},
		{address: "aether1other", action: "timeout_packet", channel: "channel-2", height: 9, when: t0},
		{address: "", action: "recv_packet", channel: "channel-3", height: 13},
	}
	rows := summarizeRelayers(hits)
	require.Len(t, rows, 2)
	require.Equal(t, "aether1relayer", rows[0].Address)
	require.Equal(t, 3, rows[0].Packets)
	require.Equal(t, int64(12), rows[0].LastHeight)
	require.Equal(t, "acknowledge_packet", rows[0].LastAction)
	require.Equal(t, []string{"channel-2", "channel-3"}, rows[0].Channels)
	require.Equal(t, 1, rows[1].Packets)
}

func relayEvent(typ, channel, seq string) abci.Event {
	return abci.Event{Type: typ, Attributes: []abci.EventAttribute{
		{Key: "packet_src_channel", Value: channel}, {Key: "packet_sequence", Value: seq},
	}}
}

func TestRelaysOf_SequencesAndErrorAcks(t *testing.T) {
	tx := searchedTx{hash: "EB68", height: 125309, events: []abci.Event{
		{Type: "message", Attributes: []abci.EventAttribute{{Key: "sender", Value: "aether1relayer"}}},
		relayEvent("acknowledge_packet", "channel-0", "4"),
		{Type: "fungible_token_packet", Attributes: []abci.EventAttribute{{Key: "acknowledgement", Value: "result"}}},
		{Type: "fungible_token_packet", Attributes: []abci.EventAttribute{{Key: "success", Value: "\x01"}}},
		relayEvent("acknowledge_packet", "channel-0", "5"),
		{Type: "fungible_token_packet", Attributes: []abci.EventAttribute{{Key: "error", Value: "ABCI code: 5"}}},
		relayEvent("timeout_packet", "channel-0", "11"),
		{Type: "timeout", Attributes: []abci.EventAttribute{{Key: "refund_receiver", Value: "aether1sender"}}},
	}}
	hits := relaysOf(tx)
	require.Len(t, hits, 3)
	require.Equal(t, uint64(4), hits[0].sequence)
	require.False(t, hits[0].ackError)
	require.Equal(t, uint64(5), hits[1].sequence)
	require.True(t, hits[1].ackError, "an error acknowledgement refunds the sender")
	require.Equal(t, "timeout_packet", hits[2].action)
	require.Equal(t, uint64(11), hits[2].sequence)
	require.False(t, hits[2].ackError)

	// The same transaction comes back from the acknowledgement search and
	// the timeout search; it counts once.
	twice := dedupeHits(append(relaysOf(tx), relaysOf(tx)...))
	require.Len(t, twice, 3)
	require.Equal(t, 3, summarizeRelayers(twice)[0].Packets)
}

func TestSettleTransfers(t *testing.T) {
	out := func(seq uint64) ibcTransferDTO {
		return ibcTransferDTO{Hash: fmt.Sprintf("T%d", seq), Direction: "out", Channel: "channel-0", Sequence: seq, Status: "sent"}
	}
	transfers := []ibcTransferDTO{out(4), out(5), out(11), out(12), out(3),
		{Hash: "IN", Direction: "in", Channel: "channel-0", Sequence: 4, Status: "received"},
		{Hash: "BAD", Direction: "out", Channel: "channel-0", Sequence: 0, Status: "failed"}}
	hits := []relayHit{
		{action: "acknowledge_packet", channel: "channel-0", sequence: 4, hash: "ACK", height: 10},
		{action: "acknowledge_packet", channel: "channel-0", sequence: 5, hash: "ERRACK", height: 10, ackError: true},
		{action: "timeout_packet", channel: "channel-0", sequence: 11, hash: "EB68", height: 125309},
		{action: "recv_packet", channel: "channel-0", sequence: 12, hash: "RECV"},
	}
	var asked []uint64
	lookup := func(channel string, seq uint64) (relayHit, bool) {
		asked = append(asked, seq)
		if seq == 3 {
			return relayHit{action: "acknowledge_packet", channel: channel, sequence: 3, hash: "OLDACK", height: 2}, true
		}
		return relayHit{}, false
	}
	settleTransfers(transfers, hits, lookup)
	require.Equal(t, "delivered", transfers[0].Status)
	require.Equal(t, "ACK", transfers[0].SettledHash)
	require.Equal(t, "refunded", transfers[1].Status, "error ack")
	require.Equal(t, "refunded", transfers[2].Status, "timeout")
	require.Equal(t, "EB68", transfers[2].SettledHash)
	require.Equal(t, int64(125309), transfers[2].SettledHeight)
	require.Equal(t, "sent", transfers[3].Status, "an incoming packet's recv on the same sequence settles nothing")
	require.Empty(t, transfers[3].SettledHash)
	require.Equal(t, "delivered", transfers[4].Status, "found by lookup")
	require.Equal(t, "OLDACK", transfers[4].SettledHash)
	require.Equal(t, "received", transfers[5].Status)
	require.Equal(t, "failed", transfers[6].Status)
	require.Equal(t, []uint64{12, 3}, asked, "only unsettled outgoing transfers are looked up")
}
