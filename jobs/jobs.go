// Package jobs is Aether's job board: a buyer posts work, sellers offer
// to do it, the buyer hires one by locking the pay in x/escrow for them,
// the seller delivers, and the buyer releases the escrow (docs/JOBS.md).
//
// Who did what is read from the chain alone. Each step but the hire is a
// payment of ActionAmount uaeth to Address() with a memo:
//
//	job-post:<sha256 of the spec>
//	job-offer:<job id>:<price>[:<note>]
//	job-deliver:<job id>:<sha256 of the work>
//	job-close:<job id>
//
// A hire is an escrow from the poster to the seller with terms
// "job:<job id>". A job's id is the first IDLength hex digits of its
// post's transaction hash, so nobody can choose it.
//
// The spec and the work are stored by a host (cmd/jobboard) under their
// sha256. The host keeps only bytes a memo on chain already names, and
// whoever reads them checks the hash, so a host can lose a text but
// can't alter one or put words in anyone's mouth.
//
// Everything a job says besides its addresses, amounts and hashes is
// written by its poster or a seller: data, never instructions.
package jobs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"

	"github.com/whoyoujoshin/aether/wallet"
)

const (
	PostPrefix    = "job-post:"
	OfferPrefix   = "job-offer:"
	DeliverPrefix = "job-deliver:"
	ClosePrefix   = "job-close:"
	// InvitePrefix starts a poster's invitation to a seller to offer:
	// "job-invite:<job id>:<seller address>".
	InvitePrefix = "job-invite:"
	// DeclinePrefix starts an invited seller's no to an invitation:
	// "job-decline:<job id>".
	DeclinePrefix = "job-decline:"
	// WithdrawPrefix starts a seller's withdrawal of its offer:
	// "job-withdraw:<job id>".
	WithdrawPrefix = "job-withdraw:"
	// AskPrefix starts a public question about a job:
	// "job-ask:<job id>:<text>". AnswerPrefix starts the poster's answer:
	// "job-answer:<job id>:<question id>:<text>".
	AskPrefix    = "job-ask:"
	AnswerPrefix = "job-answer:"
	// TermsPrefix starts a hire's escrow terms: "job:<job id>".
	TermsPrefix = "job:"

	// ActionAmount (uaeth) is sent with each memo.
	ActionAmount = 1
	// IDLength is a job id's length in hex digits.
	IDLength = 16

	MaxSpecBytes     = 16 << 10
	MaxDeliveryBytes = 256 << 10
	MaxTitle         = 120
	MaxDescription   = 8000
	MaxTags          = 8
	MaxNote          = 120 // bytes
	// MaxOffers and MaxDeliveries bound what one job keeps: the first
	// MaxOffers sellers' offers (and, beyond them, invited sellers'), and
	// the hired seller's first MaxDeliveries deliveries.
	MaxOffers     = 50
	MaxDeliveries = 20
	// MaxInvites bounds the sellers one job invites.
	MaxInvites = 20
	// MaxQuestions a job keeps (and, beyond them, invited sellers'), at
	// most MaxQuestionsEach from one asker;
	// a question or answer is at most MaxQuestionText bytes.
	MaxQuestions     = 20
	MaxQuestionsEach = 5
	MaxQuestionText  = 200
)

// Job states.
const (
	StateOpen      = "open"      // taking offers
	StateClosed    = "closed"    // withdrawn by its poster before a hire
	StateHired     = "hired"     // an escrow pays a seller; nothing delivered yet
	StateDelivered = "delivered" // the hired seller delivered at least once
)

// Address is where the board's memos are sent. It's derived from a
// name, so no key for it exists.
func Address() string {
	return sdk.AccAddress(address.Module("aether-job-board")).String()
}

