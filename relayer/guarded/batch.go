package guarded

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"github.com/whoyoujoshin/aether/relayer"
	"strconv"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	channelutils "github.com/cosmos/ibc-go/v8/modules/core/04-channel/client/utils"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	host "github.com/cosmos/ibc-go/v8/modules/core/24-host"
)

// Item names one pending packet, acknowledgement or timeout: its kind
// and the channel end on the chain it is relayed onto.
type Item struct {
	Kind     string `json:"kind"`
	Port     string `json:"port"`
	Channel  string `json:"channel"`
	Sequence uint64 `json:"sequence,omitempty"`
}

// The kinds of Item.
const (
	KindPacket  = "packet"
	KindAck     = "acknowledgement"
	KindTimeout = "timeout"
	KindChannel = "channel" // a whole channel left out of a cycle
)

func (i Item) String() string {
	if i.Kind == KindChannel {
		return fmt.Sprintf("channel %s/%s", i.Port, i.Channel)
	}
	return fmt.Sprintf("%s %d on %s/%s", i.Kind, i.Sequence, i.Port, i.Channel)
}

// Skipped is a pending item a cycle left out, and why. It stays pending
// and is tried again; everything else goes ahead without it.
type Skipped struct {
	Item
	Reason string `json:"reason"`
}

// Batch is what PlanBatch found: a relayer.PlanResult, plus what it needs to be
// sent safely.
type Batch struct {
	relayer.PlanResult
	// UpdateMsg is the client update on its own (nil when the client is
	// already at src's tip), whether or not Msgs starts with it.
	UpdateMsg sdk.Msg
	// RefreshDue is whether the client is due an update even with nothing
	// to relay.
	RefreshDue bool
	// Items names each relay message in Msgs, in order, without the update.
	Items []Item
	// Skipped is what was pending and left out.
	Skipped []Skipped
}

// Relay is the batch's messages without the client update.
func (b *Batch) Relay() []sdk.Msg {
	if b.Update {
		return b.Msgs[1:]
	}
	return b.Msgs
}

// PlanOptions are PlanBatch's limits.
type PlanOptions struct {
	// MaxMsgs is the most packets, acknowledgements and timeouts.
	MaxMsgs int
	// RefreshAfter is how stale the client may get on a quiet channel
	// (see refreshThreshold).
	RefreshAfter time.Duration
	// Exclude, if set, names items to leave out without looking them up
	// (ones the destination refused a moment ago).
	Exclude func(Item) bool
}

// maxSkipsPerCycle bounds the lookups one cycle spends on items it can't
// build: past it the cycle stops looking for more and sends what it has.
const maxSkipsPerCycle = 20

