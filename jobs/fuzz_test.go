package jobs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/wallet"
)

// Fuzz and property tests for what the package derives from untrusted
// memos and escrows. Each target's checks also run without -fuzz, over
// the seeds (go test's own run of a fuzz target) and over a few hundred
// random streams (TestStreamProperties).
//
//	go test ./jobs -run '^$' -fuzz FuzzDerive -fuzztime 5m
//	go test ./jobs -run '^$' -fuzz FuzzInboxAndRecords -fuzztime 5m
//	go test ./jobs -run '^$' -fuzz FuzzLinksNamesAbouts -fuzztime 5m
//	go test ./jobs -run '^$' -fuzz FuzzBondRecords -fuzztime 5m
//	go test ./jobs -run '^$' -fuzz FuzzMemoRoundTrip -fuzztime 5m
//	go test ./jobs -run '^$' -fuzz FuzzDecodeTexts -fuzztime 5m

func FuzzDerive(f *testing.F) {
	for _, b := range streamSeeds() {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		st := newStream(data)
		board := deriveChecked(t, st)
		checkBoard(t, st, board)
		if st.chainLike {
			checkForwardOnly(t, st, board)
		}
	})
}

func FuzzInboxAndRecords(f *testing.F) {
	for i, b := range streamSeeds() {
		f.Add(b, uint64(i)*0x9e3779b97f4a7c15)
	}
	f.Fuzz(func(t *testing.T, data []byte, states uint64) {
		st := newStream(data)
		board := Derive(st.payments, st.escrows)
		checkInboxAndRecords(t, st, board, states)
	})
}

func FuzzLinksNamesAbouts(f *testing.F) {
	for _, b := range streamSeeds() {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		checkLinksNamesAbouts(t, newStream(data))
	})
}

func FuzzBondRecords(f *testing.F) {
	for seed := int64(1); seed <= 8; seed++ {
		f.Add(randomStreamBytes(100+seed, 40*int(seed)))
	}
	f.Add([]byte(nil))
	f.Fuzz(func(t *testing.T, data []byte) {
		s := &src{b: data}
		takes, sellers := fuzzTakes(s)
		checkTakeRecords(t, takes, sellers)
		checkBonds(t, s, takes, sellers)
	})
}

// TestStreamProperties runs the stream targets' checks over random
// streams, so a plain go test covers more than the seeds.
func TestStreamProperties(t *testing.T) {
	n := 400
	if testing.Short() {
		n = 60
	}
	hired, delivered, closed, items := 0, 0, 0, 0
	for seed := int64(0); seed < int64(n); seed++ {
		data := randomStreamBytes(1000+seed, 100+int(seed*37%1900))
		data[0] = byte(seed)
		st := newStream(data)
		board := deriveChecked(t, st)
		checkBoard(t, st, board)
		if st.chainLike {
			checkForwardOnly(t, st, board)
		}
		items += checkInboxAndRecords(t, st, board, uint64(seed)*0x9e3779b97f4a7c15)
		checkLinksNamesAbouts(t, st)
		for _, j := range board {
			switch j.State {
			case StateHired:
				hired++
			case StateDelivered:
				delivered++
			case StateClosed:
				closed++
			}
		}
	}
	// The checks mean little if the streams never get a job past open.
	if hired == 0 || delivered == 0 || closed == 0 || items == 0 {
		t.Fatalf("the random streams reached %d hired, %d delivered and %d closed jobs and %d inbox items: the generator no longer makes whole jobs", hired, delivered, closed, items)
	}
}

// --- Derive ---

func clonePayments(ps []wallet.IncomingPayment) []wallet.IncomingPayment {
	out := slices.Clone(ps)
	for i := range out {
		out[i].Amount = slices.Clone(out[i].Amount)
	}
	return out
}

// deriveChecked derives st's board twice, from the stream and from a
// copy: the same answer both times, and the input left as it was.
func deriveChecked(t *testing.T, st stream) []Job {
	t.Helper()
	payments, escrows := clonePayments(st.payments), slices.Clone(st.escrows)
	board := Derive(st.payments, st.escrows)
	if !reflect.DeepEqual(st.payments, payments) || !reflect.DeepEqual(st.escrows, escrows) {
		t.Fatal("Derive changed its input")
	}
	again := Derive(payments, escrows)
	if !reflect.DeepEqual(board, again) {
		t.Fatalf("Derive gave two boards for one history:\n%s\n%s", asJSON(board), asJSON(again))
	}
	a, err := json.Marshal(board)
	if err != nil {
		t.Fatalf("the board doesn't encode: %v", err)
	}
	if b, _ := json.Marshal(again); !bytes.Equal(a, b) {
		t.Fatal("the board encodes two ways")
	}
	return board
}

func asJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", " ")
	return string(b)
}

// memoIndex finds the payments a board entry claims to come from.
type memoIndex map[string][]wallet.IncomingPayment

func indexPayments(ps []wallet.IncomingPayment) memoIndex {
	ix := memoIndex{}
	for _, p := range ps {
		ix[p.Hash] = append(ix[p.Hash], p)
	}
	return ix
}

// has reports a payment that counts, with this hash, sender, height and
// memo.
func (ix memoIndex) has(hash, from string, height int64, memo string) bool {
	for _, p := range ix[hash] {
		if p.From == from && p.Height == height && p.Memo == memo && counts(p) {
			return true
		}
	}
	return false
}

// hasPrefix is has for a memo known only by how it starts.
func (ix memoIndex) hasPrefix(hash, from string, height int64, prefix string) bool {
	for _, p := range ix[hash] {
		if p.From == from && p.Height == height && strings.HasPrefix(p.Memo, prefix) && counts(p) {
			return true
		}
	}
	return false
}