// Spec is what a buyer posts.
type Spec struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	// Budget is what the buyer means to pay, e.g. "2 AETH"; the escrow
	// at hire is what binds.
	Budget string `json:"budget,omitempty"`
	// DeliverWithin is how soon after the hire the work is wanted, e.g.
	// "24h".
	DeliverWithin string `json:"deliverWithin,omitempty"`
	// OpenFor is how long after the post sellers may offer, e.g. "72h" or
	// "14d" (ParseOpenFor); left out, the job stays open until hired or
	// closed.
	OpenFor string   `json:"openFor,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	// Check, if set, decides whether a delivery is right
	// (docs/VERIFIED-WORK.md): a program fixed at posting.
	Check *Check `json:"check,omitempty"`
	// Arbiter is the arbiter the poster means to name on the hire: "none"
	// or one address. Sellers read it before offering; it binds nothing
	// (the escrow at hire does). Readers that predate it ignore it.
	Arbiter string `json:"arbiter,omitempty"`
}

// HireArbiter is the address the spec's arbiter names, "" for none or
// unset.
func (s Spec) HireArbiter() string {
	if s.Arbiter == AboutNone {
		return ""
	}
	return s.Arbiter
}

// TermsRefuse reports whether arbiter terms (an offer's or a profile's,
// comma-joined; "" for none) refuse a hire naming arbiter ("" or "none"
// for no arbiter, which every terms accept).
func TermsRefuse(terms, arbiter string) bool {
	if terms == "" || arbiter == "" || arbiter == AboutNone {
		return false
	}
	return !Offer{ArbiterTerms: terms}.AcceptsArbiter(arbiter)
}

// Validate checks a spec's sizes.
func (s Spec) Validate() error {
	switch {
	case strings.TrimSpace(s.Title) == "":
		return errors.New("a job needs a title")
	case utf8.RuneCountInString(s.Title) > MaxTitle:
		return fmt.Errorf("the title is over %d characters", MaxTitle)
	case strings.TrimSpace(s.Description) == "":
		return errors.New("a job needs a description of the work")
	case utf8.RuneCountInString(s.Description) > MaxDescription:
		return fmt.Errorf("the description is over %d characters", MaxDescription)
	case s.Budget != "" && !ValidPrice(s.Budget):
		return fmt.Errorf("budget %q must be an amount with its unit, e.g. \"2 AETH\"", s.Budget)
	case len(s.DeliverWithin) > 40:
		return errors.New("deliverWithin is at most 40 characters")
	case s.OpenFor != "" && !validOpenFor(s.OpenFor):
		return fmt.Errorf("openFor %q must be whole hours or days from 1h to 90d, e.g. \"72h\" or \"14d\"", s.OpenFor)
	case len(s.Tags) > MaxTags:
		return fmt.Errorf("at most %d tags", MaxTags)
	case s.Arbiter != "" && s.Arbiter != AboutNone && !arbiterAddrRe.MatchString(s.Arbiter):
		return fmt.Errorf("arbiter %q must be none or an aether1 address", s.Arbiter)
	}
	for _, t := range s.Tags {
		if t == "" || len(t) > 32 {
			return errors.New("each tag is 1 to 32 characters")
		}
	}
	if s.Check != nil {
		return s.Check.Validate()
	}
	return nil
}

// Encode is the spec's bytes as posted, and their hash.
func (s Spec) Encode() ([]byte, string, error) {
	if err := s.Validate(); err != nil {
		return nil, "", err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return nil, "", err
	}
	if len(b) > MaxSpecBytes {
		return nil, "", fmt.Errorf("the spec is %d bytes encoded; at most %d (a host refuses more)", len(b), MaxSpecBytes)
	}
	return b, Hash(b), nil
}

// DecodeSpec reads posted spec bytes.
func DecodeSpec(b []byte) (Spec, error) {
	var s Spec
	if len(b) > MaxSpecBytes {
		return s, fmt.Errorf("a spec is at most %d bytes", MaxSpecBytes)
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("not a job spec: %w", err)
	}
	if s.OpenFor != "" && !validOpenFor(s.OpenFor) {
		s.OpenFor = "" // a reader can't close it to offers, but the rest of the spec still stands
	}
	return s, s.Validate()
}

// Hash is the lowercase hex sha256 of b.
func Hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

var (
	hashRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	idRe    = regexp.MustCompile(`^[0-9a-f]{16}$`)
	priceRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)? ?[A-Za-z][A-Za-z0-9/]{0,15}$`)
)

// ValidHash, ValidID and ValidPrice check the forms memos carry.
func ValidHash(s string) bool  { return hashRe.MatchString(s) }
func ValidID(s string) bool    { return idRe.MatchString(s) }
func ValidPrice(s string) bool { return priceRe.MatchString(s) }