// PlanBatch computes the messages that relay everything pending from src
// onto dst over dst's client clientID, as Plan does, with these
// differences:
//
//   - one item that can't be built (its transaction isn't in the node's
//     index, its proof can't be had, the node's answer about it doesn't
//     add up) is left out and listed in Skipped; the rest of the cycle,
//     and the client update, go ahead;
//   - an event the transaction index has lost is read from the block's
//     results instead (findInBlocks);
//   - a timeout height is compared as ibc-go compares it, revision first;
//   - every packet and acknowledgement found is checked against the
//     commitment the chain holds for it, and every message against its
//     own ValidateBasic, before it is included;
//   - nothing a node answers makes it panic: such an answer is an error.
func PlanBatch(src, dst *relayer.Chain, clientID, signer string, opts PlanOptions) (batch *Batch, err error) {
	defer recovered(&err, "planning")
	ctx := context.Background()
	work := &Batch{}

	dstTip, err := dst.LatestHeight()
	if err != nil {
		return nil, err
	}
	cs, err := clientStateOf(dst, clientID)
	if err != nil {
		return nil, err
	}
	if !cs.FrozenHeight.IsZero() {
		return nil, fmt.Errorf("client %s is frozen at %s", clientID, cs.FrozenHeight)
	}
	src.ChainID = cs.ChainId
	src.ClientCtx = src.ClientCtx.WithChainID(cs.ChainId)

	channels, err := openChannels(ctx, dst, clientID)
	if err != nil {
		return nil, err
	}

	// Update the client to the other chain's tip and prove everything
	// there; if the client is already there, prove at its height.
	var update sdk.Msg
	proofHeight := cs.LatestHeight
	srcTip, err := src.LatestHeight()
	if err != nil {
		return nil, err
	}
	if uint64(srcTip) > cs.LatestHeight.RevisionHeight {
		update, proofHeight, err = ClientUpdate(src, dst, clientID, signer)
		if err != nil {
			return nil, err
		}
	}
	work.ProofHeight = proofHeight
	ph := int64(proofHeight.RevisionHeight)
	proofHdr, err := headerAt(src, ph)
	if err != nil {
		return nil, err
	}
	dstHdr, err := headerAt(dst, dstTip)
	if err != nil {
		return nil, err
	}
	// dst's height as its own IBC module states it: the revision is the
	// one its chain ID carries.
	dstHeight := clienttypes.NewHeight(clienttypes.ParseChainID(dstHdr.ChainID), uint64(dstTip))

	// State as of the proof height: a proof at ph proves the state the
	// block before it left.
	srcState := src.ClientCtx.WithHeight(ph - 1)
	srcProve := src.ClientCtx.WithHeight(ph)
	srcChannels := channeltypes.NewQueryClient(srcState)
	dstChannels := channeltypes.NewQueryClient(dst.ClientCtx)
	cdc := dst.ClientCtx.Codec

	var msgs []sdk.Msg
	skips := 0
	full := func() bool { return len(msgs) >= opts.MaxMsgs || skips >= maxSkipsPerCycle }
	skip := func(item Item, format string, args ...any) {
		skips++
		work.Skipped = append(work.Skipped, Skipped{Item: item, Reason: fmt.Sprintf(format, args...)})
	}
	excluded := func(item Item) bool { return opts.Exclude != nil && opts.Exclude(item) }
	add := func(item Item, msg sdk.Msg) bool {
		if err := validateBasic(msg); err != nil {
			skip(item, "the message built for it is not valid: %v", err)
			return false
		}
		msgs = append(msgs, msg)
		work.Items = append(work.Items, item)
		return true
	}

	for _, ch := range channels {
		if ch == nil {
			continue
		}
		srcPort, srcChannel := ch.Counterparty.PortId, ch.Counterparty.ChannelId
		chItem := Item{Kind: KindChannel, Port: ch.PortId, Channel: ch.ChannelId}

		// Packets in.
		sent, err := srcChannels.PacketCommitments(ctx, &channeltypes.QueryPacketCommitmentsRequest{
			PortId: srcPort, ChannelId: srcChannel, Pagination: &query.PageRequest{Limit: 1000},
		})
		if err != nil {
			skip(chItem, "%s: packet commitments on %s/%s: %v", src.Name, srcPort, srcChannel, err)
			continue
		}
		if held := commitmentsBySeq(sent.Commitments); len(held) > 0 {
			unrec, err := dstChannels.UnreceivedPackets(ctx, &channeltypes.QueryUnreceivedPacketsRequest{
				PortId: ch.PortId, ChannelId: ch.ChannelId, PacketCommitmentSequences: commitmentSeqs(sent.Commitments),
			})
			if err != nil {
				skip(chItem, "%s: unreceived packets on %s/%s: %v", dst.Name, ch.PortId, ch.ChannelId, err)
				continue
			}
			for _, seq := range unrec.Sequences {
				if full() {
					break
				}
				item := Item{Kind: KindPacket, Port: ch.PortId, Channel: ch.ChannelId, Sequence: seq}
				if excluded(item) {
					continue
				}
				packet, err := sentPacket(src, cdc, srcPort, srcChannel, seq, held[seq])
				if err != nil {
					skip(item, "%v", err)
					continue
				}
				// dst would refuse a packet past its timeout; the other
				// chain times it out instead.
				if timeoutOf(packet).Elapsed(dstHeight, uint64(dstHdr.Time.UnixNano())) {
					continue
				}
				proof, err := channelutils.QueryPacketCommitment(srcProve, srcPort, srcChannel, seq, true)
				if err != nil {
					skip(item, "%s: proving packet %d: %v", src.Name, seq, err)
					continue
				}
				if add(item, channeltypes.NewMsgRecvPacket(packet, proof.Proof, proof.ProofHeight, signer)) {
					work.Packets++
				}
			}
		}

		// Acknowledgements and timeouts for packets dst sent.
		ours, err := dstChannels.PacketCommitments(ctx, &channeltypes.QueryPacketCommitmentsRequest{
			PortId: ch.PortId, ChannelId: ch.ChannelId, Pagination: &query.PageRequest{Limit: 1000},
		})
		if err != nil {
			skip(chItem, "%s: packet commitments on %s/%s: %v", dst.Name, ch.PortId, ch.ChannelId, err)
			continue
		}
		held := commitmentsBySeq(ours.Commitments)
		if len(held) == 0 {
			continue
		}
		seqs := commitmentSeqs(ours.Commitments)
		acks, err := srcChannels.PacketAcknowledgements(ctx, &channeltypes.QueryPacketAcknowledgementsRequest{
			PortId: srcPort, ChannelId: srcChannel, PacketCommitmentSequences: seqs,
		})
		if err != nil {
			skip(chItem, "%s: acknowledgements on %s/%s: %v", src.Name, srcPort, srcChannel, err)
			continue
		}
		for _, a := range acks.Acknowledgements {
			if full() {
				break
			}
			if a == nil {
				continue
			}
			item := Item{Kind: KindAck, Port: ch.PortId, Channel: ch.ChannelId, Sequence: a.Sequence}
			if excluded(item) {
				continue
			}
			packet, ack, err := writtenAck(src, cdc, srcPort, srcChannel, a.Sequence, a.Data, held[a.Sequence])
			if err != nil {
				skip(item, "%v", err)
				continue
			}
			proof, err := channelutils.QueryPacketAcknowledgement(srcProve, srcPort, srcChannel, a.Sequence, true)
			if err != nil {
				skip(item, "%s: proving acknowledgement %d: %v", src.Name, a.Sequence, err)
				continue
			}
			if add(item, channeltypes.NewMsgAcknowledgement(packet, ack, proof.Proof, proof.ProofHeight, signer)) {
				work.Acks++
			}
		}

		unrec, err := srcChannels.UnreceivedPackets(ctx, &channeltypes.QueryUnreceivedPacketsRequest{
			PortId: srcPort, ChannelId: srcChannel, PacketCommitmentSequences: seqs,
		})
		if err != nil {
			skip(chItem, "%s: unreceived packets on %s/%s: %v", src.Name, srcPort, srcChannel, err)
			continue
		}
		for _, seq := range unrec.Sequences {
			if full() {
				break
			}
			item := Item{Kind: KindTimeout, Port: ch.PortId, Channel: ch.ChannelId, Sequence: seq}
			if excluded(item) {
				continue
			}
			packet, err := sentPacket(dst, cdc, ch.PortId, ch.ChannelId, seq, held[seq])
			if err != nil {
				skip(item, "%v", err)
				continue
			}
			// Timed out as of the proof height's block on the other chain,
			// which is what 07-tendermint checks: the full height, revision
			// first, and that block's time.
			if !timeoutOf(packet).Elapsed(proofHeight, uint64(proofHdr.Time.UnixNano())) {
				continue
			}
			var (
				proofBz []byte
				nextSeq = seq
				proven  clienttypes.Height
			)
			if ch.Ordering == channeltypes.ORDERED {
				res, err := channelutils.QueryNextSequenceReceive(srcProve, srcPort, srcChannel, true)
				if err != nil {
					skip(item, "%s: proving next receive sequence: %v", src.Name, err)
					continue
				}
				proofBz, nextSeq, proven = res.Proof, res.NextSequenceReceive, res.ProofHeight
			} else {
				res, err := channelutils.QueryPacketReceipt(srcProve, srcPort, srcChannel, seq, true)
				if err != nil {
					skip(item, "%s: proving packet %d was never received: %v", src.Name, seq, err)
					continue
				}
				proofBz, proven = res.Proof, res.ProofHeight
			}
			if add(item, channeltypes.NewMsgTimeout(packet, nextSeq, proofBz, proven, signer)) {
				work.Timeouts++
			}
		}
	}

	if update != nil {
		if err := validateBasic(update); err != nil {
			return nil, fmt.Errorf("client %s: the update built for it is not valid: %w", clientID, err)
		}
		work.UpdateMsg = update
		work.RefreshDue = needsRefresh(dst, clientID, cs, proofHdr.Time, opts.RefreshAfter)
		if len(msgs) > 0 || work.RefreshDue {
			msgs = append([]sdk.Msg{update}, msgs...)
			work.Update = true
		}
	}
	work.DstTip, work.Msgs = dstTip, msgs
	return work, nil
}

