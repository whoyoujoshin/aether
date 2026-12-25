package sync

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	gogoproto "github.com/cosmos/gogoproto/proto"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/indexer/store"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x/escrow"
)

const uaeth = "uaeth"

// Extract turns one block and its results into an IndexedBlock.
// Bond updates read current rows through st so a take or settle can
// rewrite the seller's remaining amount.
func Extract(ctx context.Context, st store.Store, chainID string, block *cmttypes.Block, res *coretypes.ResultBlockResults) (store.IndexedBlock, error) {
	if block == nil || res == nil {
		return store.IndexedBlock{}, fmt.Errorf("block and results are required")
	}
	if len(res.TxsResults) != len(block.Txs) {
		return store.IndexedBlock{}, fmt.Errorf("height %d: %d txs, %d results", block.Height, len(block.Txs), len(res.TxsResults))
	}

	out := store.IndexedBlock{
		ChainID: chainID,
		Block: store.Block{
			Height:   block.Height,
			Hash:     strings.ToUpper(hex.EncodeToString(block.Hash())),
			Time:     block.Time.UTC(),
			NumTxs:   len(block.Txs),
			Proposer: strings.ToUpper(hex.EncodeToString(block.ProposerAddress)),
		},
	}

	jobBoard := jobs.Address()
	dirAddr := directory.Address()
	overlay := newBondOverlay(st)

	for i, raw := range block.Txs {
		hash := strings.ToUpper(hex.EncodeToString(raw.Hash()))
		memo, msgType := decodeTx(raw)
		code := uint32(0)
		if res.TxsResults[i] != nil {
			code = res.TxsResults[i].Code
		}
		payer := ""
		if code == 0 && res.TxsResults[i] != nil {
			payer = firstSender(res.TxsResults[i].Events)
		}
		out.Txs = append(out.Txs, store.Tx{
			Hash: hash, Height: block.Height, Index: i, Code: code,
			Memo: memo, MsgType: msgType, FeePayer: payer,
		})
		if code != 0 || res.TxsResults[i] == nil {
			continue
		}
		events := res.TxsResults[i].Events
		out.Payments = append(out.Payments, paymentsFrom(events, hash, block.Height, block.Time, memo, msgType, jobBoard, dirAddr)...)
		esc, jobsEv, dirEv, bonds, err := eventsFrom(ctx, overlay, events, hash, block.Height, block.Time, memo, payer, jobBoard, dirAddr)
		if err != nil {
			return store.IndexedBlock{}, err
		}
		out.Escrows = append(out.Escrows, esc...)
		out.Jobs = append(out.Jobs, jobsEv...)
		out.Directory = append(out.Directory, dirEv...)
		out.Bonds = append(out.Bonds, bonds...)
		if jobEv, ok := jobMemoEvent(memo, hash, payer, block.Height, block.Time); ok {
			out.Jobs = append(out.Jobs, jobEv)
			out.Escrows = append(out.Escrows, store.EscrowEvent{
				JobID: jobEv.JobID, EventType: jobEv.EventType, Actor: jobEv.Actor,
				AmountUaeth: jobEv.AmountUaeth, Height: jobEv.Height, TxHash: jobEv.TxHash,
				Timestamp: jobEv.Timestamp,
			})
		}
	}

	// Deadline settles land in finalize/end-block events, not in a tx.
	blockEvents := append([]abci.Event{}, res.FinalizeBlockEvents...)
	esc, jobsEv, _, bonds, err := eventsFrom(ctx, overlay, blockEvents, "", block.Height, block.Time, "", "", jobBoard, dirAddr)
	if err != nil {
		return store.IndexedBlock{}, err
	}
	out.Escrows = append(out.Escrows, esc...)
	out.Jobs = append(out.Jobs, jobsEv...)
	out.Bonds = append(out.Bonds, bonds...)
	return out, nil
}

func decodeTx(raw []byte) (memo, msgType string) {
	var txRaw txtypes.TxRaw
	if gogoproto.Unmarshal(raw, &txRaw) != nil {
		return "", ""
	}
	var body txtypes.TxBody
	if gogoproto.Unmarshal(txRaw.BodyBytes, &body) != nil {
		return "", ""
	}
	memo = body.Memo
	if len(body.Messages) > 0 && body.Messages[0] != nil {
		url := body.Messages[0].TypeUrl
		if i := strings.LastIndex(url, "."); i >= 0 && i < len(url)-1 {
			msgType = url[i+1:]
		} else {
			msgType = url
		}
	}
	return memo, msgType
}