// checkBoard holds a derived board to its history: every job, offer,
// hire, question, answer, invitation, withdrawal and delivery on it comes
// from a memo or an escrow in the stream, from the account that may send
// it, within the bounds the package states.
func checkBoard(t *testing.T, st stream, board []Job) {
	t.Helper()
	ix := indexPayments(st.payments)
	ids := map[string]bool{}
	for i, j := range board {
		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("job %s: %s\n%s", j.ID, fmt.Sprintf(format, args...), asJSON(j))
		}
		if i > 0 && board[i-1].Height < j.Height {
			fail("listed after an older job (height %d, then %d)", board[i-1].Height, j.Height)
		}
		if !ValidID(j.ID) || ids[j.ID] {
			fail("its id is malformed or on the board twice")
		}
		ids[j.ID] = true
		if j.ID != IDOf(j.TxHash) || !ValidHash(j.SpecHash) || !ix.has(j.TxHash, j.Poster, j.Height, PostMemo(j.SpecHash)) {
			fail("no post memo in the history made it")
		}
		if j.Offers == nil || j.Deliveries == nil {
			fail("offers and deliveries encode as null, not []")
		}
		if max, ok := Referenced(board, j.SpecHash); !ok || max == 0 {
			fail("its spec isn't Referenced")
		}

		// The state, and what each state implies.
		switch j.State {
		case StateOpen:
			if j.Hire != nil || j.ClosedHeight != 0 || len(j.Deliveries) != 0 {
				fail("open with a hire, a close or a delivery")
			}
		case StateClosed:
			if j.Hire != nil || j.ClosedHeight < j.Height || len(j.Deliveries) != 0 {
				fail("closed with a hire or a delivery, or closed before it was posted")
			}
			if !ix.has(closeTx(st, j), j.Poster, j.ClosedHeight, CloseMemo(j.ID)) {
				fail("closed, and its poster sent no close memo at %d", j.ClosedHeight)
			}
		case StateHired:
			if j.Hire == nil || len(j.Deliveries) != 0 || j.ClosedHeight != 0 {
				fail("hired without a hire, with a delivery, or still marked closed")
			}
		case StateDelivered:
			if j.Hire == nil || len(j.Deliveries) == 0 || j.ClosedHeight != 0 {
				fail("delivered without a hire or a delivery, or still marked closed")
			}
		default:
			fail("state %q", j.State)
		}

		// The hire: the first escrow from the poster, to someone else,
		// with exactly the job's terms, made while the job was open.
		checkHire(t, st, j)

		sellers := map[string]bool{}
		for _, o := range j.Offers {
			if sellers[o.Seller] || o.Seller == j.Poster || !ValidPrice(o.Price) || len(o.Note) > MaxNote {
				fail("offer %s: a second from one seller, the poster's own, or a malformed one", o.TxHash)
			}
			sellers[o.Seller] = true
			if !ix.hasPrefix(o.TxHash, o.Seller, o.Height, OfferPrefix+j.ID+":"+o.Price) {
				fail("offer %s: no offer memo in the history made it", o.TxHash)
			}
			if o.Height < j.Height || (j.Hire != nil && o.Height > j.Hire.Height) || (j.ClosedHeight != 0 && o.Height > j.ClosedHeight) {
				fail("offer %s at %d: before the post, after the hire or after the close", o.TxHash, o.Height)
			}
			if o.ArbiterTerms != "" {
				if terms, _ := splitArbiterTerms(ArbitersPrefix + o.ArbiterTerms); terms != o.ArbiterTerms {
					fail("offer %s: arbiter terms %q aren't terms", o.TxHash, o.ArbiterTerms)
				}
				if !ix.hasPrefix(o.TxHash, o.Seller, o.Height, OfferPrefix+j.ID+":"+o.Price+":"+ArbitersPrefix+o.ArbiterTerms) {
					fail("offer %s: its memo doesn't state the arbiter terms %q", o.TxHash, o.ArbiterTerms)
				}
			}
			if o.AcceptsArbiter("") != true || TermsRefuse(o.ArbiterTerms, "") {
				fail("offer %s refuses a hire with no arbiter", o.TxHash)
			}
		}
		if len(j.Offers) > MaxOffers+MaxInvites {
			fail("%d offers kept", len(j.Offers))
		}
		gone := map[string]bool{}
		for _, w := range j.Withdrawals {
			if gone[w.Seller] || sellers[w.Seller] || !ix.has(w.TxHash, w.Seller, w.Height, WithdrawPrefix+j.ID) {
				fail("withdrawal by %s: twice, beside a standing offer, or from no memo", w.Seller)
			}
			gone[w.Seller] = true
			if j.WithdrawalOf(w.Seller) == nil || j.OfferOf(w.Seller) != nil {
				fail("WithdrawalOf and OfferOf disagree with the lists for %s", w.Seller)
			}
		}
		if len(j.Withdrawals) > MaxOffers {
			fail("%d withdrawals kept", len(j.Withdrawals))
		}

		invited := map[string]bool{}
		declines := 0
		for _, in := range j.Invites {
			memo, err := InviteMemo(j.ID, in.Seller)
			if err != nil || invited[in.Seller] || in.Seller == j.Poster || !ix.has(in.TxHash, j.Poster, in.Height, memo) {
				fail("invitation to %s: twice, to the poster, or not the poster's memo", in.Seller)
			}
			invited[in.Seller] = true
			if in.DeclinedHeight != 0 || in.DeclineTx != "" {
				declines++
				if in.DeclinedHeight < in.Height || !ix.has(in.DeclineTx, in.Seller, in.DeclinedHeight, DeclinePrefix+j.ID) {
					fail("decline by %s: before the invitation, or not the invited seller's memo", in.Seller)
				}
			}
			if !j.InvitedSeller(in.Seller) || j.DeclinedBy(in.Seller) != (in.DeclinedHeight != 0) {
				fail("InvitedSeller and DeclinedBy disagree with the list for %s", in.Seller)
			}
		}
		if len(j.Invites) > MaxInvites || j.Declines() != declines {
			fail("%d invitations kept, or Declines() miscounts", len(j.Invites))
		}

		asked, unanswered := map[string]int{}, 0
		qids := map[string]bool{}
		for _, q := range j.Questions {
			asked[q.Asker]++
			if q.Asker == j.Poster || !validQuestionText(q.Text) || q.ID != IDOf(q.TxHash) || !ix.has(q.TxHash, q.Asker, q.Height, AskPrefix+j.ID+":"+q.Text) {
				fail("question %s: the poster's own, malformed, or from no memo", q.ID)
			}
			if q.Height < j.Height || (j.ClosedHeight != 0 && q.Height > j.ClosedHeight) || (j.Hire != nil && q.Height > j.Hire.Height && q.Asker != j.Hire.Seller) {
				fail("question %s at %d: before the post, after the close, or after the hire from someone not hired", q.ID, q.Height)
			}
			if st.chainLike && qids[q.ID] {
				fail("question id %s twice", q.ID)
			}
			qids[q.ID] = true
			if q.AnswerTx == "" {
				unanswered++
				if q.Answer != "" || q.AnswerHeight != 0 {
					fail("question %s: an answer with no transaction", q.ID)
				}
				continue
			}
			if !validQuestionText(q.Answer) || q.AnswerHeight < q.Height || !ix.has(q.AnswerTx, j.Poster, q.AnswerHeight, AnswerPrefix+j.ID+":"+q.ID+":"+q.Answer) {
				fail("answer to %s: not the poster's memo, or before the question", q.ID)
			}
		}
		for who, n := range asked {
			if n > MaxQuestionsEach {
				fail("%d questions kept from %s", n, who)
			}
		}
		if len(j.Questions) > MaxQuestions+MaxInvites*MaxQuestionsEach || j.Unanswered() != unanswered {
			fail("%d questions kept, or Unanswered() miscounts", len(j.Questions))
		}

		for _, d := range j.Deliveries {
			if !ValidHash(d.Hash) || d.Height < j.Hire.Height || !ix.has(d.TxHash, j.Hire.Seller, d.Height, DeliverMemo(j.ID, d.Hash)) {
				fail("delivery %s: not the hired seller's memo, or before the hire", d.TxHash)
			}
			if max, ok := Referenced(board, d.Hash); !ok || max == 0 {
				fail("delivery %s isn't Referenced", d.TxHash)
			}
		}
		if len(j.Deliveries) > MaxDeliveries {
			fail("%d deliveries kept", len(j.Deliveries))
		}
	}
	if _, ok := Referenced(board, Hash([]byte("on no board"))); ok {
		t.Fatal("Referenced found a hash no memo names")
	}
}

// closeTx is the hash of a close memo that could have closed j ("" if
// the history has none).
func closeTx(st stream, j Job) string {
	for _, p := range st.payments {
		if p.Memo == CloseMemo(j.ID) && p.From == j.Poster && p.Height == j.ClosedHeight && counts(p) {
			return p.Hash
		}
	}
	return ""
}

// checkHire holds j's hire to the rule: at most one, and it is the first
// escrow in the history that the poster made for someone else with the
// job's exact terms, at or after the post and not after a close that
// came before it.
func checkHire(t *testing.T, st stream, j Job) {
	t.Helper()
	// The poster's first close at or after the post, as Derive reads it.
	closed := int64(0)
	for _, p := range st.payments {
		if p.Memo == CloseMemo(j.ID) && counts(p) && p.From == j.Poster && p.Height >= j.Height {
			closed = p.Height
			break
		}
	}
	var first *wallet.EscrowCreated
	for i := range st.escrows {
		e := &st.escrows[i]
		if e.Terms == Terms(j.ID) && e.Payer == j.Poster && e.Payee != j.Poster && e.Height >= j.Height && (closed == 0 || e.Height <= closed) {
			first = e
			break
		}
	}
	switch {
	case first == nil && j.Hire != nil:
		t.Fatalf("job %s: hired by an escrow that isn't its poster's, with its terms, while it was open\n%s", j.ID, asJSON(j))
	case first != nil && j.Hire == nil:
		t.Fatalf("job %s: escrow %d hired it and the board shows no hire\n%s", j.ID, first.ID, asJSON(j))
	case first == nil:
		if (closed != 0) != (j.State == StateClosed) {
			t.Fatalf("job %s: state %s, with the poster's close at %d and no hire", j.ID, j.State, closed)
		}
		return
	}
	want := Hire{EscrowID: first.ID, Seller: first.Payee, Amount: first.Amount, Arbiter: first.Arbiter, OnExpiry: onExpiry(first.OnExpiry),
		ExpiresAt: first.ExpiresAt, TxHash: first.TxHash, Height: first.Height}
	if *j.Hire != want {
		t.Fatalf("job %s: its hire is %+v, and the first escrow that could hire it is %+v", j.ID, *j.Hire, want)
	}
	if j.Hire.Seller == j.Poster {
		t.Fatalf("job %s hired its own poster", j.ID)
	}
}

var stateRank = map[string]int{StateOpen: 0, StateClosed: 3, StateHired: 1, StateDelivered: 2}