// validateBasic runs msg's own ValidateBasic, if it has one. A message
// that fails it is refused by every node before anything executes: in an
// ordinary transaction the whole transaction fails, and in a block
// proposal carrying it as a relay transaction every validator rejects
// the proposal.
func validateBasic(msg sdk.Msg) (err error) {
	defer recovered(&err, "validating a message")
	if msg == nil {
		return fmt.Errorf("no message")
	}
	if m, ok := msg.(sdk.HasValidateBasic); ok {
		return m.ValidateBasic()
	}
	return nil
}

// timeoutOf is packet's timeout as ibc-go compares it.
func timeoutOf(packet channeltypes.Packet) channeltypes.Timeout {
	return channeltypes.NewTimeout(packet.TimeoutHeight, packet.TimeoutTimestamp)
}

func commitmentsBySeq(states []*channeltypes.PacketState) map[uint64][]byte {
	out := make(map[uint64][]byte, len(states))
	for _, s := range states {
		if s != nil {
			out[s.Sequence] = s.Data
		}
	}
	return out
}

// sentPacket finds the packet c sent from port/channel with sequence seq
// (the index first, then the blocks) and checks it is the one c holds
// commitment for.
func sentPacket(c *relayer.Chain, cdc codec.BinaryCodec, port, channel string, seq uint64, commitment []byte) (channeltypes.Packet, error) {
	attrs := map[string]string{
		channeltypes.AttributeKeySrcPort:    port,
		channeltypes.AttributeKeySrcChannel: channel,
		channeltypes.AttributeKeySequence:   strconv.FormatUint(seq, 10),
	}
	check := func(ev abci.Event) (channeltypes.Packet, error) {
		packet, err := packetFromEvent([]abci.Event{ev}, channeltypes.EventTypeSendPacket)
		if err != nil {
			return packet, err
		}
		if err := packet.ValidateBasic(); err != nil {
			return packet, err
		}
		if len(commitment) > 0 && !bytes.Equal(channeltypes.CommitPacket(cdc, packet), commitment) {
			return packet, fmt.Errorf("the send_packet event found doesn't match the commitment held")
		}
		return packet, nil
	}
	var first error
	if ev, err := findEvent(c, channeltypes.EventTypeSendPacket, attrs); err == nil {
		packet, err := check(ev)
		if err == nil {
			return packet, nil
		}
		first = err
	} else {
		first = err
	}
	ev, err := findInBlocks(c, host.PacketCommitmentKey(port, channel, seq), channeltypes.EventTypeSendPacket, attrs)
	if err != nil {
		return channeltypes.Packet{}, fmt.Errorf("%s: packet %d sent on %s/%s: %v; reading the blocks instead: %v", c.Name, seq, port, channel, first, err)
	}
	packet, err := check(ev)
	if err != nil {
		return channeltypes.Packet{}, fmt.Errorf("%s: packet %d sent on %s/%s: %w", c.Name, seq, port, channel, err)
	}
	return packet, nil
}