func firstSender(events []abci.Event) string {
	for _, e := range events {
		if e.Type != "transfer" && e.Type != "coin_spent" {
			continue
		}
		for _, a := range e.Attributes {
			if a.Key == "sender" || a.Key == "spender" {
				if a.Value != "" {
					return a.Value
				}
			}
		}
	}
	return ""
}

func paymentsFrom(events []abci.Event, hash string, height int64, ts time.Time, memo, msgType, jobBoard, dirAddr string) []store.Payment {
	scheme, ok := classifyScheme(memo, msgType)
	if !ok {
		return nil
	}
	var out []store.Payment
	for _, tr := range transfers(events) {
		if tr.payee == jobBoard || tr.payee == dirAddr {
			continue
		}
		if tr.amount <= 0 {
			continue
		}
		out = append(out, store.Payment{
			TxHash: hash, Height: height, Timestamp: ts.UTC(),
			Payer: tr.payer, Payee: tr.payee, AmountUaeth: tr.amount,
			Memo: memo, Scheme: scheme,
		})
	}
	return out
}

func classifyScheme(memo, msgType string) (string, bool) {
	switch {
	case isMemoHash(memo):
		return paywall.Scheme, true
	case strings.HasPrefix(memo, paywall.DepositMemoPrefix):
		return paywall.SchemePrepaid, true
	case strings.HasPrefix(memo, "job-") || strings.HasPrefix(memo, directory.AnnouncePrefix) || strings.HasPrefix(memo, directory.DelistPrefix):
		return "", false
	case msgType == "MsgSubmitPoW" || msgType == "MsgCreateEscrow" || strings.HasPrefix(msgType, "MsgTransfer"):
		return "", false
	case memo == "" && (msgType == "MsgSend" || msgType == "MsgMultiSend" || msgType == ""):
		// Standard x402 exact on Aether is an ordinary signed send.
		return "exact", true
	default:
		return "", false
	}
}