// checkForwardOnly replays a chain-like history block by block: a job,
// once on the board, stays; its state only moves open -> hired ->
// delivered, or open -> closed and no further; its hire never changes;
// deliveries and questions are only added; and once it has left open,
// its offers, invitations and withdrawals are settled for good.
func checkForwardOnly(t *testing.T, st stream, full []Job) {
	t.Helper()
	seen := map[int64]bool{}
	var heights []int64
	for _, p := range st.payments {
		if !seen[p.Height] {
			seen[p.Height] = true
			heights = append(heights, p.Height)
		}
	}
	for _, e := range st.escrows {
		if !seen[e.Height] {
			seen[e.Height] = true
			heights = append(heights, e.Height)
		}
	}
	if len(heights) == 0 {
		return
	}
	sort.Slice(heights, func(a, b int) bool { return heights[a] < heights[b] })
	// At most 16 cuts, spread over the history; always the last block.
	cuts := heights
	if len(heights) > 16 {
		cuts = nil
		for i := 1; i <= 16; i++ {
			cuts = append(cuts, heights[i*len(heights)/16-1])
		}
	}
	prev := map[string]Job{}
	var board []Job
	for _, h := range cuts {
		np := sort.Search(len(st.payments), func(i int) bool { return st.payments[i].Height > h })
		ne := sort.Search(len(st.escrows), func(i int) bool { return st.escrows[i].Height > h })
		board = Derive(st.payments[:np], st.escrows[:ne])
		cur := map[string]Job{}
		for _, j := range board {
			cur[j.ID] = j
		}
		for id, was := range prev {
			now, ok := cur[id]
			fail := func(format string, args ...any) {
				t.Helper()
				t.Fatalf("job %s by block %d: %s\nbefore: %s\nafter: %s", id, h, fmt.Sprintf(format, args...), asJSON(was), asJSON(now))
			}
			if !ok {
				fail("left the board")
			}
			if was.Poster != now.Poster || was.SpecHash != now.SpecHash || was.TxHash != now.TxHash || was.Height != now.Height {
				fail("its post changed")
			}
			if stateRank[now.State] < stateRank[was.State] || (was.State == StateClosed && now.State != StateClosed) ||
				(now.State == StateClosed && was.State != StateOpen && was.State != StateClosed) {
				fail("state went %s -> %s", was.State, now.State)
			}
			if was.Hire != nil && (now.Hire == nil || *was.Hire != *now.Hire) {
				fail("its hire changed")
			}
			if len(now.Deliveries) < len(was.Deliveries) || !reflect.DeepEqual(now.Deliveries[:len(was.Deliveries)], was.Deliveries) {
				fail("a delivery was lost or changed")
			}
			if len(now.Questions) < len(was.Questions) {
				fail("a question was lost")
			}
			for i, q := range was.Questions {
				if n := now.Questions[i]; n.ID != q.ID || n.Asker != q.Asker || n.Text != q.Text || n.TxHash != q.TxHash {
					fail("question %s changed", q.ID)
				}
				if q.AnswerTx != "" && now.Questions[i].AnswerTx == "" {
					fail("question %s lost its answer", q.ID)
				}
			}
			if was.State != StateOpen {
				if !reflect.DeepEqual(was.Offers, now.Offers) || !reflect.DeepEqual(was.Invites, now.Invites) ||
					!reflect.DeepEqual(was.Withdrawals, now.Withdrawals) || was.ClosedHeight != now.ClosedHeight {
					fail("offers, invitations or withdrawals changed after it left open")
				}
			}
		}
		prev = cur
	}
	if !reflect.DeepEqual(board, full) {
		t.Fatal("the history replayed to its last block isn't the board")
	}
}

// --- Inbox and the records ---

// fuzzStates is an EscrowStateFunc drawn from seed: each escrow is open,
// unknown, unreadable, or settled by the poster, the seller, the arbiter,
// a stranger or its deadline. It answers the same for the same hire, and
// records which hires it was asked about.
type fuzzStates struct {
	seed    uint64
	posters map[uint64]string // escrow id -> the job's poster
	asked   []Hire
}

func (f *fuzzStates) state(h Hire) (EscrowState, error) {
	f.asked = append(f.asked, h)
	return f.peek(h)
}

func (f *fuzzStates) peek(h Hire) (EscrowState, error) {
	x := (h.EscrowID + 1) * (f.seed | 1)
	x ^= x >> 29
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 32
	by := []string{f.posters[h.EscrowID], h.Seller, h.Arbiter, "expiry", "aether1stranger", ""}[(x>>8)%6]
	switch x % 8 {
	case 0, 1:
		return EscrowState{Status: EscrowOpen}, nil
	case 2:
		return EscrowState{Status: EscrowUnknown}, nil
	case 3:
		return EscrowState{}, errors.New("the node didn't answer")
	case 4, 5:
		return EscrowState{Status: EscrowReleased, By: by, TxHash: "R"}, nil
	}
	return EscrowState{Status: EscrowRefunded, By: by, TxHash: "F"}, nil
}

// unsettled is how both Inbox and the records read a hire that is open,
// unknown or unreadable.
func (f *fuzzStates) unsettled(h Hire) bool {
	st, err := f.peek(h)
	return err != nil || st.Status == EscrowOpen || st.Status == EscrowUnknown
}

var inboxActs = map[string]bool{InboxRelease: true, InboxDeliver: true, InboxHire: true, InboxAnswer: true, InboxAnswered: true, InboxInvited: true, InboxMatching: true}