// writtenAck finds the acknowledgement c wrote for packet seq received on
// port/channel, and that packet, and checks both against the commitments
// the two chains hold (ackCommitment on c, packetCommitment on the chain
// that sent the packet).
func writtenAck(c *relayer.Chain, cdc codec.BinaryCodec, port, channel string, seq uint64, ackCommitment, packetCommitment []byte) (channeltypes.Packet, []byte, error) {
	attrs := map[string]string{
		channeltypes.AttributeKeyDstPort:    port,
		channeltypes.AttributeKeyDstChannel: channel,
		channeltypes.AttributeKeySequence:   strconv.FormatUint(seq, 10),
	}
	check := func(ev abci.Event) (channeltypes.Packet, []byte, error) {
		events := []abci.Event{ev}
		packet, err := packetFromEvent(events, channeltypes.EventTypeWriteAck)
		if err != nil {
			return packet, nil, err
		}
		if err := packet.ValidateBasic(); err != nil {
			return packet, nil, err
		}
		ackHex, err := relayer.EventAttr(events, channeltypes.EventTypeWriteAck, channeltypes.AttributeKeyAckHex)
		if err != nil {
			return packet, nil, err
		}
		ack, err := hex.DecodeString(ackHex)
		if err != nil {
			return packet, nil, err
		}
		if len(ack) == 0 {
			return packet, nil, fmt.Errorf("the write_acknowledgement event found has no acknowledgement")
		}
		if len(ackCommitment) > 0 && !bytes.Equal(channeltypes.CommitAcknowledgement(ack), ackCommitment) {
			return packet, nil, fmt.Errorf("the write_acknowledgement event found doesn't match the acknowledgement held")
		}
		if len(packetCommitment) > 0 && !bytes.Equal(channeltypes.CommitPacket(cdc, packet), packetCommitment) {
			return packet, nil, fmt.Errorf("the write_acknowledgement event found is for another packet than the one sent")
		}
		return packet, ack, nil
	}
	var first error
	if ev, err := findEvent(c, channeltypes.EventTypeWriteAck, attrs); err == nil {
		packet, ack, err := check(ev)
		if err == nil {
			return packet, ack, nil
		}
		first = err
	} else {
		first = err
	}
	ev, err := findInBlocks(c, host.PacketAcknowledgementKey(port, channel, seq), channeltypes.EventTypeWriteAck, attrs)
	if err != nil {
		return channeltypes.Packet{}, nil, fmt.Errorf("%s: acknowledgement %d on %s/%s: %v; reading the blocks instead: %v", c.Name, seq, port, channel, first, err)
	}
	packet, ack, err := check(ev)
	if err != nil {
		return channeltypes.Packet{}, nil, fmt.Errorf("%s: acknowledgement %d on %s/%s: %w", c.Name, seq, port, channel, err)
	}
	return packet, ack, nil
}