func isMemoHash(memo string) bool {
	if len(memo) != 64 {
		return false
	}
	for _, c := range memo {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

type transfer struct {
	payer, payee string
	amount       int64
}

func transfers(events []abci.Event) []transfer {
	var out []transfer
	for _, e := range events {
		if e.Type != "transfer" {
			continue
		}
		var sender, recipient, amount string
		for _, a := range e.Attributes {
			switch a.Key {
			case "sender":
				sender = a.Value
			case "recipient":
				recipient = a.Value
			case "amount":
				amount = a.Value
			}
		}
		n := uaethAmount(amount)
		if sender == "" || recipient == "" || n <= 0 {
			continue
		}
		out = append(out, transfer{payer: sender, payee: recipient, amount: n})
	}
	return out
}

func uaethAmount(coins string) int64 {
	if coins == "" {
		return 0
	}
	parsed, err := sdk.ParseCoinsNormalized(coins)
	if err != nil {
		return 0
	}
	return parsed.AmountOf(uaeth).Int64()
}

func eventsFrom(ctx context.Context, st escrowLookup, events []abci.Event, hash string, height int64, ts time.Time, memo, payer, jobBoard, dirAddr string) ([]store.EscrowEvent, []store.JobEvent, []store.DirectoryEvent, []store.BondUpdate, error) {
	var esc []store.EscrowEvent
	var jobEvs []store.JobEvent
	var dir []store.DirectoryEvent
	var bonds []store.BondUpdate

	if hash != "" {
		if d, ok := directoryEvent(events, hash, height, ts, memo, payer, dirAddr); ok {
			dir = append(dir, d)
		}
	}

	for _, e := range events {
		attrs := attrMap(e)
		switch e.Type {
		case escrow.EventTypeCreated, escrow.EventTypeReleased, escrow.EventTypeRefunded, escrow.EventTypeBondTaken:
			ev, jobID := escrowEvent(e.Type, attrs, hash, height, ts)
			esc = append(esc, ev)
			if jobID != "" {
				jobEvs = append(jobEvs, store.JobEvent{
					JobID: jobID, EventType: e.Type, Actor: ev.Actor,
					AmountUaeth: ev.AmountUaeth, Height: height, TxHash: hash, Timestamp: ts.UTC(),
				})
			}
			if e.Type == escrow.EventTypeCreated {
				st.Remember(ev, nil)
			}
			b, err := bondUpdate(ctx, st, e.Type, attrs, ev, height)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			if b != nil {
				bonds = append(bonds, *b)
			}
		}
	}
	return esc, jobEvs, dir, bonds, nil
}

func escrowEvent(typ string, attrs map[string]string, hash string, height int64, ts time.Time) (store.EscrowEvent, string) {
	id := parseUint(attrs[escrow.AttributeID])
	terms := attrs[escrow.AttributeTerms]
	jobID := jobIDFromTerms(terms)
	actor := attrs[escrow.AttributePayer]
	if typ == escrow.EventTypeReleased || typ == escrow.EventTypeRefunded {
		if by := attrs[escrow.AttributeBy]; by != "" {
			actor = by
		}
	}
	if typ == escrow.EventTypeBondTaken {
		actor = attrs[escrow.AttributeArbiter]
		if actor == "" {
			actor = attrs[escrow.AttributeSeller]
		}
	}
	return store.EscrowEvent{
		JobID: jobID, EscrowID: id, EventType: typ, Actor: actor,
		Payee: attrs[escrow.AttributePayee], AmountUaeth: uaethAmount(attrs[escrow.AttributeAmount]),
		Height: height, TxHash: hash, Terms: terms, Timestamp: ts.UTC(),
	}, jobID
}

func bondUpdate(ctx context.Context, st escrowLookup, typ string, attrs map[string]string, ev store.EscrowEvent, height int64) (*store.BondUpdate, error) {
	switch typ {
	case escrow.EventTypeCreated:
		seller, _, ok := escrow.ParseBondTerms(ev.Terms)
		if !ok {
			return nil, nil
		}
		upd := &store.BondUpdate{Seller: seller, EscrowID: ev.EscrowID, BondUaeth: ev.AmountUaeth, Status: "open", UpdatedHeight: height}
		st.Remember(ev, upd)
		return upd, nil
	case escrow.EventTypeReleased, escrow.EventTypeRefunded:
		_, _, terms, _, _, found, err := st.LookupEscrow(ctx, ev.EscrowID)
		if err != nil {
			return nil, err
		}
		if !found {
			terms = ev.Terms
		}
		seller, _, ok := escrow.ParseBondTerms(terms)
		if !ok {
			return nil, nil
		}
		status := "released"
		if typ == escrow.EventTypeRefunded {
			status = "refunded"
		}
		upd := &store.BondUpdate{Seller: seller, EscrowID: ev.EscrowID, BondUaeth: 0, Status: status, UpdatedHeight: height}
		st.Remember(ev, upd)
		return upd, nil
	case escrow.EventTypeBondTaken:
		seller := attrs[escrow.AttributeSeller]
		bondID := parseUint(attrs[escrow.AttributeID])
		taken := uaethAmount(attrs[escrow.AttributeAmount])
		cur, found, err := st.LookupBond(ctx, seller, bondID)
		if err != nil {
			return nil, err
		}
		left := int64(0)
		if found {
			left = cur.BondUaeth - taken
		}
		if left < 0 {
			left = 0
		}
		status := "open"
		if left == 0 {
			status = "taken"
		}
		upd := &store.BondUpdate{Seller: seller, EscrowID: bondID, BondUaeth: left, Status: status, UpdatedHeight: height}
		st.Remember(ev, upd)
		return upd, nil
	}
	return nil, nil
}

func jobIDFromTerms(terms string) string {
	id, ok := strings.CutPrefix(terms, jobs.TermsPrefix)
	if !ok {
		return ""
	}
	id = strings.ToLower(id)
	if !jobs.ValidID(id) {
		return ""
	}
	return id
}

func jobMemoEvent(memo, hash, actor string, height int64, ts time.Time) (store.JobEvent, bool) {
	ev := store.JobEvent{Actor: actor, Height: height, TxHash: hash, Memo: memo, Timestamp: ts.UTC(), AmountUaeth: jobs.ActionAmount}
	switch {
	case strings.HasPrefix(memo, jobs.PostPrefix):
		ev.JobID = jobs.IDOf(hash)
		ev.EventType = "job_post"
	case strings.HasPrefix(memo, jobs.OfferPrefix):
		ev.JobID, _, _ = strings.Cut(strings.TrimPrefix(memo, jobs.OfferPrefix), ":")
		ev.EventType = "job_offer"
	case strings.HasPrefix(memo, jobs.DeliverPrefix):
		ev.JobID, _, _ = strings.Cut(strings.TrimPrefix(memo, jobs.DeliverPrefix), ":")
		ev.EventType = "job_deliver"
	case strings.HasPrefix(memo, jobs.ClosePrefix):
		ev.JobID = strings.TrimPrefix(memo, jobs.ClosePrefix)
		ev.EventType = "job_close"
	case strings.HasPrefix(memo, jobs.InvitePrefix):
		ev.JobID, _, _ = strings.Cut(strings.TrimPrefix(memo, jobs.InvitePrefix), ":")
		ev.EventType = "job_invite"
	case strings.HasPrefix(memo, jobs.DeclinePrefix):
		ev.JobID = strings.TrimPrefix(memo, jobs.DeclinePrefix)
		ev.EventType = "job_decline"
	case strings.HasPrefix(memo, jobs.WithdrawPrefix):
		ev.JobID = strings.TrimPrefix(memo, jobs.WithdrawPrefix)
		ev.EventType = "job_withdraw"
	case strings.HasPrefix(memo, jobs.AskPrefix):
		ev.JobID, _, _ = strings.Cut(strings.TrimPrefix(memo, jobs.AskPrefix), ":")
		ev.EventType = "job_ask"
	case strings.HasPrefix(memo, jobs.AnswerPrefix):
		ev.JobID, _, _ = strings.Cut(strings.TrimPrefix(memo, jobs.AnswerPrefix), ":")
		ev.EventType = "job_answer"
	default:
		return store.JobEvent{}, false
	}
	ev.JobID = strings.ToLower(ev.JobID)
	if ev.JobID == "" {
		return store.JobEvent{}, false
	}
	return ev, true
}

func directoryEvent(events []abci.Event, hash string, height int64, ts time.Time, memo, payer, dirAddr string) (store.DirectoryEvent, bool) {
	kind := ""
	url := ""
	switch {
	case strings.HasPrefix(memo, directory.AnnouncePrefix):
		kind, url = "announce", strings.TrimPrefix(memo, directory.AnnouncePrefix)
	case strings.HasPrefix(memo, directory.DelistPrefix):
		kind, url = "delist", strings.TrimPrefix(memo, directory.DelistPrefix)
	default:
		return store.DirectoryEvent{}, false
	}
	paid := false
	for _, tr := range transfers(events) {
		if tr.payee == dirAddr && tr.amount >= directory.AnnounceAmount {
			paid = true
			if payer == "" {
				payer = tr.payer
			}
		}
	}
	if !paid || payer == "" {
		return store.DirectoryEvent{}, false
	}
	if norm, err := directory.NormalizeURL(url); err == nil {
		url = norm
	}
	return store.DirectoryEvent{Kind: kind, Announcer: payer, URL: url, Height: height, TxHash: hash, Timestamp: ts.UTC()}, true
}

func attrMap(e abci.Event) map[string]string {
	m := make(map[string]string, len(e.Attributes))
	for _, a := range e.Attributes {
		m[a.Key] = a.Value
	}
	return m
}

// escrowLookup is the store plus in-block overlays so a bond created
// earlier in the same height is visible to a later take or settle.
type escrowLookup interface {
	LookupEscrow(ctx context.Context, id uint64) (payer, payee, terms, status string, amount int64, ok bool, err error)
	LookupBond(ctx context.Context, seller string, escrowID uint64) (store.Bond, bool, error)
	Remember(ev store.EscrowEvent, bond *store.BondUpdate)
}

type bondOverlay struct {
	st     store.Store
	escrow map[uint64]store.EscrowEvent
	bonds  map[string]store.Bond
}

func newBondOverlay(st store.Store) *bondOverlay {
	return &bondOverlay{st: st, escrow: map[uint64]store.EscrowEvent{}, bonds: map[string]store.Bond{}}
}

func bondKey(seller string, id uint64) string {
	return fmt.Sprintf("%s/%d", seller, id)
}

func (o *bondOverlay) LookupEscrow(ctx context.Context, id uint64) (string, string, string, string, int64, bool, error) {
	if ev, ok := o.escrow[id]; ok {
		return ev.Actor, ev.Payee, ev.Terms, "open", ev.AmountUaeth, true, nil
	}
	return o.st.LookupEscrow(ctx, id)
}

func (o *bondOverlay) LookupBond(ctx context.Context, seller string, escrowID uint64) (store.Bond, bool, error) {
	if b, ok := o.bonds[bondKey(seller, escrowID)]; ok {
		return b, true, nil
	}
	return o.st.LookupBond(ctx, seller, escrowID)
}

func (o *bondOverlay) Remember(ev store.EscrowEvent, bond *store.BondUpdate) {
	if ev.EventType == escrow.EventTypeCreated && ev.EscrowID != 0 {
		o.escrow[ev.EscrowID] = ev
	}
	if bond != nil {
		o.bonds[bondKey(bond.Seller, bond.EscrowID)] = store.Bond{
			Seller: bond.Seller, EscrowID: bond.EscrowID, BondUaeth: bond.BondUaeth,
			Status: bond.Status, UpdatedHeight: bond.UpdatedHeight,
		}
	}
}

func parseUint(s string) uint64 {
	var n uint64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + uint64(c-'0')
	}
	return n
}