// checkInboxAndRecords holds every account's inbox and records to the
// board they were read from, and to each other. It returns how many
// inbox items it checked.
func checkInboxAndRecords(t *testing.T, st stream, board []Job, seed uint64) int {
	t.Helper()
	fs := &fuzzStates{seed: seed, posters: map[uint64]string{}}
	byID := map[string]Job{}
	asSeller, asPoster, asArbiter, posted := map[string][]Job{}, map[string][]Job{}, map[string][]Job{}, map[string]int{}
	for _, j := range board {
		byID[j.ID] = j
		posted[j.Poster]++
		if j.Hire != nil {
			fs.posters[j.Hire.EscrowID] = j.Poster
			asSeller[j.Hire.Seller] = append(asSeller[j.Hire.Seller], j)
			asPoster[j.Poster] = append(asPoster[j.Poster], j)
			if j.Hire.Arbiter != "" {
				asArbiter[j.Hire.Arbiter] = append(asArbiter[j.Hire.Arbiter], j)
			}
		}
	}
	if got := Inbox(board, "", fs.state); len(got) != 0 || got == nil || len(fs.asked) != 0 {
		t.Fatal("an inbox for nobody lists something, is null, or read an escrow")
	}

	items := 0
	accounts := append([]string{"aether1nobodyatall"}, st.accounts...)
	for _, self := range accounts {
		if self == "" {
			continue
		}
		fs.asked = nil
		inbox := Inbox(board, self, fs.state)
		for _, h := range fs.asked {
			party := false
			for _, j := range board {
				if j.Hire != nil && *j.Hire == h && (j.Poster == self || j.Hire.Seller == self) {
					party = true
					break
				}
			}
			if !party {
				t.Fatalf("%s's inbox read escrow %d, a hire it isn't a party to", self, h.EscrowID)
			}
		}
		if again := Inbox(board, self, fs.state); !reflect.DeepEqual(inbox, again) {
			t.Fatalf("%s's inbox read twice differs", self)
		}
		sorted := slices.Clone(inbox)
		SortInbox(sorted)
		if !reflect.DeepEqual(sorted, inbox) {
			t.Fatalf("%s's inbox isn't in SortInbox's order\n%s", self, asJSON(inbox))
		}
		kinds := map[string]map[string]InboxItem{} // job -> kind -> item
		for _, it := range inbox {
			items++
			j, ok := byID[it.JobID]
			fail := func(format string, args ...any) {
				t.Helper()
				t.Fatalf("%s's inbox, %s on job %s: %s\n%s\n%s", self, it.Kind, it.JobID, fmt.Sprintf(format, args...), asJSON(it), asJSON(j))
			}
			if !ok {
				fail("the board has no such job")
			}
			if kinds[it.JobID] == nil {
				kinds[it.JobID] = map[string]InboxItem{}
			}
			if _, dup := kinds[it.JobID][it.Kind]; dup {
				fail("listed twice")
			}
			kinds[it.JobID][it.Kind] = it
			if it.Act != inboxActs[it.Kind] || it.Height != j.Height {
				fail("act or height is wrong")
			}
			if j.State == StateClosed {
				fail("the job is closed")
			}
			hireOpen := j.Hire != nil && fs.unsettled(*j.Hire)
			escrowSaid := func() {
				t.Helper()
				if it.EscrowID != j.Hire.EscrowID || it.ExpiresAt != unixUTC(j.Hire.ExpiresAt) || (it.Escrow != EscrowOpen && it.Escrow != EscrowUnknown) {
					fail("the escrow it names isn't the hire's, open")
				}
			}
			switch it.Kind {
			case InboxRelease:
				if j.Poster != self || j.State != StateDelivered || !hireOpen {
					fail("not the poster's delivered, unsettled hire")
				}
				escrowSaid()
			case InboxAwaitingDelivery:
				if j.Poster != self || j.State != StateHired || !hireOpen {
					fail("not the poster's undelivered, unsettled hire")
				}
				escrowSaid()
			case InboxHire, InboxAwaitingOffers:
				if j.Poster != self || j.State != StateOpen || (len(j.Offers) > 0) != (it.Kind == InboxHire) || it.Offers != len(j.Offers) || it.Declines != j.Declines() {
					fail("not the poster's open job with these offers")
				}
			case InboxAnswer:
				if j.Poster != self || it.Questions != j.Unanswered() || it.Questions == 0 || (j.State != StateOpen && !hireOpen) {
					fail("not the poster's live job with unanswered questions")
				}
			case InboxDeliver, InboxAwaitingPayment:
				if j.Hire == nil || j.Hire.Seller != self || j.Poster == self || !hireOpen || (len(j.Deliveries) > 0) != (it.Kind == InboxAwaitingPayment) {
					fail("not the hired seller's unsettled hire")
				}
				escrowSaid()
			case InboxOffered:
				if j.State != StateOpen || j.OfferOf(self) == nil || j.Poster == self {
					fail("no standing offer on an open job")
				}
			case InboxInvited:
				if j.State != StateOpen || !j.InvitedSeller(self) || j.DeclinedBy(self) || j.OfferOf(self) != nil || j.Poster == self {
					fail("not an open invitation")
				}
			case InboxAnswered:
				mine, newest := 0, false
				for _, q := range j.Questions {
					if q.Asker == self && q.AnswerTx != "" {
						mine++
						newest = newest || q.AnswerTx == it.AnswerTx
					}
				}
				// (Heights below zero, which no chain gives, leave the
				// newest answer unnamed.)
				if j.Poster == self || it.Answers == 0 || it.Answers > mine || (it.AnswerTx != "" && !newest) || (it.AnswerTx == "" && st.chainLike) {
					fail("no such answers to its questions")
				}
			default:
				fail("a kind Inbox doesn't list")
			}
		}
		// Nothing owed is missing: every open job self posted, and every
		// unsettled hire it is a party to, is listed exactly once.
		poster, seller := 0, 0
		for _, j := range board {
			k := kinds[j.ID]
			_, a := k[InboxHire]
			_, b := k[InboxAwaitingOffers]
			_, c := k[InboxRelease]
			_, d := k[InboxAwaitingDelivery]
			_, e := k[InboxDeliver]
			_, f := k[InboxAwaitingPayment]
			unsettled := j.Hire != nil && fs.unsettled(*j.Hire)
			switch {
			case j.Poster == self && j.State == StateOpen:
				if a == b || c || d || e || f {
					t.Fatalf("%s's open job %s should be listed once, as hire or awaiting_offers\n%s", self, j.ID, asJSON(inbox))
				}
			case j.Poster == self && j.Hire != nil:
				if (c || d) != unsettled || (c && d) || a || b || e || f {
					t.Fatalf("%s's hire on job %s (unsettled: %v) is listed wrong\n%s", self, j.ID, unsettled, asJSON(inbox))
				}
				if unsettled {
					poster++
				}
			case j.Hire != nil && j.Hire.Seller == self:
				if (e || f) != unsettled || (e && f) || a || b || c || d {
					t.Fatalf("%s's job %s as hired seller (unsettled: %v) is listed wrong\n%s", self, j.ID, unsettled, asJSON(inbox))
				}
				if unsettled {
					seller++
				}
			default:
				if a || b || c || d || e || f {
					t.Fatalf("%s has no part in job %s's money and its inbox lists it\n%s", self, j.ID, asJSON(inbox))
				}
			}
			if (j.State == StateClosed || (j.Hire != nil && !unsettled && (j.Poster == self || j.Hire.Seller == self))) && len(k) != 0 {
				t.Fatalf("%s's inbox lists job %s, which is closed or settled\n%s", self, j.ID, asJSON(inbox))
			}
		}

		// The records, and where they must agree with the inbox.
		sr := SellerRecordOf(board, self, fs.peek)
		if sr.Hires != min(len(asSeller[self]), RecordWindow) || sr.ReleasedByBuyer+sr.ReleasedByArbiter+sr.PaidByDeadline+sr.Refunded+sr.Open != sr.Hires ||
			sr.Delivered > sr.Hires || sr.PaidUndelivered > sr.PaidByDeadline || sr.MedianDeliveryBlocks > sr.SlowestDeliveryBlocks || sr.MedianDeliveryBlocks < 0 ||
			(sr.Delivered == 0 && sr.SlowestDeliveryBlocks != 0) {
			t.Fatalf("%s's seller record doesn't add up over %d hires: %+v", self, len(asSeller[self]), sr)
		}
		if len(asSeller[self]) <= RecordWindow {
			delivered := 0
			for _, j := range asSeller[self] {
				if len(j.Deliveries) > 0 {
					delivered++
				}
			}
			if sr.Delivered != delivered || sr.Open != seller {
				t.Fatalf("%s's seller record says %d delivered and %d open; the board has %d delivered and its inbox %d unsettled hires", self, sr.Delivered, sr.Open, delivered, seller)
			}
		}
		br := BuyerRecordOf(board, self, fs.peek)
		if br.Posted != posted[self] || br.Hires != min(len(asPoster[self]), RecordWindow) ||
			br.Released+br.LeftToDeadline+br.RefundedByDefault+br.Arbitrated+br.Open > br.Hires {
			t.Fatalf("%s's buyer record doesn't add up over %d posts and %d hires: %+v", self, posted[self], len(asPoster[self]), br)
		}
		if len(asPoster[self]) <= RecordWindow && br.Open != poster {
			t.Fatalf("%s's buyer record says %d open; its inbox has %d unsettled hires", self, br.Open, poster)
		}
		ar := ArbiterRecordOf(board, self, fs.peek)
		if ar.Named != min(len(asArbiter[self]), RecordWindow) || ar.Ruled+ar.SettledOtherwise+ar.Open != ar.Named ||
			ar.ReleasedToSeller+ar.RefundedToBuyer != ar.Ruled || ar.RefundedDelivered+ar.RefundedUndelivered != ar.RefundedToBuyer ||
			ar.RefundedPaidSellers > ar.RefundedDelivered || ar.ReleasedUndelivered > ar.ReleasedToSeller ||
			ar.TopPosterHires > ar.Named || ar.Posters > ar.Named || ar.Sellers > ar.Named || ar.SellersPaid > ar.Sellers || ar.OwnHires > ar.Named ||
			(ar.Named > 0) != (ar.Posters > 0 && ar.Sellers > 0 && ar.TopPosterHires > 0) {
			t.Fatalf("%s's arbiter record doesn't add up over %d hires: %+v", self, len(asArbiter[self]), ar)
		}
		codes := map[string]bool{}
		for _, w := range ArbiterWarnings(ar) {
			if codes[w.Code] || w.Message == "" {
				t.Fatalf("%s's arbiter warnings repeat %s or say nothing", self, w.Code)
			}
			codes[w.Code] = true
		}
		if codes[WarnArbiterOwnHires] != (ar.OwnHires > 0) {
			t.Fatalf("%s's arbiter record has %d own hires and the warning doesn't follow", self, ar.OwnHires)
		}

		// Matching never suggests a job the inbox already lists for self,
		// its own, or one that isn't open.
		match := Matching(board, self, []string{"work"}, func(Job) (JobText, bool) { return JobText{Title: "some work"}, true }, 5)
		if len(match) > 5 {
			t.Fatalf("Matching listed %d over its limit", len(match))
		}
		for i, it := range match {
			j := byID[it.JobID]
			if j.State != StateOpen || j.Poster == self || j.OfferOf(self) != nil || j.InvitedSeller(self) || it.Kind != InboxMatching || !it.Act ||
				(i > 0 && match[i-1].Height < it.Height) {
				t.Fatalf("Matching suggested job %s to %s\n%s", it.JobID, self, asJSON(j))
			}
		}
	}
	if (ArbiterRecordOf(board, "", fs.peek) != ArbiterRecord{}) {
		t.Fatal("a record for no arbiter isn't empty")
	}

	// A hire's checks: no panic, and CheckArbiterHire never passes a hire
	// CheckHire refuses.
	for _, j := range board {
		if j.Hire == nil {
			continue
		}
		amount := sdkmath.NewInt(1_000_000)
		plain := CheckHire(board, j.ID, j.Hire.EscrowID, j.Hire.Seller, amount)
		named := CheckArbiterHire(board, j.ID, j.Hire.EscrowID, j.Hire.Seller, amount, j.Hire.Arbiter)
		if len(plain) > 0 && !reflect.DeepEqual(plain, named) {
			t.Fatalf("job %s: CheckHire says %v and CheckArbiterHire %v", j.ID, plain, named)
		}
		if len(plain) == 0 {
			o := j.OfferOf(j.Hire.Seller)
			if o == nil {
				t.Fatalf("job %s: CheckHire passed a hire of a seller with no offer", j.ID)
			}
			if price, err := wallet.ParseAmount(o.Price); err != nil || amount.GT(price) {
				t.Fatalf("job %s: CheckHire passed a hire above the offer %q", j.ID, o.Price)
			}
			if len(named) == 0 && !o.AcceptsArbiter(j.Hire.Arbiter) {
				t.Fatalf("job %s: CheckArbiterHire passed an arbiter the offer's terms %q refuse", j.ID, o.ArbiterTerms)
			}
		}
		if got := CheckHire(board, j.ID, j.Hire.EscrowID+1_000_000, j.Hire.Seller, amount); len(got) != 1 || got[0].Code != HireNotTheHire {
			t.Fatalf("job %s: CheckHire took another escrow for its hire: %v", j.ID, got)
		}
	}
	return items
}