// findInBlocks finds an event without the transaction index. A relay
// transaction on Aether has no signature and no sequence, so the same
// bytes can be put in a later block, where they do nothing; CometBFT's
// index keeps one result per transaction hash, so the later, empty
// result replaces the one that carried the event, and a search for the
// event finds nothing (the same happens on any node that has pruned or
// lost its index). The chain's state still says the event happened: the
// IBC store holds a value under key from the block that wrote it. So
// this finds the first height whose state has key, by binary search over
// the heights the node still keeps, and reads the event from that
// block's results, which CometBFT stores per height, not per hash.
func findInBlocks(c *relayer.Chain, key []byte, eventType string, attrs map[string]string) (abci.Event, error) {
	node, err := c.ClientCtx.GetNode()
	if err != nil {
		return abci.Event{}, err
	}
	tip, err := c.LatestHeight()
	if err != nil {
		return abci.Event{}, err
	}
	has := func(h int64) (bool, error) {
		res, err := c.ClientCtx.QueryABCI(abci.RequestQuery{
			Path: fmt.Sprintf("store/%s/key", ibcStoreKey), Height: h, Data: key,
		})
		if err != nil {
			return false, err
		}
		return len(res.Value) > 0, nil
	}
	ok, err := has(tip)
	if err != nil {
		return abci.Event{}, fmt.Errorf("reading state at %d: %w", tip, err)
	}
	if !ok {
		return abci.Event{}, fmt.Errorf("state at %d has no such entry", tip)
	}
	// Invariant: the entry is there at hi. A height the node no longer
	// keeps counts as "not there yet", which lands on the first height it
	// does keep; the block read below then shows whether that was it.
	lo, hi := int64(1), tip
	for lo < hi {
		mid := lo + (hi-lo)/2
		if ok, err := has(mid); err == nil && ok {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	// The entry is in the state block hi left, so block hi wrote it; look
	// one block either side too, for a node whose heights are off by one.
	for _, h := range []int64{hi, hi - 1, hi + 1} {
		if h < 1 || h > tip {
			continue
		}
		height := h
		res, err := node.BlockResults(context.Background(), &height)
		if err != nil || res == nil {
			continue
		}
		for _, tx := range res.TxsResults {
			if tx == nil || tx.Code != 0 {
				continue
			}
			if ev, ok := matchEvent(tx.Events, eventType, attrs); ok {
				return ev, nil
			}
		}
		if ev, ok := matchEvent(res.FinalizeBlockEvents, eventType, attrs); ok {
			return ev, nil
		}
	}
	return abci.Event{}, fmt.Errorf("block %d's results have no %s event for it (the node may not keep that block)", hi, eventType)
}

// ibcStoreKey is the IBC module's store.
const ibcStoreKey = "ibc"

// matchEvent returns the first eventType event carrying every one of
// attrs.
func matchEvent(events []abci.Event, eventType string, attrs map[string]string) (abci.Event, bool) {
events:
	for _, ev := range events {
		if ev.Type != eventType {
			continue
		}
		for k, v := range attrs {
			found := false
			for _, a := range ev.Attributes {
				if a.Key == k && a.Value == v {
					found = true
					break
				}
			}
			if !found {
				continue events
			}
		}
		return ev, true
	}
	return abci.Event{}, false
}