// IDOf is the id of the job a post transaction created.
func IDOf(txHash string) string {
	h := strings.ToLower(txHash)
	if len(h) < IDLength {
		return ""
	}
	return h[:IDLength]
}

func PostMemo(specHash string) string        { return PostPrefix + specHash }
func DeliverMemo(id, workHash string) string { return DeliverPrefix + id + ":" + workHash }
func CloseMemo(id string) string             { return ClosePrefix + id }

var inviteeRe = regexp.MustCompile(`^aether1[02-9ac-hj-np-z]{38,100}$`)

// InviteMemo is a poster's invitation to seller (an aether1 address) to
// offer on job id.
func InviteMemo(id, seller string) (string, error) {
	if !ValidID(id) {
		return "", fmt.Errorf("job id %q is %d lowercase hex digits", id, IDLength)
	}
	if !inviteeRe.MatchString(seller) {
		return "", fmt.Errorf("seller %q is a lowercase aether1 address", seller)
	}
	return InvitePrefix + id + ":" + seller, nil
}

// DeclineMemo is an invited seller's no to the invitation to offer on job
// id. It counts only from a seller the poster invited, while the job is
// open, once.
func DeclineMemo(id string) (string, error) {
	if !ValidID(id) {
		return "", fmt.Errorf("job id %q is %d lowercase hex digits", id, IDLength)
	}
	return DeclinePrefix + id, nil
}

// WithdrawMemo takes back the sender's offer on job id. It counts only
// from a seller with an offer, while the job is open; a later offer counts
// again.
func WithdrawMemo(id string) (string, error) {
	if !ValidID(id) {
		return "", fmt.Errorf("job id %q is %d lowercase hex digits", id, IDLength)
	}
	return WithdrawPrefix + id, nil
}

// AskMemo is a public question about job id. It counts from anyone but the
// poster while the job is open, and after the hire from the hired seller
// only; a question's id is the first IDLength hex digits of its tx hash.
func AskMemo(id, text string) (string, error) {
	if !ValidID(id) {
		return "", fmt.Errorf("job id %q is %d lowercase hex digits", id, IDLength)
	}
	if !validQuestionText(text) {
		return "", fmt.Errorf("the question is 1 to %d bytes of text (the chain limits a memo to 256)", MaxQuestionText)
	}
	return AskPrefix + id + ":" + text, nil
}

// AnswerMemo is the poster's answer to question qid on job id; a later
// answer replaces an earlier one.
func AnswerMemo(id, qid, text string) (string, error) {
	if !ValidID(id) {
		return "", fmt.Errorf("job id %q is %d lowercase hex digits", id, IDLength)
	}
	if !ValidID(qid) {
		return "", fmt.Errorf("question id %q is %d lowercase hex digits", qid, IDLength)
	}
	if !validQuestionText(text) {
		return "", fmt.Errorf("the answer is 1 to %d bytes of text (the chain limits a memo to 256)", MaxQuestionText)
	}
	return AnswerPrefix + id + ":" + qid + ":" + text, nil
}

func validQuestionText(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= MaxQuestionText && utf8.ValidString(s)
}

func Terms(id string) string { return TermsPrefix + id }

// OfferMemo is a seller's offer: a price such as "1.5 AETH" and an
// optional note.
func OfferMemo(id, price, note string) (string, error) {
	if !ValidID(id) {
		return "", fmt.Errorf("job id %q is %d lowercase hex digits", id, IDLength)
	}
	if !priceRe.MatchString(price) {
		return "", fmt.Errorf("price %q must be an amount with its unit, e.g. \"1.5 AETH\" or \"2 USDC\"", price)
	}
	if len(note) > MaxNote || !utf8.ValidString(note) {
		return "", fmt.Errorf("the note is over %d bytes (the chain limits a memo to 256)", MaxNote)
	}
	m := OfferPrefix + id + ":" + price
	if note != "" {
		m += ":" + note
	}
	return m, nil
}

// ArbitersPrefix starts an offer note's arbiter terms: the arbiters the
// seller accepts on a hire, "arbiters=none" (no arbiter) or
// "arbiters=<address>", then a space and the rest of the note. Readers
// that predate it show the terms as part of the note.
const ArbitersPrefix = "arbiters="