// --- Links, names, abouts, presences ---

func checkLinksNamesAbouts(t *testing.T, st stream) {
	t.Helper()
	ix := indexPayments(st.payments)
	before := clonePayments(st.payments)
	links, names, abouts, presences := Links(st.payments), Names(st.payments), Abouts(st.payments), Presences(st.payments)
	if !reflect.DeepEqual(before, st.payments) {
		t.Fatal("reading links, names, abouts or presences changed the payments")
	}
	if !reflect.DeepEqual(links, Links(before)) || !reflect.DeepEqual(names, Names(before)) || !reflect.DeepEqual(abouts, Abouts(before)) || !reflect.DeepEqual(presences, Presences(before)) {
		t.Fatal("links, names, abouts or presences read twice differ")
	}

	for acct, ls := range links {
		if len(ls) == 0 {
			t.Fatalf("%s is listed with no links", acct)
		}
		for i, l := range ls {
			if l.Account != acct || l.AgentID == LinkNone || (i > 0 && ls[i-1].ChainID >= l.ChainID) || !ix.has(l.TxHash, acct, l.Height, LinkMemo(l.ChainID, l.AgentID)) {
				t.Fatalf("%s's link %+v: out of order, a removal, or from no memo of its own", acct, l)
			}
			if got, ok := LinkOn(links, acct, l.ChainID); !ok || got != l {
				t.Fatalf("LinkOn(%s, %d) = %+v, %v", acct, l.ChainID, got, ok)
			}
			if c, a, ok := ParseLink(LinkMemo(l.ChainID, l.AgentID)); !ok || c != l.ChainID || a != l.AgentID {
				t.Fatalf("link %+v doesn't parse back", l)
			}
		}
	}
	for acct, n := range names {
		if n.Account != acct || !ValidName(n.Name) || !ix.has(n.TxHash, acct, n.Height, NameMemo(n.Name)) {
			t.Fatalf("%s's name %+v: invalid, or from no memo of its own", acct, n)
		}
		claimants := ClaimantsOf(names, n.Name)
		if n.Claimants != len(claimants) || n.Claimants < 1 {
			t.Fatalf("%s's name %q: %d claimants, and ClaimantsOf lists %d", acct, n.Name, n.Claimants, len(claimants))
		}
		for i, c := range claimants {
			if !strings.EqualFold(c.Name, n.Name) || (i > 0 && (claimants[i-1].Height > c.Height || (claimants[i-1].Height == c.Height && claimants[i-1].Account >= c.Account))) {
				t.Fatalf("ClaimantsOf(%q) is out of order or lists another name: %+v", n.Name, claimants)
			}
		}
		if n.FirstClaimedBy == "" {
			// (A sender with no address, which no chain gives, can be
			// the first claimant: only then is a height left behind.)
			if n.FirstClaimedAt != 0 && st.chainLike {
				t.Fatalf("%s's name %+v has a first height and no first claimant", acct, n)
			}
			continue
		}
		earlier := false
		for _, p := range st.payments {
			if name, ok := ParseName(p.Memo); ok && counts(p) && p.From == n.FirstClaimedBy && p.Height == n.FirstClaimedAt && strings.EqualFold(name, n.Name) {
				earlier = true
				break
			}
		}
		if n.FirstClaimedBy == acct || !earlier || n.FirstClaimedAt > n.Height {
			t.Fatalf("%s's name %+v: nobody else claimed it first at that height", acct, n)
		}
	}
	for acct, a := range abouts {
		if a.Account != acct || !ValidHash(a.Hash) || !ix.has(a.TxHash, acct, a.Height, AboutMemo(a.Hash)) {
			t.Fatalf("%s's about %+v: from no memo of its own", acct, a)
		}
	}

	// Presences count every board memo that counts, by its sender.
	memos, first := map[string]int{}, map[string]int64{}
	for _, p := range st.payments {
		if counts(p) && boardMemo(p.Memo) {
			if memos[p.From] == 0 || p.Height < first[p.From] {
				first[p.From] = p.Height
			}
			memos[p.From]++
		}
	}
	if len(presences) != len(memos) {
		t.Fatalf("%d accounts have a presence and %d sent a board memo", len(presences), len(memos))
	}
	for acct, pr := range presences {
		if pr.Memos != memos[acct] || pr.FirstHeight != first[acct] || !ix.hasPrefix(pr.FirstTx, acct, pr.FirstHeight, "") {
			t.Fatalf("%s's presence %+v: the history has %d memos from height %d", acct, pr, memos[acct], first[acct])
		}
	}

	if !st.chainLike {
		return
	}
	// In a chain's order the latest memo that counts wins, and a removal
	// leaves nothing.
	type chainKey struct {
		acct  string
		chain uint64
	}
	wantLinks, lastLink := map[chainKey]Link{}, map[chainKey]string{}
	wantNames, wantAbouts := map[string]string{}, map[string]string{}
	for _, p := range st.payments {
		if !counts(p) {
			continue
		}
		if chain, agent, ok := ParseLink(p.Memo); ok {
			k := chainKey{p.From, chain}
			lastLink[k] = p.Hash
			if agent == LinkNone {
				delete(wantLinks, k)
			} else {
				wantLinks[k] = Link{Account: p.From, ChainID: chain, AgentID: agent, TxHash: p.Hash, Height: p.Height}
			}
		}
		if name, ok := ParseName(p.Memo); ok {
			if name == NameNone {
				delete(wantNames, p.From)
			} else {
				wantNames[p.From] = p.Hash
			}
		}
		if hash, ok := ParseAbout(p.Memo); ok {
			if hash == AboutNone {
				delete(wantAbouts, p.From)
			} else {
				wantAbouts[p.From] = p.Hash
			}
		}
	}
	n := 0
	for _, ls := range links {
		n += len(ls)
	}
	if n != len(wantLinks) {
		t.Fatalf("%d links, and the history's latest memos leave %d", n, len(wantLinks))
	}
	for k, want := range wantLinks {
		if got, ok := LinkOn(links, k.acct, k.chain); !ok || got != want {
			t.Fatalf("%s's link on %d is %+v (%v); its latest memo says %+v", k.acct, k.chain, got, ok, want)
		}
	}
	for k, want := range lastLink {
		if got := LastLinkMemo(st.payments, k.acct, k.chain); got != want {
			t.Fatalf("LastLinkMemo(%s, %d) = %s; the history's last is %s", k.acct, k.chain, got, want)
		}
	}
	if len(names) != len(wantNames) || len(abouts) != len(wantAbouts) {
		t.Fatalf("%d names and %d abouts; the history's latest memos leave %d and %d", len(names), len(abouts), len(wantNames), len(wantAbouts))
	}
	for acct, tx := range wantNames {
		if names[acct].TxHash != tx {
			t.Fatalf("%s's name comes from %s; its latest name memo is %s", acct, names[acct].TxHash, tx)
		}
	}
	for acct, tx := range wantAbouts {
		if abouts[acct].TxHash != tx {
			t.Fatalf("%s's about comes from %s; its latest about memo is %s", acct, abouts[acct].TxHash, tx)
		}
	}
	// Whoever holds a name without a FirstClaimedBy was first to it: no
	// other account's claim of it is at a lower height than all of its own.
	for acct, n := range names {
		if n.FirstClaimedBy != "" {
			continue
		}
		own, other := int64(-1), int64(-1)
		for _, p := range st.payments {
			name, ok := ParseName(p.Memo)
			if !ok || !counts(p) || !strings.EqualFold(name, n.Name) {
				continue
			}
			if p.From == acct && own < 0 {
				own = p.Height
			} else if p.From != acct && other < 0 {
				other = p.Height
			}
		}
		if other >= 0 && other < own {
			t.Fatalf("%s's name %q shows no earlier claimant, and another account claimed it at %d, before %d", acct, n.Name, other, own)
		}
	}
}

// --- Bonds and bond takes ---

// fuzzTakes reads bond takes from s: escrow_bond_taken events as a node
// reports them, among a few sellers, with amounts a chain could hold and
// some that aren't amounts at all.
func fuzzTakes(s *src) ([]wallet.BondTake, []string) {
	sellers := []string{fuzzAddr(0), fuzzAddr(1), fuzzAddr(2), fuzzAddr(3)}
	n := s.n(90)
	takes := make([]wallet.BondTake, 0, n)
	for i := 0; i < n && !s.done(); i++ {
		t := wallet.BondTake{BondID: uint64(s.n(6)), HireID: uint64(s.n(8)), Seller: sellers[s.n(len(sellers))], Buyer: fuzzAddr(10 + s.n(4)),
			Arbiter: fuzzAddr(20 + s.n(2)), TxHash: fmt.Sprintf("T%d", i), Height: int64(s.n(40))}
		v := uint64(s.byte())<<32 | uint64(s.byte())<<16 | uint64(s.byte())
		switch s.n(10) {
		case 0:
			t.Amount = ""
		case 1:
			t.Amount = "not coins"
		case 2:
			t.Amount = fmt.Sprintf("%dibc/ABC", v+1) // another coin: no uaeth taken
		case 3:
			t.Amount = fmt.Sprintf("%dibc/ABC,%duaeth", v+1, v+1)
		default:
			t.Amount = fmt.Sprintf("%duaeth", v)
		}
		takes = append(takes, t)
	}
	return takes, append(sellers, "aether1nobodyatall", "")
}

// takeUaeth is the uaeth in a take's amount, read the simple way.
func takeUaeth(t wallet.BondTake) sdkmath.Int {
	for _, part := range strings.Split(t.Amount, ",") {
		if num, ok := strings.CutSuffix(part, "uaeth"); ok {
			if n, ok := sdkmath.NewIntFromString(num); ok {
				return n
			}
		}
	}
	return sdkmath.ZeroInt()
}

// checkTakeRecords holds each seller's take record to the events it was
// summed from: every take counted once, under its own seller, and the
// totals the events' own.
func checkTakeRecords(t *testing.T, takes []wallet.BondTake, sellers []string) {
	t.Helper()
	before := slices.Clone(takes)
	all := BondTakesFor(takes, sellers)
	times := 0
	for _, seller := range sellers {
		rec := BondTakeRecordOf(takes, seller)
		var mine []wallet.BondTake
		total := sdkmath.ZeroInt()
		hires, buyers, last := map[uint64]bool{}, map[string]bool{}, int64(0)
		for i, tk := range takes {
			if tk.Seller != seller {
				continue
			}
			mine = append(mine, tk)
			total = total.Add(takeUaeth(tk))
			hires[tk.HireID], buyers[tk.Buyer] = true, true
			if i == 0 || len(mine) == 1 || tk.Height > last {
				last = tk.Height
			}
		}
		if (rec == nil) != (len(mine) == 0) || (all[seller] == nil) != (rec == nil) {
			t.Fatalf("%q has %d takes; its record is %v and BondTakesFor's %v", seller, len(mine), rec, all[seller])
		}
		if rec == nil {
			continue
		}
		times += rec.Times
		if !reflect.DeepEqual(rec, all[seller]) {
			t.Fatalf("%q: BondTakeRecordOf and BondTakesFor differ", seller)
		}
		if rec.Times != len(mine) || rec.Hires != len(hires) || rec.Buyers != len(buyers) || rec.LastAt != last ||
			rec.Uaeth != total.String() || rec.Taken != wallet.FormatAeth(total)+" AETH" || rec.Note != BondTakeNote {
			t.Fatalf("%q's record %+v doesn't add up to its %d takes: %s uaeth over %d hires and %d buyers, the last at %d",
				seller, rec, len(mine), total, len(hires), len(buyers), last)
		}
		if len(rec.Takes) != min(len(mine), MaxBondTakesListed) {
			t.Fatalf("%q's record lists %d of %d takes", seller, len(rec.Takes), len(mine))
		}
		// The listed takes are the newest, newest first, each one of the
		// events (and no event twice).
		left := slices.Clone(mine)
		for i, tk := range rec.Takes {
			if i > 0 && rec.Takes[i-1].Height < tk.Height {
				t.Fatalf("%q's takes aren't newest first", seller)
			}
			at := -1
			for k, m := range left {
				if m == tk {
					at = k
					break
				}
			}
			if at < 0 {
				t.Fatalf("%q's record lists a take no event gave: %+v", seller, tk)
			}
			left = append(left[:at], left[at+1:]...)
		}
		for _, m := range left {
			if len(rec.Takes) > 0 && m.Height > rec.Takes[len(rec.Takes)-1].Height {
				t.Fatalf("%q's record left out a newer take: %+v", seller, m)
			}
		}
		sb := SellerBondsOf(nil, rec)
		if sb.Status != SellerNoBond || sb.Takes != rec.Times || sb.TakenUaeth != rec.Uaeth || sb.LastTakeAt != rec.LastAt {
			t.Fatalf("%q's seller summary %+v doesn't carry its takes", seller, sb)
		}
	}
	listed := 0
	for _, tk := range takes {
		for _, s := range sellers {
			if tk.Seller == s {
				listed++
				break
			}
		}
	}
	if times != listed {
		t.Fatalf("the records count %d takes and the events are %d", times, listed)
	}
	if !reflect.DeepEqual(before, takes) {
		t.Fatal("reading the records changed the takes")
	}
}

// checkBonds reads bonds for the same sellers from escrows drawn from s:
// real bonds, and everything shaped nearly like one.
func checkBonds(t *testing.T, s *src, takes []wallet.BondTake, sellers []string) {
	t.Helper()
	now := time.Unix(1_800_000_000, 0)
	var escrows []wallet.EscrowCreated
	type heldState struct {
		uaeth int64
		open  bool
	}
	held := map[uint64]heldState{}
	for i, n := 0, s.n(40); i < n && !s.done(); i++ {
		seller := sellers[s.n(4)]
		e := wallet.EscrowCreated{ID: uint64(i + 1), Payer: seller, Payee: Address(), Amount: fmt.Sprintf("%duaeth", 1+s.n(200)*10_000),
			ExpiresAt: now.Unix() + int64(s.n(60)-10)*3600, OnExpiry: "ON_EXPIRY_REFUND", Terms: BondTerms(seller), TxHash: fmt.Sprintf("B%d", i), Height: int64(i)}
		switch s.n(4) {
		case 1:
			e.Terms = BondTerms(seller, fuzzAddr(20))
		case 2:
			e.Terms = BondTerms(seller, fuzzAddr(20), fuzzAddr(21))
		}
		switch s.n(16) { // the ways an escrow with bond terms isn't a bond
		case 0:
			e.Payer = sellers[(s.n(4)+1)%4]
		case 1:
			e.Payee = fuzzAddr(30)
		case 2:
			e.Arbiter = fuzzAddr(20)
		case 3:
			e.OnExpiry = "ON_EXPIRY_RELEASE"
		case 4:
			e.Amount = "5ibc/ABC"
		case 5:
			e.Terms = BondTerms(seller, seller)
		case 6:
			e.Terms = Terms("0123456789abcdef")
		}
		held[e.ID] = heldState{uaeth: int64(s.n(3)) * int64(1+s.n(100)) * 10_000, open: s.n(5) != 0}
		escrows = append(escrows, e)
	}
	look := func(id uint64) (sdk.Coins, bool, error) {
		h := held[id]
		return sdk.NewCoins(sdk.NewInt64Coin("uaeth", h.uaeth)), h.open, nil
	}
	byID := map[uint64]wallet.EscrowCreated{}
	for _, e := range escrows {
		byID[e.ID] = e
	}
	all, err := SellerBondsFor(escrows, takes, sellers, now, look)
	if err != nil || len(all) != len(sellers) {
		t.Fatalf("SellerBondsFor: %v, %d of %d sellers", err, len(all), len(sellers))
	}
	for _, seller := range sellers {
		bonds, err := BondsOf(escrows, seller, now, look)
		if err != nil {
			t.Fatal(err)
		}
		total, covered := sdkmath.ZeroInt(), sdkmath.ZeroInt()
		want := 0
		for _, e := range escrows {
			if e.Payer == seller && IsBond(e) && e.ExpiresAt > now.Unix() && held[e.ID].open && held[e.ID].uaeth > 0 {
				want++
			}
		}
		for i, b := range bonds {
			e, h := byID[b.EscrowID], held[b.EscrowID]
			if e.Payer != seller || !IsBond(e) || e.Payee != Address() || e.Arbiter != "" || b.UnlocksAt != e.ExpiresAt || b.UnlocksAt <= now.Unix() ||
				!h.open || h.uaeth <= 0 || b.Uaeth != fmt.Sprint(h.uaeth) || !reflect.DeepEqual(b.Arbiters, BondArbiters(e)) || len(b.Arbiters) > MaxBondArbiters ||
				(i > 0 && bonds[i-1].UnlocksAt > b.UnlocksAt) {
				t.Fatalf("%q's bond %+v isn't its own open bond from escrow %+v holding %+v", seller, b, e, h)
			}
			total = total.AddRaw(h.uaeth)
			if len(b.Arbiters) > 0 {
				covered = covered.AddRaw(h.uaeth)
			}
		}
		if len(bonds) != want {
			t.Fatalf("%q has %d open bonds and BondsOf lists %d", seller, want, len(bonds))
		}
		rec := BondRecordOf(bonds)
		if (rec == nil) != (len(bonds) == 0) {
			t.Fatalf("%q's bond record is %v over %d bonds", seller, rec, len(bonds))
		}
		sb := SellerBondsOf(rec, BondTakeRecordOf(takes, seller))
		if !reflect.DeepEqual(sb, all[seller]) {
			t.Fatalf("%q: SellerBondsFor and SellerBondsOf differ:\n%+v\n%+v", seller, all[seller], sb)
		}
		if rec == nil {
			if sb.Status != SellerNoBond || sb.Bonds != 0 || sb.Uaeth != "" || sb.CoveredUaeth != "" {
				t.Fatalf("%q has no bond and its summary says %+v", seller, sb)
			}
			continue
		}
		if rec.Uaeth != total.String() || rec.Bonded != wallet.FormatAeth(total)+" AETH" || rec.LockedThrough != bonds[0].UnlocksAt {
			t.Fatalf("%q's bond record %+v doesn't add up to %s uaeth", seller, rec, total)
		}
		if sb.Status != SellerBonded || sb.Bonds != len(bonds) || sb.Uaeth != rec.Uaeth || sb.CoveredUaeth != covered.String() || sb.LockedThrough != rec.LockedThrough ||
			!sort.StringsAreSorted(sb.Arbiters) || (covered.IsPositive() != (len(sb.Arbiters) > 0)) {
			t.Fatalf("%q's summary %+v doesn't match its bonds: %s uaeth, %s of it in bonds naming an arbiter", seller, sb, total, covered)
		}
	}
	if u := SellerBondsUnknown(); u.Status != SellerBondUnknown || u.Takes != 0 {
		t.Fatalf("the unknown summary says %+v", u)
	}
}