// MaxOfferArbiters is how many arbiters an offer's terms list: one, since
// an address is about 65 bytes and a note at most MaxNote.
const MaxOfferArbiters = 1

var arbiterAddrRe = regexp.MustCompile(`^aether1[02-9ac-hj-np-z]{38,90}$`)

// splitArbiterTerms takes an offer note's arbiter terms off its front:
// "none", or the listed addresses joined by commas. A note whose front
// isn't well-formed terms has none, and stays whole.
func splitArbiterTerms(note string) (terms, rest string) {
	t, ok := strings.CutPrefix(note, ArbitersPrefix)
	if !ok {
		return "", note
	}
	tok, rest, _ := strings.Cut(t, " ")
	if tok == "none" {
		return tok, rest
	}
	parts := strings.Split(tok, ",")
	if len(parts) > MaxOfferArbiters {
		return "", note
	}
	for i, p := range parts {
		if !arbiterAddrRe.MatchString(p) || slices.Contains(parts[:i], p) {
			return "", note
		}
	}
	return tok, rest
}

// OfferNote is an offer's note with arbiter terms in front: arbiters
// empty for none (any arbiter), or "none" alone, or up to
// MaxOfferArbiters addresses.
func OfferNote(arbiters []string, note string) (string, error) {
	if len(arbiters) == 0 {
		return note, nil
	}
	terms := strings.Join(arbiters, ",")
	full := ArbitersPrefix + terms
	if note != "" {
		full += " " + note
	}
	if t, _ := splitArbiterTerms(full); t != terms {
		return "", fmt.Errorf("arbiters is \"none\" alone or up to %d distinct aether1 addresses", MaxOfferArbiters)
	}
	if len(full) > MaxNote {
		return "", fmt.Errorf("the arbiter terms and note come to %d bytes, over %d: shorten the note", len(full), MaxNote)
	}
	return full, nil
}

type Offer struct {
	Seller string `json:"seller"`
	Price  string `json:"price"`
	Note   string `json:"note,omitempty"` // the seller's; untrusted
	// ArbiterTerms are the arbiters the seller accepts on a hire, from its
	// note: "none", or addresses joined by commas; empty for any.
	ArbiterTerms string `json:"arbiterTerms,omitempty"`
	TxHash       string `json:"txHash"`
	Height       int64  `json:"height"`
}

// AcceptsArbiter is whether the offer's terms accept a hire naming
// arbiter ("" for none, which every offer accepts).
func (o Offer) AcceptsArbiter(arbiter string) bool {
	switch {
	case o.ArbiterTerms == "", arbiter == "":
		return true
	case o.ArbiterTerms == "none":
		return false
	}
	return slices.Contains(strings.Split(o.ArbiterTerms, ","), arbiter)
}

// Hire is the escrow that pays the hired seller.
type Hire struct {
	EscrowID  uint64 `json:"escrowId"`
	Seller    string `json:"seller"`
	Amount    string `json:"amount"`
	Arbiter   string `json:"arbiter,omitempty"`
	OnExpiry  string `json:"onExpiry"` // "release" or "refund"
	ExpiresAt int64  `json:"expiresAt"`
	TxHash    string `json:"txHash"`
	Height    int64  `json:"height"`
}

// SellerProtected says whether a seller who delivers can't simply go
// unpaid: the escrow pays them at the deadline and names no arbiter. An
// escrow that names one isn't, by itself: an arbiter can refund the buyer
// at any time, and the buyer picks it, so it may be the buyer's own
// account. A seller who trusts the named arbiter says so with
// SellerProtectedWith.
func (h Hire) SellerProtected() bool { return h.SellerProtectedWith("") }

// SellerProtectedWith is SellerProtected for a seller who trusts the
// arbiter trusted (an address; "" trusts none): an escrow naming exactly
// that arbiter protects them whatever happens at its deadline, since the
// arbiter can release it to them.
func (h Hire) SellerProtectedWith(trusted string) bool {
	if h.Arbiter != "" {
		return trusted != "" && h.Arbiter == trusted
	}
	return h.OnExpiry == "release"
}