// TestBondTakeVectors_AddUp runs the same checks over the takes every
// client is held to (clients/testdata/bonds.json), and holds the records
// there to them too.
func TestBondTakeVectors_AddUp(t *testing.T) {
	raw, err := os.ReadFile("../clients/testdata/bonds.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Takes       []wallet.BondTake          `json:"takes"`
		TakeRecords map[string]json.RawMessage `json:"takeRecords"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Takes) == 0 || len(v.TakeRecords) == 0 {
		t.Fatal("the vectors hold no takes")
	}
	var sellers []string
	for seller := range v.TakeRecords {
		sellers = append(sellers, seller)
	}
	sort.Strings(sellers)
	checkTakeRecords(t, v.Takes, sellers)
	for _, seller := range sellers {
		got, _ := json.Marshal(BondTakeRecordOf(v.Takes, seller))
		var a, b any
		if json.Unmarshal(got, &a) != nil || json.Unmarshal(v.TakeRecords[seller], &b) != nil || !reflect.DeepEqual(a, b) {
			t.Fatalf("%s's take record isn't the vectors':\n%s\n%s", seller, got, v.TakeRecords[seller])
		}
	}
}

// --- Memos, one at a time ---

const fuzzJobTx = "AAAAAAAAAAAAAAAA00000000000000000000000000000000000000000000000A"

// oneJob is a board with one open job by poster and the payments after
// its post.
func oneJob(poster string, after ...wallet.IncomingPayment) (string, []Job) {
	coin := sdk.NewCoins(sdk.NewInt64Coin("uaeth", ActionAmount))
	ps := []wallet.IncomingPayment{{Hash: fuzzJobTx, Height: 10, From: poster, Memo: PostMemo(Hash([]byte("spec"))), Amount: coin}}
	for i, p := range after {
		p.Height, p.Amount = int64(11+i), coin
		ps = append(ps, p)
	}
	return IDOf(fuzzJobTx), Derive(ps, nil)
}

// FuzzMemoRoundTrip: whatever a memo builder accepts, the board reads
// back as written, and what it refuses a reader refuses too.
func FuzzMemoRoundTrip(f *testing.F) {
	f.Add("1.5 AETH", "two days", "which format?", "alice", uint64(8453), "1237117")
	f.Add("2 USDC", "arbiters=none soon", "a:b:c", "none", uint64(0), "none")
	f.Add("1uaeth", ArbitersPrefix+fuzzAddr(1), "\xff", "Bob the Builder", uint64(1), "0")
	f.Add("", "", "", "", ^uint64(0), "")
	f.Fuzz(func(t *testing.T, price, note, text, name string, chain uint64, agent string) {
		poster, seller := fuzzAddr(0), fuzzAddr(1)
		id := IDOf(fuzzJobTx)
		const txA, txB = "BBBBBBBBBBBBBBBB0000000000000000000000000000000000000000000000B1", "CCCCCCCCCCCCCCCC0000000000000000000000000000000000000000000000C1"

		if memo, err := OfferMemo(id, price, note); err == nil {
			_, board := oneJob(poster, wallet.IncomingPayment{Hash: txA, From: seller, Memo: memo})
			terms, rest := splitArbiterTerms(note)
			if o := board[0].OfferOf(seller); o == nil || o.Price != price || o.ArbiterTerms != terms || o.Note != rest {
				t.Fatalf("offer %q, note %q read back as %+v", price, note, o)
			}
			if terms != "" && terms != "none" && !board[0].Offers[0].AcceptsArbiter(terms) {
				t.Fatalf("an offer naming arbiter %q doesn't accept it", terms)
			}
		} else if ValidPrice(price) && len(note) <= MaxNote && utf8.ValidString(note) {
			t.Fatalf("OfferMemo refused %q, %q: %v", price, note, err)
		}
		if full, err := OfferNote([]string{seller}, note); err == nil {
			if terms, rest := splitArbiterTerms(full); terms != seller || rest != note || len(full) > MaxNote {
				t.Fatalf("OfferNote(%q) = %q, read back as %q, %q", note, full, terms, rest)
			}
		}

		ask, errAsk := AskMemo(id, text)
		answer, errAnswer := AnswerMemo(id, IDOf(txA), text)
		if (errAsk == nil) != validQuestionText(text) || (errAnswer == nil) != validQuestionText(text) {
			t.Fatalf("AskMemo and AnswerMemo disagree with validQuestionText on %q", text)
		}
		if errAsk == nil {
			_, board := oneJob(poster, wallet.IncomingPayment{Hash: txA, From: seller, Memo: ask}, wallet.IncomingPayment{Hash: txB, From: poster, Memo: answer})
			if qs := board[0].Questions; len(qs) != 1 || qs[0].Text != text || qs[0].Answer != text || qs[0].ID != IDOf(txA) || qs[0].AnswerTx != txB {
				t.Fatalf("question %q read back as %+v", text, qs)
			}
		}

		// A name: the memo parses back exactly when the name may be
		// claimed, and Names shows it under its sender alone.
		got, ok := ParseName(NameMemo(name))
		if ok != (ValidName(name) || name == NameNone) || (ok && got != name) {
			t.Fatalf("ParseName(NameMemo(%q)) = %q, %v", name, got, ok)
		}
		if ValidName(name) && (len(name) > MaxNameLen || strings.TrimSpace(name) != name || !utf8.ValidString(name)) {
			t.Fatalf("ValidName took %q", name)
		}
		coin := sdk.NewCoins(sdk.NewInt64Coin("uaeth", ActionAmount))
		names := Names([]wallet.IncomingPayment{{Hash: txA, Height: 5, From: seller, Memo: NameMemo(name), Amount: coin}})
		if (len(names) == 1) != ValidName(name) || (len(names) == 1 && (names[seller].Name != name || names[seller].Claimants != 1 || names[seller].FirstClaimedBy != "")) {
			t.Fatalf("Names read %q as %+v", name, names)
		}

		// A link: whatever parses is the chain and agent that were written.
		c, a, ok := ParseLink(LinkMemo(chain, agent))
		if ok && (c != chain || a != agent || chain == 0) {
			t.Fatalf("ParseLink(LinkMemo(%d, %q)) = %d, %q", chain, agent, c, a)
		}
		links := Links([]wallet.IncomingPayment{{Hash: txA, Height: 5, From: seller, Memo: LinkMemo(chain, agent), Amount: coin}})
		if (len(links) == 1) != (ok && agent != LinkNone) {
			t.Fatalf("Links read %q as %+v", LinkMemo(chain, agent), links)
		}
		if LastLinkMemo([]wallet.IncomingPayment{{Hash: txA, Height: 5, From: seller, Memo: LinkMemo(chain, agent), Amount: coin}}, seller, chain) == txA != ok {
			t.Fatalf("LastLinkMemo and ParseLink disagree on %q", LinkMemo(chain, agent))
		}

		// The raw strings as whole memos: nothing panics, and a memo under
		// no job's id puts nothing on a board.
		for _, memo := range []string{price, note, text, name, agent} {
			jobID, board := oneJob(poster, wallet.IncomingPayment{Hash: txA, From: seller, Memo: memo}, wallet.IncomingPayment{Hash: txB, From: poster, Memo: memo})
			if len(board) > 2 {
				t.Fatalf("memo %q made %d jobs", memo, len(board))
			}
			for _, j := range board {
				if j.ID == jobID && !strings.Contains(memo, jobID) && (len(j.Offers) != 0 || len(j.Questions) != 0 || j.State != StateOpen) {
					t.Fatalf("memo %q, which doesn't name job %s, changed it: %s", memo, jobID, asJSON(j))
				}
			}
			ParseAbout(memo)
			ParseOpenFor(memo)
		}
	})
}

// FuzzDecodeTexts: the texts a host stores under a memo's hash. A spec or
// an about that decodes is one its own encoder accepts; matching words
// are what the rule says they are.
func FuzzDecodeTexts(f *testing.F) {
	spec, _, _ := Spec{Title: "Translate a page", Description: "English to Spanish.", Budget: "2 AETH", DeliverWithin: "24h", OpenFor: "72h", Tags: []string{"translation"}, Arbiter: AboutNone}.Encode()
	f.Add(spec)
	about, _ := NewAbout("Translations, AI-written.", []string{"translation", "c++"})
	enc, _ := about.Encode()
	f.Add(enc)
	f.Add([]byte(`{"title":"t","description":"d","openFor":"1000d","check":{"image":"x"}}`))
	f.Add([]byte(`{"v":1,"summary":"s","skills":[]}`))
	f.Add([]byte("C++ / node.js, Rust..."))
	f.Add([]byte(nil))
	f.Fuzz(func(t *testing.T, b []byte) {
		if s, err := DecodeSpec(b); err == nil {
			if s.Validate() != nil || (s.OpenFor != "" && !validOpenFor(s.OpenFor)) {
				t.Fatalf("DecodeSpec took a spec Validate refuses: %q", b)
			}
			// Its own encoding decodes to the same spec, unless escaping
			// took it over the size a host stores.
			if again, _, err := s.Encode(); err == nil {
				s2, err := DecodeSpec(again)
				if err != nil {
					t.Fatalf("a spec doesn't survive its own encoding: %q -> %q (%v)", b, again, err)
				}
				if third, _, err := s2.Encode(); err != nil || !bytes.Equal(again, third) {
					t.Fatalf("a spec's encoding changes when read back: %q -> %q (%v)", again, third, err)
				}
			} else if !strings.Contains(err.Error(), "bytes encoded") {
				t.Fatalf("a decoded spec doesn't encode: %v", err)
			}
			j := Job{State: StateOpen, Time: "2027-01-01T00:00:00Z"}
			until := OpenUntil(j, &s)
			if (until != "") != (s.OpenFor != "") || Expired(j, &s, time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)) ||
				(until != "" && !Expired(j, &s, time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC))) {
				t.Fatalf("openFor %q: open until %q", s.OpenFor, until)
			}
		}
		if a, err := DecodeAbout(b); err == nil {
			if again, err := a.Encode(); err != nil || !bytes.Equal(again, b) {
				t.Fatalf("DecodeAbout took a text that isn't its own encoding: %q -> %q (%v)", b, again, err)
			}
			if !a.Matches("") {
				t.Fatal("an about doesn't match the empty query")
			}
		}
		text := string(b)
		words := MatchWords(text)
		for _, w := range words {
			if w == "" || strings.HasSuffix(w, ".") || strings.ContainsFunc(w, func(r rune) bool {
				return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '+' || r == '#')
			}) {
				t.Fatalf("MatchWords(%q) gave the word %q", text, w)
			}
		}
		// A text matches itself as a skill exactly when it has a word, and
		// only skills that were asked about come back.
		got := SkillsFor(text, []string{"x " + text}, []string{text, "zzzz-not-there-zzzz"})
		if (len(words) > 0) != (len(got) == 1 && got[0] == text) {
			t.Fatalf("SkillsFor(%q) against itself = %q", text, got)
		}
		if d, ok := ParseOpenFor(text); ok && (d < time.Hour || d > MaxOpenFor || d%time.Hour != 0) {
			t.Fatalf("ParseOpenFor(%q) = %v", text, d)
		}
	})
}

// TestDeriveLimits crowds one job past every bound the package states,
// which random streams seldom reach, and holds the board to the same
// checks: the first MaxOffers sellers' offers and the invited sellers'
// beyond them, MaxInvites invitations, MaxQuestions questions (and the
// invited sellers' beyond them) at MaxQuestionsEach an asker, and the
// hired seller's first MaxDeliveries deliveries.
func TestDeriveLimits(t *testing.T) {
	st := stream{chainLike: true}
	seq, height := 0, int64(1)
	pay := func(from, memo string) string {
		seq++
		height++
		p := wallet.IncomingPayment{Hash: strings.ToUpper(Hash([]byte(fmt.Sprintf("limits-%d", seq)))), Height: height, From: from, Memo: memo,
			Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", ActionAmount))}
		st.payments = append(st.payments, p)
		return p.Hash
	}
	poster := fuzzAddr(0)
	id := IDOf(pay(poster, PostMemo(Hash([]byte("spec")))))
	// Sellers 1 to 70 offer; the poster then invites 30 sellers (41 to
	// 70 among them, already offered or shut out), who offer again.
	for i := 1; i <= 70; i++ {
		pay(fuzzAddr(i), OfferPrefix+id+":1 AETH")
	}
	for i := 56; i <= 85; i++ {
		pay(poster, InvitePrefix+id+":"+fuzzAddr(i))
	}
	for i := 51; i <= 85; i++ {
		pay(fuzzAddr(i), OfferPrefix+id+":2 AETH")
	}
	// Seven questions each from 30 askers, two of them invited.
	for i := 100; i < 128; i++ {
		for n := 0; n < 7; n++ {
			pay(fuzzAddr(i), AskPrefix+id+":question")
		}
	}
	for _, i := range []int{60, 61} {
		for n := 0; n < 7; n++ {
			pay(fuzzAddr(i), AskPrefix+id+":an invited seller's question")
		}
	}
	seller := fuzzAddr(1)
	height++
	st.escrows = append(st.escrows, wallet.EscrowCreated{ID: 1, Payer: poster, Payee: seller, Amount: "1000000uaeth", ExpiresAt: 1_800_000_000,
		OnExpiry: "ON_EXPIRY_RELEASE", Terms: Terms(id), TxHash: "HIRE", Height: height})
	for n := 0; n < MaxDeliveries+10; n++ {
		pay(seller, DeliverMemo(id, Hash([]byte(fmt.Sprintf("work-%d", n)))))
	}

	board := deriveChecked(t, st)
	checkBoard(t, st, board)
	checkForwardOnly(t, st, board)
	j := board[0]
	// 50 first sellers, and the invited ones that weren't among them:
	// invitations 56..75 are kept (20), all outside the first 50.
	if len(j.Offers) != MaxOffers+MaxInvites || len(j.Invites) != MaxInvites || j.Invites[0].Seller != fuzzAddr(56) || j.InvitedSeller(fuzzAddr(76)) {
		t.Fatalf("%d offers and %d invitations kept", len(j.Offers), len(j.Invites))
	}
	if j.OfferOf(fuzzAddr(51)) != nil || j.OfferOf(fuzzAddr(76)) != nil || j.OfferOf(fuzzAddr(75)).Price != "2 AETH" || j.OfferOf(fuzzAddr(50)).Price != "1 AETH" {
		t.Fatal("the offers kept aren't the first sellers' and the invited sellers'")
	}
	// Four askers fill MaxQuestions at MaxQuestionsEach; the two invited
	// sellers' five each are kept beyond them.
	if len(j.Questions) != MaxQuestions+2*MaxQuestionsEach || j.Questions[MaxQuestions].Asker != fuzzAddr(60) {
		t.Fatalf("%d questions kept", len(j.Questions))
	}
	if j.State != StateDelivered || len(j.Deliveries) != MaxDeliveries || j.Deliveries[0].Hash != Hash([]byte("work-0")) {
		t.Fatalf("state %s with %d deliveries", j.State, len(j.Deliveries))
	}
	checkInboxAndRecords(t, stream{accounts: []string{poster, seller, fuzzAddr(60), fuzzAddr(100)}}, board, 7)
}