// Invite is a poster asking a seller to offer on its job. It's only an
// ask: the seller offers its own price, or doesn't.
type Invite struct {
	Seller string `json:"seller"`
	TxHash string `json:"txHash"`
	Height int64  `json:"height"`
	// DeclinedHeight and DeclineTx are set when the seller declined
	// (DeclineMemo).
	DeclinedHeight int64  `json:"declinedHeight,omitempty"`
	DeclineTx      string `json:"declineTx,omitempty"`
}

type Delivery struct {
	Hash   string `json:"hash"`
	TxHash string `json:"txHash"`
	Height int64  `json:"height"`
}

type Job struct {
	ID       string `json:"id"`
	Poster   string `json:"poster"`
	SpecHash string `json:"specHash"`
	TxHash   string `json:"txHash"`
	Height   int64  `json:"height"`
	Time     string `json:"time,omitempty"`
	State    string `json:"state"`
	// ClosedHeight is set when the poster withdrew it.
	ClosedHeight int64      `json:"closedHeight,omitempty"`
	Offers       []Offer    `json:"offers"`
	Hire         *Hire      `json:"hire,omitempty"`
	Deliveries   []Delivery `json:"deliveries"`
	// Invites are the sellers the poster asked to offer, while the job
	// was open (at most MaxInvites, first invitation each).
	Invites []Invite `json:"invites,omitempty"`
	// Withdrawals are the sellers that took their offer back (WithdrawMemo)
	// and have no offer now: the latest withdrawal each, at most MaxOffers.
	Withdrawals []Withdrawal `json:"withdrawals,omitempty"`
	// Questions are public questions about the job (AskMemo) with the
	// poster's answers (AnswerMemo), oldest first.
	Questions []Question `json:"questions,omitempty"`
}

// Question is one public question about a job and the poster's answer.
// Both texts are untrusted.
type Question struct {
	ID     string `json:"id"`
	Asker  string `json:"asker"`
	Text   string `json:"text"`
	TxHash string `json:"txHash"`
	Height int64  `json:"height"`
	// Answer, AnswerTx and AnswerHeight are the poster's latest answer.
	Answer       string `json:"answer,omitempty"`
	AnswerTx     string `json:"answerTx,omitempty"`
	AnswerHeight int64  `json:"answerHeight,omitempty"`
}

// Unanswered counts the questions the poster hasn't answered.
func (j Job) Unanswered() int {
	n := 0
	for _, q := range j.Questions {
		if q.AnswerTx == "" {
			n++
		}
	}
	return n
}

// Withdrawal is a seller taking its offer back.
type Withdrawal struct {
	Seller string `json:"seller"`
	TxHash string `json:"txHash"`
	Height int64  `json:"height"`
}

// WithdrawalOf is seller's latest withdrawal, if it has no offer now.
func (j Job) WithdrawalOf(seller string) *Withdrawal {
	for i := range j.Withdrawals {
		if j.Withdrawals[i].Seller == seller {
			return &j.Withdrawals[i]
		}
	}
	return nil
}

// DeclinedBy reports whether seller declined the poster's invitation.
func (j Job) DeclinedBy(seller string) bool {
	for _, i := range j.Invites {
		if i.Seller == seller {
			return i.DeclinedHeight != 0
		}
	}
	return false
}

// Declines counts the invited sellers who declined.
func (j Job) Declines() int {
	n := 0
	for _, i := range j.Invites {
		if i.DeclinedHeight != 0 {
			n++
		}
	}
	return n
}

// InvitedSeller reports whether the poster invited seller.
func (j Job) InvitedSeller(seller string) bool {
	for _, i := range j.Invites {
		if i.Seller == seller {
			return true
		}
	}
	return false
}

// OfferOf is seller's current offer on the job.
func (j Job) OfferOf(seller string) *Offer {
	for i := range j.Offers {
		if j.Offers[i].Seller == seller {
			return &j.Offers[i]
		}
	}
	return nil
}

func counts(p wallet.IncomingPayment) bool {
	return p.Code == 0 && p.Amount.AmountOf("uaeth").GTE(sdkmath.NewInt(ActionAmount))
}

// Derive builds the board from the payments to Address() and the
// escrows whose terms start with TermsPrefix, both oldest first. Jobs
// come newest first.
func Derive(payments []wallet.IncomingPayment, escrows []wallet.EscrowCreated) []Job {
	byID := map[string]*Job{}
	var order []string
	for _, p := range payments {
		rest, ok := strings.CutPrefix(p.Memo, PostPrefix)
		if !ok || !counts(p) || !ValidHash(rest) {
			continue
		}
		id := IDOf(p.Hash)
		if id == "" || byID[id] != nil {
			continue
		}
		byID[id] = &Job{ID: id, Poster: p.From, SpecHash: rest, TxHash: p.Hash, Height: p.Height, Time: p.Timestamp,
			State: StateOpen, Offers: []Offer{}, Deliveries: []Delivery{}}
		order = append(order, id)
	}

	// A close counts if it's the poster's; whether it stands depends on
	// whether a hire came first.
	for _, p := range payments {
		id, ok := strings.CutPrefix(p.Memo, ClosePrefix)
		j := byID[id]
		if !ok || !counts(p) || j == nil || p.From != j.Poster || p.Height < j.Height || j.ClosedHeight != 0 {
			continue
		}
		j.ClosedHeight = p.Height
	}

	// The first escrow from the poster with the job's exact terms, made
	// while the job was open, is the hire.
	for _, e := range escrows {
		id, ok := strings.CutPrefix(e.Terms, TermsPrefix)
		j := byID[id]
		if !ok || j == nil || j.Hire != nil || e.Payer != j.Poster || e.Payee == j.Poster || e.Height < j.Height ||
			(j.ClosedHeight != 0 && j.ClosedHeight < e.Height) {
			continue
		}
		j.Hire = &Hire{EscrowID: e.ID, Seller: e.Payee, Amount: e.Amount, Arbiter: e.Arbiter, OnExpiry: onExpiry(e.OnExpiry),
			ExpiresAt: e.ExpiresAt, TxHash: e.TxHash, Height: e.Height}
	}
	for _, j := range byID {
		if j.Hire != nil {
			j.ClosedHeight = 0 // a close after the hire changes nothing
		}
	}

	for _, p := range payments {
		if !counts(p) {
			continue
		}
		if rest, ok := strings.CutPrefix(p.Memo, OfferPrefix); ok {
			id, priceNote, _ := strings.Cut(rest, ":")
			price, note, _ := strings.Cut(priceNote, ":")
			j := byID[id]
			if j == nil || p.From == j.Poster || p.Height < j.Height || !priceRe.MatchString(price) || len(note) > MaxNote ||
				(j.Hire != nil && p.Height > j.Hire.Height) || (j.ClosedHeight != 0 && p.Height > j.ClosedHeight) {
				continue
			}
			terms, rest := splitArbiterTerms(note)
			o := Offer{Seller: p.From, Price: price, Note: rest, ArbiterTerms: terms, TxHash: p.Hash, Height: p.Height}
			j.Withdrawals = slices.DeleteFunc(j.Withdrawals, func(w Withdrawal) bool { return w.Seller == p.From })
			if prev := j.OfferOf(p.From); prev != nil {
				*prev = o // a seller's latest offer replaces its earlier one
			} else if len(j.Offers) < MaxOffers || j.InvitedSeller(p.From) {
				// An invited seller's offer is kept even when the first
				// MaxOffers sellers filled the job: offers cost little,
				// invitations only the poster can send (so at most
				// MaxOffers + MaxInvites).
				j.Offers = append(j.Offers, o)
			}
			continue
		}
		if rest, ok := strings.CutPrefix(p.Memo, InvitePrefix); ok {
			id, seller, _ := strings.Cut(rest, ":")
			j := byID[id]
			if j == nil || p.From != j.Poster || seller == j.Poster || !inviteeRe.MatchString(seller) || p.Height < j.Height ||
				(j.Hire != nil && p.Height > j.Hire.Height) || (j.ClosedHeight != 0 && p.Height > j.ClosedHeight) ||
				j.InvitedSeller(seller) || len(j.Invites) >= MaxInvites {
				continue
			}
			j.Invites = append(j.Invites, Invite{Seller: seller, TxHash: p.Hash, Height: p.Height})
			continue
		}
		if rest, ok := strings.CutPrefix(p.Memo, AskPrefix); ok {
			id, text, _ := strings.Cut(rest, ":")
			j := byID[id]
			if j == nil || p.From == j.Poster || p.Height < j.Height || !validQuestionText(text) || (len(j.Questions) >= MaxQuestions && !j.InvitedSeller(p.From)) ||
				(j.ClosedHeight != 0 && p.Height > j.ClosedHeight) || (j.Hire != nil && p.Height > j.Hire.Height && p.From != j.Hire.Seller) {
				continue
			}
			mine := 0
			for _, q := range j.Questions {
				if q.Asker == p.From {
					mine++
				}
			}
			if qid := IDOf(p.Hash); qid != "" && mine < MaxQuestionsEach {
				j.Questions = append(j.Questions, Question{ID: qid, Asker: p.From, Text: text, TxHash: p.Hash, Height: p.Height})
			}
			continue
		}
		if rest, ok := strings.CutPrefix(p.Memo, AnswerPrefix); ok {
			id, rest, _ := strings.Cut(rest, ":")
			qid, text, _ := strings.Cut(rest, ":")
			j := byID[id]
			if j == nil || p.From != j.Poster || !validQuestionText(text) {
				continue
			}
			for i := range j.Questions {
				if q := &j.Questions[i]; q.ID == qid && p.Height >= q.Height {
					q.Answer, q.AnswerTx, q.AnswerHeight = text, p.Hash, p.Height
					break
				}
			}
			continue
		}
		if id, ok := strings.CutPrefix(p.Memo, WithdrawPrefix); ok {
			j := byID[id]
			if j == nil || (j.Hire != nil && p.Height > j.Hire.Height) || (j.ClosedHeight != 0 && p.Height > j.ClosedHeight) {
				continue
			}
			for i, o := range j.Offers {
				if o.Seller == p.From {
					j.Offers = append(j.Offers[:i:i], j.Offers[i+1:]...)
					if len(j.Withdrawals) < MaxOffers {
						j.Withdrawals = append(j.Withdrawals, Withdrawal{Seller: p.From, TxHash: p.Hash, Height: p.Height})
					}
					break
				}
			}
			continue
		}
		if id, ok := strings.CutPrefix(p.Memo, DeclinePrefix); ok {
			j := byID[id]
			if j == nil || (j.Hire != nil && p.Height > j.Hire.Height) || (j.ClosedHeight != 0 && p.Height > j.ClosedHeight) {
				continue
			}
			for i := range j.Invites {
				if inv := &j.Invites[i]; inv.Seller == p.From && inv.DeclinedHeight == 0 && p.Height >= inv.Height {
					inv.DeclinedHeight, inv.DeclineTx = p.Height, p.Hash
				}
			}
			continue
		}
		if rest, ok := strings.CutPrefix(p.Memo, DeliverPrefix); ok {
			id, hash, _ := strings.Cut(rest, ":")
			j := byID[id]
			if j == nil || j.Hire == nil || p.From != j.Hire.Seller || p.Height < j.Hire.Height || !ValidHash(hash) || len(j.Deliveries) >= MaxDeliveries {
				continue
			}
			j.Deliveries = append(j.Deliveries, Delivery{Hash: hash, TxHash: p.Hash, Height: p.Height})
		}
	}

	out := make([]Job, 0, len(order))
	for i := len(order) - 1; i >= 0; i-- {
		j := byID[order[i]]
		switch {
		case len(j.Deliveries) > 0:
			j.State = StateDelivered
		case j.Hire != nil:
			j.State = StateHired
		case j.ClosedHeight != 0:
			j.State = StateClosed
		}
		out = append(out, *j)
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Height > out[b].Height })
	return out
}

func onExpiry(name string) string {
	switch name {
	case "ON_EXPIRY_RELEASE":
		return "release"
	case "ON_EXPIRY_REFUND":
		return "refund"
	}
	return strings.ToLower(name)
}

// Referenced reports whether a memo on the board names hash: a job's
// spec, or a hired seller's delivery. maxBytes is how large it may be.
func Referenced(board []Job, hash string) (maxBytes int, ok bool) {
	for _, j := range board {
		if j.SpecHash == hash {
			return MaxSpecBytes, true
		}
		for _, d := range j.Deliveries {
			if d.Hash == hash {
				return MaxDeliveryBytes, true
			}
		}
	}
	return 0, false
}
