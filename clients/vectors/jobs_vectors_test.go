package vectors

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// clients/testdata/jobs.json: the job board (package jobs, docs/JOBS.md)
// as the Go implementation reads it, for the TypeScript and Python
// clients: a spec's exact bytes and hash (Go's encoding/json, which the
// clients must reproduce for the hash a memo names to match), the memos,
// a board derived from payments and escrows, the records read from it,
// and the escrow messages a hire and its settlement sign. Regenerate with
// go test ./clients/vectors -update-vectors.

type jobSpecVector struct {
	Name  string          `json:"name"`
	Spec  json.RawMessage `json:"spec"`
	Bytes string          `json:"bytes,omitempty"` // the exact JSON posted
	Hash  string          `json:"hash,omitempty"`
	Error bool            `json:"error,omitempty"`
}

type jobOfferMemoVector struct {
	ID    string `json:"id"`
	Price string `json:"price"`
	Note  string `json:"note,omitempty"`
	Memo  string `json:"memo,omitempty"`
	Error bool   `json:"error,omitempty"`
}

type jobPaymentVector struct {
	Hash        string `json:"hash"`
	Height      int64  `json:"height"`
	Code        uint32 `json:"code"`
	From        string `json:"from"`
	AmountUaeth string `json:"amountUaeth"`
	Memo        string `json:"memo"`
}

type jobEscrowVector struct {
	ID        uint64 `json:"id"`
	Payer     string `json:"payer"`
	Payee     string `json:"payee"`
	Arbiter   string `json:"arbiter,omitempty"`
	Amount    string `json:"amount"`
	ExpiresAt int64  `json:"expiresAt"`
	OnExpiry  string `json:"onExpiry"`
	Terms     string `json:"terms"`
	TxHash    string `json:"txHash"`
	Height    int64  `json:"height"`
}

type jobStateVector struct {
	Status string `json:"status"`
	By     string `json:"by,omitempty"`
}

type jobMsgVector struct {
	Name    string          `json:"name"`
	TypeURL string          `json:"typeUrl"`
	Fields  json.RawMessage `json:"fields"`
	Bytes   string          `json:"bytes"`
}

// jobDockerArgsVector is the docker run command line Go's DockerRunner
// uses for a check: every client's runner must sandbox it the same way.
type jobDockerArgsVector struct {
	Check        jobs.Check `json:"check"`
	DeliveryFile string     `json:"deliveryFile"`
	ScriptFile   string     `json:"scriptFile"`
	Args         []string   `json:"args"`
}

type jobsVectors struct {
	Comment    string                        `json:"comment"`
	Address    string                        `json:"address"`
	Specs      []jobSpecVector               `json:"specs"`
	OfferMemos []jobOfferMemoVector          `json:"offerMemos"`
	Payments   []jobPaymentVector            `json:"payments"`
	Escrows    []jobEscrowVector             `json:"escrows"`
	Board      []jobs.Job                    `json:"board"`
	States     map[string]jobStateVector     `json:"states"` // by escrow id
	Sellers    map[string]jobs.SellerRecord  `json:"sellerRecords"`
	Buyers     map[string]jobs.BuyerRecord   `json:"buyerRecords"`
	Arbiters   map[string]jobs.ArbiterRecord `json:"arbiterRecords"`
	// ArbiterWarnings are jobs.ArbiterWarnings of each record above, and of
	// the made-up records in WarningCases.
	ArbiterWarnings map[string][]jobs.ArbiterWarning `json:"arbiterWarnings"`
	WarningCases    []arbiterWarningCase             `json:"arbiterWarningCases"`
	// OfferArbiters: for each offer on job H, which arbiters its terms
	// accept ("" is a hire naming none).
	OfferArbiters []offerArbitersVector `json:"offerArbiters"`
	// OfferNotes are jobs.OfferNote's answers (error true when it refuses).
	OfferNotes  []offerNoteVector              `json:"offerNotes"`
	Protected   map[string]map[string]bool     `json:"sellerProtected"` // job id -> trusted arbiter ("" none) -> protected
	Known       map[string][]jobs.KnownArbiter `json:"knownArbiters"`   // jobs.KnownArbiters
	ProtectedOn []jobProtectedOnVector         `json:"sellerProtectedOn"`
	EscrowMsgs  []jobMsgVector                 `json:"escrowMsgs"`
	Memos       map[string]map[string]string   `json:"memos"` // kind -> args -> memo
	Inbox       map[string][]jobs.InboxItem    `json:"inbox"` // address -> jobs.Inbox over board and states
	Matching    []jobMatchingVector            `json:"matching"`
	DockerArgs  []jobDockerArgsVector          `json:"dockerArgs"`
	OpenFor     []jobOpenForVector             `json:"openFor"`     // jobs.ParseOpenFor
	Expiry      []jobExpiryVector              `json:"expiry"`      // jobs.OpenUntil and jobs.Expired
	DropExpired []jobDropExpiredVector         `json:"dropExpired"` // jobs.DropExpired
}

// jobOpenForVector is jobs.ParseOpenFor: seconds and whether it's valid.
type jobOpenForVector struct {
	Input   string `json:"input"`
	Seconds int64  `json:"seconds"`
	OK      bool   `json:"ok"`
}

// jobExpiryVector is jobs.OpenUntil and jobs.Expired for a job posted at
// job.time whose spec sets openFor, read at now.
type jobExpiryVector struct {
	Job       jobs.Job `json:"job"`
	OpenFor   string   `json:"openFor"`
	Now       string   `json:"now"`
	OpenUntil string   `json:"openUntil"`
	Expired   bool     `json:"expired"`
}

// jobDropExpiredVector is jobs.DropExpired over items, the jobs in expired
// having passed their openFor.
type jobDropExpiredVector struct {
	Items   []jobs.InboxItem `json:"items"`
	Expired []string         `json:"expired"`
	Want    []jobs.InboxItem `json:"want"`
}

// jobMatchingVector is jobs.Matching over the board for self's skills, with
// the jobs' texts (a job missing from texts can't be read), and merged:
// jobs.Inbox and the matches, ordered by jobs.SortInbox.
// specArbA and specArbB are arbiter addresses for spec and matching vectors.
var specArbA, specArbB = "aether1" + strings.Repeat("q", 58), "aether1" + strings.Repeat("p", 58)

// arbiterTexts is texts with job id's text stating arbiter.
func arbiterTexts(texts map[string]jobs.JobText, id, arbiter string) map[string]jobs.JobText {
	out := map[string]jobs.JobText{}
	for k, t := range texts {
		out[k] = t
	}
	t := out[id]
	t.Arbiter = arbiter
	out[id] = t
	return out
}

type jobMatchingVector struct {
	Self   string                  `json:"self"`
	Skills []string                `json:"skills"`
	Terms  string                  `json:"terms,omitempty"` // the seller's arbiter terms (MatchingFor)
	Limit  int                     `json:"limit"`
	Texts  map[string]jobs.JobText `json:"texts"`
	Want   []jobs.InboxItem        `json:"want"`
	Merged []jobs.InboxItem        `json:"merged"`
}

// jobProtectedOnVector is one hire's SellerProtectedOn on a chain.
type jobProtectedOnVector struct {
	Hire    jobs.Hire `json:"hire"`
	ChainID string    `json:"chainId"`
	Trusted string    `json:"trusted"`
	Want    bool      `json:"want"`
}

func buildJobs(t *testing.T) jobsVectors {
	v := jobsVectors{
		Comment: "go test ./clients/vectors -update-vectors regenerates this from package jobs",
		Address: jobs.Address(),
	}

	specs := []struct {
		name string
		spec jobs.Spec
	}{
		{"minimal", jobs.Spec{Title: "Summarize the seat rule", Description: "One page, plain words."}},
		{"full", jobs.Spec{Title: "Translate the README", Description: "Into Spanish.\nKeep the code blocks as they are.", Budget: "0.3 AETH", DeliverWithin: "48h", Tags: []string{"translation", "spanish"}}},
		{"escapes", jobs.Spec{Title: "<b>Tom & Jerry</b> café ✓ 🚀", Description: "tab\there, quote \" backslash \\ ctl \x01 \x1f bell \b feed \f line-sep   para-sep   del \x7f end", Budget: "2 USDC", Tags: []string{"a<b", "é"}}},
		{"title at the limit", jobs.Spec{Title: strings.Repeat("é", jobs.MaxTitle), Description: "x"}},
		{"empty tags dropped", jobs.Spec{Title: "t", Description: "d", Tags: []string{}}},
		{"checked", jobs.Spec{Title: "FizzBuzz in Go", Description: "Pass the tests.", Budget: "1 AETH", Tags: []string{"code"},
			Check: &jobs.Check{Image: "docker.io/library/golang@sha256:" + strings.Repeat("0a", 32), Command: []string{"sh", "/aether/check"},
				Script:         "#!/bin/sh\nset -e\ncp /aether/delivery /tmp/main.go && cd /tmp && go run main.go | diff - <(printf '1\\n2\\nFizz\\n') && echo \"<ok> & done\"\n",
				TimeoutSeconds: 120, ReferenceHash: strings.Repeat("c", 64)}}},
		{"open for 72h", jobs.Spec{Title: "Proofread the guide", Description: "Typos only.", DeliverWithin: "24h", OpenFor: "72h", Tags: []string{"docs"}}},
		{"open for 14d", jobs.Spec{Title: "t", Description: "d", OpenFor: "14d"}},
		{"checked, minimal", jobs.Spec{Title: "t", Description: "d", Check: &jobs.Check{Image: "ghcr.io/a/b-c_d.e:1@sha256:" + strings.Repeat("f", 64), Command: []string{"true"}}}},
		{"states its arbiter", jobs.Spec{Title: "Logos", Description: "SVG.", Tags: []string{"logos"}, Check: &jobs.Check{Image: "alpine@sha256:" + strings.Repeat("f", 64), Command: []string{"true"}}, Arbiter: specArbA}},
		{"states no arbiter", jobs.Spec{Title: "t", Description: "d", Arbiter: "none"}},
	}
	for _, s := range specs {
		b, h, err := s.spec.Encode()
		require.NoError(t, err, s.name)
		raw, err := json.Marshal(s.spec)
		require.NoError(t, err)
		v.Specs = append(v.Specs, jobSpecVector{Name: s.name, Spec: raw, Bytes: string(b), Hash: h})
	}
	bad := []struct {
		name string
		spec jobs.Spec
	}{
		{"no title", jobs.Spec{Title: "  ", Description: "d"}},
		{"no description", jobs.Spec{Title: "t", Description: " "}},
		{"title over the limit", jobs.Spec{Title: strings.Repeat("é", jobs.MaxTitle+1), Description: "d"}},
		{"budget without a unit", jobs.Spec{Title: "t", Description: "d", Budget: "2"}},
		{"too many tags", jobs.Spec{Title: "t", Description: "d", Tags: []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}}},
		{"empty tag", jobs.Spec{Title: "t", Description: "d", Tags: []string{""}}},
		{"long tag", jobs.Spec{Title: "t", Description: "d", Tags: []string{strings.Repeat("x", 33)}}},
		{"long deliverWithin", jobs.Spec{Title: "t", Description: "d", DeliverWithin: strings.Repeat("x", 41)}},
		{"openFor in minutes", jobs.Spec{Title: "t", Description: "d", OpenFor: "90m"}},
		{"openFor over 90 days", jobs.Spec{Title: "t", Description: "d", OpenFor: "91d"}},
		{"openFor zero", jobs.Spec{Title: "t", Description: "d", OpenFor: "0h"}},
		{"check image by tag", jobs.Spec{Title: "t", Description: "d", Check: &jobs.Check{Image: "alpine:3.20", Command: []string{"true"}}}},
		{"check with no command", jobs.Spec{Title: "t", Description: "d", Check: &jobs.Check{Image: "alpine@sha256:" + strings.Repeat("f", 64)}}},
		{"check with an empty argument", jobs.Spec{Title: "t", Description: "d", Check: &jobs.Check{Image: "alpine@sha256:" + strings.Repeat("f", 64), Command: []string{"sh", ""}}}},
		{"check timeout too long", jobs.Spec{Title: "t", Description: "d", Check: &jobs.Check{Image: "alpine@sha256:" + strings.Repeat("f", 64), Command: []string{"true"}, TimeoutSeconds: 601}}},
		{"check script too long", jobs.Spec{Title: "t", Description: "d", Check: &jobs.Check{Image: "alpine@sha256:" + strings.Repeat("f", 64), Command: []string{"true"}, Script: strings.Repeat("s", jobs.MaxCheckScript+1)}}},
		{"check reference not a hash", jobs.Spec{Title: "t", Description: "d", Check: &jobs.Check{Image: "alpine@sha256:" + strings.Repeat("f", 64), Command: []string{"true"}, ReferenceHash: "nope"}}},
		{"arbiter not an address", jobs.Spec{Title: "t", Description: "d", Arbiter: "aether1nope"}},
		{"arbiter none in capitals", jobs.Spec{Title: "t", Description: "d", Arbiter: "None"}},
		{"spec over 16 KiB encoded", jobs.Spec{Title: "t", Description: strings.Repeat("é", jobs.MaxDescription), Check: &jobs.Check{Image: "alpine@sha256:" + strings.Repeat("f", 64), Command: []string{"true"}, Script: strings.Repeat("s", jobs.MaxCheckScript)}}},
	}
	for _, s := range bad {
		_, _, err := s.spec.Encode()
		require.Error(t, err, s.name)
		raw, err := json.Marshal(s.spec)
		require.NoError(t, err)
		v.Specs = append(v.Specs, jobSpecVector{Name: s.name, Spec: raw, Error: true})
	}

	id := "0123456789abcdef"
	for _, o := range []jobOfferMemoVector{
		{ID: id, Price: "1.5 AETH"}, {ID: id, Price: "2USDC", Note: "in a day"}, {ID: id, Price: "0.25 uaeth", Note: "é"},
		{ID: "0123456789ABCDEF", Price: "1 AETH"}, {ID: id, Price: "1"}, {ID: id, Price: "1 AETH", Note: strings.Repeat("x", jobs.MaxNote+1)},
		{ID: id, Price: "-1 AETH"}, {ID: "0123", Price: "1 AETH"},
	} {
		m, err := jobs.OfferMemo(o.ID, o.Price, o.Note)
		if err != nil {
			o.Error = true
		} else {
			o.Memo = m
		}
		v.OfferMemos = append(v.OfferMemos, o)
	}
	work := strings.Repeat("ab", 32)
	v.Memos = map[string]map[string]string{
		"post":    {work: jobs.PostMemo(work)},
		"deliver": {id + "|" + work: jobs.DeliverMemo(id, work)},
		"close":   {id: jobs.CloseMemo(id)},
		"terms":   {id: jobs.Terms(id)},
	}
	invitee := "aether1" + strings.Repeat("q", 58)
	inviteMemos := map[string]string{}
	for _, seller := range []string{invitee, "aether1" + strings.Repeat("b", 58), strings.ToUpper(invitee), "cosmos1" + strings.Repeat("q", 58), "aether1short"} {
		for _, jid := range []string{id, "0123456789ABCDEF"} {
			m, err := jobs.InviteMemo(jid, seller)
			if err != nil {
				m = "" // refused
			}
			inviteMemos[jid+"|"+seller] = m
		}
	}
	v.Memos["invite"] = inviteMemos
	declineMemos := map[string]string{}
	for _, jid := range []string{id, "0123456789ABCDEF", "0123"} {
		m, err := jobs.DeclineMemo(jid)
		if err != nil {
			m = "" // refused
		}
		declineMemos[jid] = m
	}
	v.Memos["decline"] = declineMemos
	withdrawMemos := map[string]string{}
	for _, jid := range []string{id, "0123456789ABCDEF", "0123"} {
		m, err := jobs.WithdrawMemo(jid)
		if err != nil {
			m = "" // refused
		}
		withdrawMemos[jid] = m
	}
	v.Memos["withdraw"] = withdrawMemos
	askMemos := map[string]string{}
	for _, c := range [][2]string{{id, "Is SVG fine?"}, {id, "   "}, {id, ""}, {id, strings.Repeat("q", jobs.MaxQuestionText)}, {id, strings.Repeat("q", jobs.MaxQuestionText+1)},
		{id, "colon: fine"}, {"0123", "Hi?"}} {
		m, err := jobs.AskMemo(c[0], c[1])
		if err != nil {
			m = "" // refused
		}
		askMemos[c[0]+"|"+c[1]] = m
	}
	v.Memos["ask"] = askMemos
	answerMemos := map[string]string{}
	for _, c := range [][3]string{{id, "fedcba9876543210", "Yes."}, {id, "FEDCBA9876543210", "Yes."}, {id, "fedcba9876543210", ""}, {"0123", "fedcba9876543210", "Yes."}} {
		m, err := jobs.AnswerMemo(c[0], c[1], c[2])
		if err != nil {
			m = "" // refused
		}
		answerMemos[c[0]+"|"+c[1]+"|"+c[2]] = m
	}
	v.Memos["answer"] = answerMemos

	// A board: every rule Derive applies, in one history.
	h := func(n int) string { return fmt.Sprintf("%016X", uint64(n)*0x0A0B0C0D0E) + strings.Repeat("0", 48) }
	hash := func(c byte) string { return strings.Repeat(string(c), 64) }
	idOf := func(n int) string { return jobs.IDOf(h(n)) }
	const (
		p1, p2, s1, s2, s3, arb = "aether1poster1", "aether1poster2", "aether1seller1", "aether1seller2", "aether1seller3", "aether1arbiter"
	)
	inv1, inv2 := "aether1"+strings.Repeat("v", 58), "aether1"+strings.Repeat("w", 58)
	type pay = jobPaymentVector
	pays := []pay{
		{Hash: h(1), Height: 10, From: p1, AmountUaeth: "1", Memo: jobs.PostMemo(hash('a'))}, // job A
		{Hash: h(2), Height: 11, From: s1, AmountUaeth: "1", Memo: "job-offer:" + idOf(1) + ":1 AETH:fast"},
		{Hash: h(3), Height: 12, From: s2, AmountUaeth: "1", Memo: "job-offer:" + idOf(1) + ":1.2 AETH"},
		{Hash: h(4), Height: 13, From: s1, AmountUaeth: "1", Memo: "job-offer:" + idOf(1) + ":0.9 AETH"},        // replaces s1's
		{Hash: h(5), Height: 13, From: p1, AmountUaeth: "1", Memo: "job-offer:" + idOf(1) + ":1 AETH"},          // poster: ignored
		{Hash: h(6), Height: 13, From: s3, AmountUaeth: "1", Memo: "job-offer:" + idOf(1) + ":lots"},            // bad price
		{Hash: h(7), Height: 13, From: s3, AmountUaeth: "0", Memo: "job-offer:" + idOf(1) + ":1 AETH"},          // no uaeth
		{Hash: h(8), Height: 13, Code: 5, From: s3, AmountUaeth: "1", Memo: "job-offer:" + idOf(1) + ":1 AETH"}, // failed
		{Hash: h(9), Height: 15, From: s3, AmountUaeth: "1", Memo: "job-offer:" + idOf(1) + ":1 AETH"},          // after the hire
		{Hash: h(10), Height: 16, From: s1, AmountUaeth: "1", Memo: jobs.DeliverMemo(idOf(1), hash('b'))},
		{Hash: h(11), Height: 16, From: s2, AmountUaeth: "1", Memo: jobs.DeliverMemo(idOf(1), hash('c'))}, // not hired
		{Hash: h(12), Height: 17, From: s1, AmountUaeth: "1", Memo: "job-deliver:" + idOf(1) + ":nothex"},
		{Hash: h(13), Height: 18, From: p1, AmountUaeth: "1", Memo: jobs.CloseMemo(idOf(1))}, // after the hire: no effect

		{Hash: h(14), Height: 20, From: p2, AmountUaeth: "5", Memo: jobs.PostMemo(hash('d'))}, // job B
		{Hash: h(15), Height: 21, From: s1, AmountUaeth: "1", Memo: jobs.CloseMemo(idOf(14))}, // not the poster
		{Hash: h(16), Height: 21, From: s2, AmountUaeth: "1", Memo: "job-offer:" + idOf(14) + ":3 USDC"},
		{Hash: h(17), Height: 22, From: p2, AmountUaeth: "1", Memo: jobs.CloseMemo(idOf(14))},
		{Hash: h(18), Height: 23, From: s1, AmountUaeth: "1", Memo: "job-offer:" + idOf(14) + ":1 AETH"},       // after the close
		{Hash: h(28), Height: 23, From: p2, AmountUaeth: "1", Memo: jobs.InvitePrefix + idOf(14) + ":" + inv1}, // invite after the close

		{Hash: h(19), Height: 30, From: p1, AmountUaeth: "1", Memo: jobs.PostMemo(hash('e'))}, // job C: open
		{Hash: h(20), Height: 30, From: p1, AmountUaeth: "1", Memo: "job-post:NOTAHASH"},
		{Hash: h(21), Height: 31, Code: 11, From: p1, AmountUaeth: "1", Memo: jobs.PostMemo(hash('f'))},
		{Hash: h(19), Height: 32, From: p2, AmountUaeth: "1", Memo: jobs.PostMemo(hash('f'))},                                   // same id again
		{Hash: h(29), Height: 33, From: p1, AmountUaeth: "1", Memo: jobs.InvitePrefix + idOf(19) + ":" + inv1},                  // invited
		{Hash: h(30), Height: 34, From: p1, AmountUaeth: "1", Memo: jobs.InvitePrefix + idOf(19) + ":" + inv1},                  // again: the first stands
		{Hash: h(31), Height: 34, From: s1, AmountUaeth: "1", Memo: jobs.InvitePrefix + idOf(19) + ":" + inv2},                  // not the poster
		{Hash: h(32), Height: 35, From: p1, AmountUaeth: "1", Memo: jobs.InvitePrefix + idOf(19) + ":" + s1},                    // not a full address
		{Hash: h(33), Height: 35, From: p1, AmountUaeth: "0", Memo: jobs.InvitePrefix + idOf(19) + ":" + inv2},                  // no uaeth
		{Hash: h(34), Height: 36, From: p1, AmountUaeth: "1", Memo: jobs.InvitePrefix + idOf(19) + ":" + inv2},                  // invited
		{Hash: h(35), Height: 37, From: p1, AmountUaeth: "1", Memo: jobs.InvitePrefix + idOf(19) + ":" + strings.ToUpper(inv2)}, // upper case

		{Hash: h(22), Height: 40, From: p1, AmountUaeth: "1", Memo: jobs.PostMemo(hash('1'))}, // job D: arbiter, refund
		{Hash: h(23), Height: 42, From: s2, AmountUaeth: "1", Memo: jobs.DeliverMemo(idOf(22), hash('2'))},
		{Hash: h(24), Height: 50, From: p2, AmountUaeth: "1", Memo: jobs.PostMemo(hash('3'))}, // job E: paid by deadline
		{Hash: h(25), Height: 52, From: s1, AmountUaeth: "1", Memo: jobs.DeliverMemo(idOf(24), hash('4'))},
		{Hash: h(26), Height: 60, From: p2, AmountUaeth: "1", Memo: jobs.PostMemo(hash('5'))},                  // job F: arbiter refunds undelivered
		{Hash: h(27), Height: 70, From: arb, AmountUaeth: "1", Memo: jobs.PostMemo(hash('6'))},                 // job G: arbiter posts, names itself? no: hires s3
		{Hash: h(36), Height: 80, From: p2, AmountUaeth: "1", Memo: jobs.PostMemo(hash('7'))},                  // job H: open with offers
		{Hash: h(37), Height: 81, From: p2, AmountUaeth: "1", Memo: jobs.InvitePrefix + idOf(36) + ":" + inv1}, // inv1 invited, then offers
		{Hash: h(38), Height: 82, From: inv1, AmountUaeth: "1", Memo: "job-offer:" + idOf(36) + ":2 AETH"},
		{Hash: h(39), Height: 82, From: s3, AmountUaeth: "1", Memo: "job-offer:" + idOf(36) + ":3 AETH"},
		{Hash: h(40), Height: 90, From: p2, AmountUaeth: "1", Memo: jobs.PostMemo(hash('8'))}, // job I: delivered, escrow open
		{Hash: h(41), Height: 92, From: s2, AmountUaeth: "1", Memo: jobs.DeliverMemo(idOf(40), hash('9'))},
		{Hash: h(42), Height: 95, From: p1, AmountUaeth: "1", Memo: jobs.PostMemo(hash('0'))},        // job J: hired, escrow state unknown
		{Hash: h(43), Height: 38, From: inv2, AmountUaeth: "1", Memo: jobs.DeclinePrefix + idOf(19)}, // inv2 declines job 30
		{Hash: h(44), Height: 39, From: inv2, AmountUaeth: "1", Memo: jobs.DeclinePrefix + idOf(19)}, // again: the first stands
		{Hash: h(45), Height: 39, From: s1, AmountUaeth: "1", Memo: jobs.DeclinePrefix + idOf(19)},   // not invited
		{Hash: h(46), Height: 83, From: inv2, AmountUaeth: "1", Memo: jobs.DeclinePrefix + idOf(36)}, // not invited to job H
		{Hash: h(47), Height: 84, From: inv1, AmountUaeth: "1", Memo: jobs.DeclinePrefix + idOf(36)}, // inv1 declines after offering: counts
		{Hash: h(48), Height: 83, From: s2, AmountUaeth: "1", Memo: "job-offer:" + idOf(36) + ":2.5 AETH"},
		{Hash: h(49), Height: 85, From: s2, AmountUaeth: "1", Memo: jobs.WithdrawPrefix + idOf(36)},        // s2 withdraws: its offer is gone
		{Hash: h(50), Height: 85, From: s3, AmountUaeth: "1", Memo: jobs.WithdrawPrefix + idOf(36)},        // s3 withdraws...
		{Hash: h(51), Height: 86, From: s3, AmountUaeth: "1", Memo: "job-offer:" + idOf(36) + ":3.5 AETH"}, // ...and offers again: counts
		{Hash: h(52), Height: 86, From: s1, AmountUaeth: "1", Memo: jobs.WithdrawPrefix + idOf(36)},        // no offer: nothing
		{Hash: h(53), Height: 16, From: s2, AmountUaeth: "1", Memo: jobs.WithdrawPrefix + idOf(1)},         // after the hire: s2's offer stays
		{Hash: h(54), Height: 87, From: s3, AmountUaeth: "0", Memo: jobs.WithdrawPrefix + idOf(36)},        // no uaeth
		{Hash: h(55), Height: 83, From: s3, AmountUaeth: "1", Memo: jobs.AskPrefix + idOf(36) + ":Is SVG fine?"},
		{Hash: h(56), Height: 83, From: p2, AmountUaeth: "1", Memo: jobs.AskPrefix + idOf(36) + ":my own job"},         // the poster: ignored
		{Hash: h(57), Height: 84, From: inv1, AmountUaeth: "1", Memo: jobs.AskPrefix + idOf(36) + ":When: by Friday?"}, // unanswered
		{Hash: h(58), Height: 85, From: p2, AmountUaeth: "1", Memo: jobs.AnswerPrefix + idOf(36) + ":" + idOf(55) + ":Yes, SVG."},
		{Hash: h(59), Height: 85, From: s1, AmountUaeth: "1", Memo: jobs.AnswerPrefix + idOf(36) + ":" + idOf(57) + ":Friday."},     // not the poster
		{Hash: h(60), Height: 86, From: s3, AmountUaeth: "1", Memo: jobs.AskPrefix + idOf(36) + ":"},                                // empty
		{Hash: h(64), Height: 86, From: p2, AmountUaeth: "1", Memo: jobs.AnswerPrefix + idOf(36) + ":" + idOf(55) + ":SVG or PDF."}, // replaces the answer
		{Hash: h(61), Height: 16, From: s2, AmountUaeth: "1", Memo: jobs.AskPrefix + idOf(1) + ":after the hire?"},                  // after the hire, not the hired seller
		{Hash: h(62), Height: 16, From: s1, AmountUaeth: "1", Memo: jobs.AskPrefix + idOf(1) + ":which colours?"},                   // the hired seller: counts
		{Hash: h(63), Height: 23, From: s1, AmountUaeth: "1", Memo: jobs.AskPrefix + idOf(14) + ":still open?"},                     // after the close
		{Hash: h(65), Height: 87, From: s2, AmountUaeth: "1", Memo: jobs.AskPrefix + idOf(36) + ":PDF ok?"},                         // s2 withdrew its offer, then asks
		{Hash: h(66), Height: 88, From: p2, AmountUaeth: "1", Memo: jobs.AnswerPrefix + idOf(36) + ":" + idOf(65) + ":Yes."},        // s2's inbox: answered
		{Hash: h(67), Height: 97, From: s1, AmountUaeth: "1", Memo: jobs.AskPrefix + idOf(42) + ":Which font?"},                     // the hired seller, after the hire
		{Hash: h(68), Height: 98, From: p1, AmountUaeth: "1", Memo: jobs.AnswerPrefix + idOf(42) + ":" + idOf(67) + ":Inter."},      // s1's inbox: answered
		{Hash: h(69), Height: 100, From: p2, AmountUaeth: "1", Memo: jobs.PostMemo(hash('f'))},                                      // job F: its 50 offer places fill up
	}
	// Job F: 50 sellers fill its offer places; a 51st is dropped, but a
	// seller the poster invited still gets its offer kept.
	for i := 0; i < jobs.MaxOffers; i++ {
		pays = append(pays, pay{Hash: h(200 + i), Height: 101, From: fmt.Sprintf("aether1filler%02d", i), AmountUaeth: "1",
			Memo: "job-offer:" + idOf(69) + ":0.1 AETH"})
	}
	invF := "aether1" + strings.Repeat("x", 58)
	invMemo, err := jobs.InviteMemo(idOf(69), invF)
	require.NoError(t, err)
	pays = append(pays,
		pay{Hash: h(260), Height: 102, From: p2, AmountUaeth: "1", Memo: invMemo},
		pay{Hash: h(261), Height: 103, From: "aether1filler50", AmountUaeth: "1", Memo: "job-offer:" + idOf(69) + ":0.1 AETH"}, // over the cap: dropped
		pay{Hash: h(262), Height: 103, From: invF, AmountUaeth: "1", Memo: "job-offer:" + idOf(69) + ":0.2 AETH"},              // invited: kept
	)
	// And its 20 question places: filled by four askers (5 each), a 21st
	// dropped, the invited seller's question kept.
	for i := 0; i < jobs.MaxQuestions; i++ {
		pays = append(pays, pay{Hash: h(270 + i), Height: 104, From: fmt.Sprintf("aether1filler%02d", i/jobs.MaxQuestionsEach), AmountUaeth: "1",
			Memo: jobs.AskPrefix + idOf(69) + ":Question " + fmt.Sprint(i) + "?"})
	}
	pays = append(pays,
		pay{Hash: h(290), Height: 105, From: "aether1filler10", AmountUaeth: "1", Memo: jobs.AskPrefix + idOf(69) + ":One more?"}, // over the cap: dropped
		pay{Hash: h(291), Height: 105, From: invF, AmountUaeth: "1", Memo: jobs.AskPrefix + idOf(69) + ":Which format?"},          // invited: kept
	)
	// Job H: offers with arbiter terms in front of their notes.
	pays = append(pays, pay{Hash: h(300), Height: 110, From: p1, AmountUaeth: "1", Memo: jobs.PostMemo(hash('8'))})
	for i, note := range []string{
		"arbiters=none no arbiter, please",
		"arbiters=" + arbA + " this one only",
		"arbiters=" + arbB,
		"arbiters=" + arbA + ",x two: a plain note",
		"arbiters=aether1short not an address: a plain note",
		"arbiters=" + arbA + "," + arbB + " over the note limit: the offer is dropped",
		"Arbiters=none case matters: a plain note",
		"no terms at all",
	} {
		pays = append(pays, pay{Hash: h(301 + i), Height: 111, From: fmt.Sprintf("aether1termseller%d", i), AmountUaeth: "1",
			Memo: "job-offer:" + idOf(300) + ":1 AETH:" + note})
	}
	escrows := []jobEscrowVector{
		{ID: 7, Payer: p1, Payee: s1, Amount: "900000uaeth", ExpiresAt: 1_800_000_000, OnExpiry: "ON_EXPIRY_RELEASE", Terms: jobs.Terms(idOf(1)), TxHash: "E1", Height: 14},
		{ID: 8, Payer: p1, Payee: s2, Amount: "1uaeth", ExpiresAt: 1_800_000_000, OnExpiry: "ON_EXPIRY_RELEASE", Terms: jobs.Terms(idOf(1)), TxHash: "E2", Height: 14},   // second hire: ignored
		{ID: 9, Payer: p2, Payee: s1, Amount: "1uaeth", ExpiresAt: 1_800_000_000, OnExpiry: "ON_EXPIRY_RELEASE", Terms: jobs.Terms(idOf(14)), TxHash: "E3", Height: 24},  // after close
		{ID: 10, Payer: s1, Payee: s2, Amount: "1uaeth", ExpiresAt: 1_800_000_000, OnExpiry: "ON_EXPIRY_RELEASE", Terms: jobs.Terms(idOf(19)), TxHash: "E4", Height: 31}, // not the poster
		{ID: 11, Payer: p1, Payee: s2, Arbiter: arb, Amount: "2000000uaeth", ExpiresAt: 1_800_000_000, OnExpiry: "ON_EXPIRY_REFUND", Terms: jobs.Terms(idOf(22)), TxHash: "E5", Height: 41},
		{ID: 12, Payer: p2, Payee: s1, Amount: "3000000ibc/064D", ExpiresAt: 1_800_000_000, OnExpiry: "ON_EXPIRY_RELEASE", Terms: jobs.Terms(idOf(24)), TxHash: "E6", Height: 51},
		{ID: 13, Payer: p2, Payee: s3, Arbiter: arb, Amount: "1uaeth", ExpiresAt: 1_800_000_000, OnExpiry: "ON_EXPIRY_RELEASE", Terms: jobs.Terms(idOf(26)), TxHash: "E7", Height: 61},
		{ID: 14, Payer: arb, Payee: s3, Amount: "1uaeth", ExpiresAt: 1_800_000_000, OnExpiry: "ON_EXPIRY_UNSPECIFIED", Terms: jobs.Terms(idOf(27)), TxHash: "E8", Height: 71},
		{ID: 15, Payer: p1, Payee: s3, Amount: "1uaeth", ExpiresAt: 1_800_000_000, OnExpiry: "ON_EXPIRY_RELEASE", Terms: "job:ffffffffffffffff", TxHash: "E9", Height: 72}, // no such job
		{ID: 16, Payer: p2, Payee: s2, Amount: "1000000uaeth", ExpiresAt: 1_800_000_000, OnExpiry: "ON_EXPIRY_RELEASE", Terms: jobs.Terms(idOf(40)), TxHash: "E10", Height: 91},
		{ID: 17, Payer: p1, Payee: s1, Amount: "1000000uaeth", ExpiresAt: 1_800_000_000, OnExpiry: "ON_EXPIRY_RELEASE", Terms: jobs.Terms(idOf(42)), TxHash: "E11", Height: 96}, // not in states
	}
	v.Payments, v.Escrows = pays, escrows

	var ps []wallet.IncomingPayment
	for _, p := range pays {
		amt, ok := math.NewIntFromString(p.AmountUaeth)
		require.True(t, ok)
		ps = append(ps, wallet.IncomingPayment{Hash: p.Hash, Height: p.Height, Code: p.Code, From: p.From, Memo: p.Memo,
			Amount: sdk.NewCoins(sdk.NewCoin("uaeth", amt))})
	}
	var es []wallet.EscrowCreated
	for _, e := range escrows {
		es = append(es, wallet.EscrowCreated{ID: e.ID, Payer: e.Payer, Payee: e.Payee, Arbiter: e.Arbiter, Amount: e.Amount,
			ExpiresAt: e.ExpiresAt, OnExpiry: e.OnExpiry, Terms: e.Terms, TxHash: e.TxHash, Height: e.Height})
	}
	v.Board = jobs.Derive(ps, es)

	v.States = map[string]jobStateVector{
		"7":  {Status: jobs.EscrowReleased, By: p1},
		"11": {Status: jobs.EscrowRefunded, By: arb},
		"12": {Status: jobs.EscrowReleased, By: "expiry"},
		"13": {Status: jobs.EscrowRefunded, By: arb},
		"14": {Status: jobs.EscrowOpen},
		"16": {Status: jobs.EscrowReleased, By: p2}, // seller2, paid by its buyer: the arbiter refunded it on escrow 11
	}
	state := func(hr jobs.Hire) (jobs.EscrowState, error) {
		s, ok := v.States[strings.TrimSpace(jsonNum(hr.EscrowID))]
		if !ok {
			return jobs.EscrowState{Status: jobs.EscrowUnknown}, nil
		}
		return jobs.EscrowState{Status: s.Status, By: s.By}, nil
	}
	v.Sellers, v.Buyers, v.Arbiters = map[string]jobs.SellerRecord{}, map[string]jobs.BuyerRecord{}, map[string]jobs.ArbiterRecord{}
	for _, a := range []string{s1, s2, s3, p1} {
		v.Sellers[a] = jobs.SellerRecordOf(v.Board, a, state)
	}
	for _, a := range []string{p1, p2, arb, s1} {
		v.Buyers[a] = jobs.BuyerRecordOf(v.Board, a, state)
	}
	for _, a := range []string{arb, p1, ""} {
		v.Arbiters[a] = jobs.ArbiterRecordOf(v.Board, a, state)
		if v.ArbiterWarnings == nil {
			v.ArbiterWarnings = map[string][]jobs.ArbiterWarning{}
		}
		v.ArbiterWarnings[a] = jobs.ArbiterWarnings(v.Arbiters[a])
		v.WarningCases = arbiterWarningCases()
		v.OfferArbiters, v.OfferNotes = offerArbiterVectors(v.Board, idOf(300))
	}
	v.Inbox = map[string][]jobs.InboxItem{}
	for _, a := range []string{p1, p2, s1, s2, s3, arb, inv1, inv2, ""} {
		v.Inbox[a] = jobs.Inbox(v.Board, a, state)
	}
	var open80, open30 string
	for _, j := range v.Board {
		switch {
		case j.State == jobs.StateOpen && j.Height == 80:
			open80 = j.ID
		case j.State == jobs.StateOpen && j.Height == 30:
			open30 = j.ID
		}
	}
	both := map[string]jobs.JobText{open80: {Title: "Translate a README into Spanish", Tags: []string{"docs"}}, open30: {Title: "Write a haiku", Tags: []string{"Poetry"}}}
	only80 := map[string]jobs.JobText{open80: both[open80]}
	for _, c := range []jobMatchingVector{
		{Self: s1, Skills: []string{"Spanish", "translation", "poetry"}, Texts: both},
		{Self: s1, Skills: []string{"Spanish", "poetry"}, Texts: only80}, // job 30's text can't be read
		{Self: s2, Skills: []string{"spanish", "haiku"}, Limit: 1, Texts: both},
		{Self: s3, Skills: []string{"spanish", "poetry"}, Texts: both},   // offered on job 80
		{Self: inv1, Skills: []string{"spanish", "poetry"}, Texts: both}, // invited to both
		{Self: p2, Skills: []string{"spanish", "readme"}, Texts: both},   // its own job
		{Self: s1, Skills: []string{"rust"}, Texts: both},
		{Self: s1, Skills: nil, Texts: both},
		{Self: "", Skills: []string{"spanish"}, Texts: both},
		// The job at 80 states an arbiter: terms refusing it leave it out.
		{Self: s1, Skills: []string{"Spanish", "poetry"}, Terms: "none", Texts: arbiterTexts(both, open80, specArbA)},
		{Self: s1, Skills: []string{"Spanish", "poetry"}, Terms: specArbB, Texts: arbiterTexts(both, open80, specArbA)},
		{Self: s1, Skills: []string{"Spanish", "poetry"}, Terms: specArbA, Texts: arbiterTexts(both, open80, specArbA)},
		{Self: s1, Skills: []string{"Spanish", "poetry"}, Terms: specArbA, Texts: arbiterTexts(both, open80, "none")},
		{Self: s1, Skills: []string{"Spanish", "poetry"}, Terms: "none", Texts: arbiterTexts(both, open80, "none")},
	} {
		text := func(j jobs.Job) (jobs.JobText, bool) { t, ok := c.Texts[j.ID]; return t, ok }
		c.Want = jobs.MatchingFor(v.Board, c.Self, c.Skills, c.Terms, text, c.Limit)
		c.Merged = append(jobs.Inbox(v.Board, c.Self, state), c.Want...)
		jobs.SortInbox(c.Merged)
		v.Matching = append(v.Matching, c)
	}
	for _, in := range []string{"72h", "1h", "14d", "90d", "91d", "2161h", "2160h", "0h", "0d", "", "1.5h", "30m", "3H", "1w", " 2h", "12345h", "007h"} {
		d, ok := jobs.ParseOpenFor(in)
		v.OpenFor = append(v.OpenFor, jobOpenForVector{Input: in, Seconds: int64(d / time.Second), OK: ok})
	}
	posted := "2026-12-20T10:00:00Z"
	for _, c := range []jobExpiryVector{
		{Job: jobs.Job{ID: "e1", State: jobs.StateOpen, Time: posted}, OpenFor: "72h", Now: "2026-12-23T09:59:59Z"},
		{Job: jobs.Job{ID: "e2", State: jobs.StateOpen, Time: posted}, OpenFor: "72h", Now: "2026-12-23T10:00:00Z"},
		{Job: jobs.Job{ID: "e3", State: jobs.StateOpen, Time: "2026-12-20T04:00:00-06:00"}, OpenFor: "1d", Now: "2026-12-21T10:00:00Z"},
		{Job: jobs.Job{ID: "e4", State: jobs.StateHired, Time: posted}, OpenFor: "1h", Now: "2027-01-01T00:00:00Z"},
		{Job: jobs.Job{ID: "e5", State: jobs.StateOpen, Time: posted}, OpenFor: "", Now: "2027-01-01T00:00:00Z"},
		{Job: jobs.Job{ID: "e6", State: jobs.StateOpen, Time: ""}, OpenFor: "1h", Now: "2027-01-01T00:00:00Z"},
		{Job: jobs.Job{ID: "e7", State: jobs.StateOpen, Time: posted}, OpenFor: "30m", Now: "2027-01-01T00:00:00Z"},
		{Job: jobs.Job{ID: "e8", State: jobs.StateClosed, Time: posted}, OpenFor: "1h", Now: "2027-01-01T00:00:00Z"},
	} {
		now, err := time.Parse(time.RFC3339, c.Now)
		require.NoError(t, err)
		s := &jobs.Spec{OpenFor: c.OpenFor}
		c.OpenUntil, c.Expired = jobs.OpenUntil(c.Job, s), jobs.Expired(c.Job, s, now)
		v.Expiry = append(v.Expiry, c)
	}
	for _, m := range v.Matching {
		if len(m.Merged) == 0 {
			continue
		}
		for _, gone := range [][]string{{open80}, {open30, open80}, {}} {
			set := map[string]bool{}
			for _, id := range gone {
				set[id] = true
			}
			items := append([]jobs.InboxItem(nil), m.Merged...)
			v.DropExpired = append(v.DropExpired, jobDropExpiredVector{Items: m.Merged, Expired: gone,
				Want: jobs.DropExpired(items, func(id string) bool { return set[id] })})
		}
		if len(v.DropExpired) >= 9 {
			break
		}
	}
	v.Protected = map[string]map[string]bool{}
	for _, j := range v.Board {
		if j.Hire == nil {
			continue
		}
		v.Protected[j.ID] = map[string]bool{"": j.Hire.SellerProtectedWith(""), arb: j.Hire.SellerProtectedWith(arb), s1: j.Hire.SellerProtectedWith(s1)}
	}

	v.Known = jobs.KnownArbiters
	known, _ := jobs.DefaultArbiter("aether-1")
	for _, c := range []struct {
		hire           jobs.Hire
		chain, trusted string
	}{
		{jobs.Hire{OnExpiry: "release", Arbiter: known.Address}, "aether-1", ""},
		{jobs.Hire{OnExpiry: "refund", Arbiter: known.Address}, "aether-1", ""},
		{jobs.Hire{OnExpiry: "release", Arbiter: known.Address}, "aether-rc-dev", ""},
		{jobs.Hire{OnExpiry: "release", Arbiter: known.Address}, "aether-rc-dev", known.Address},
		{jobs.Hire{OnExpiry: "release", Arbiter: arb}, "aether-1", ""},
		{jobs.Hire{OnExpiry: "release", Arbiter: arb}, "aether-1", arb},
		{jobs.Hire{OnExpiry: "release"}, "aether-1", ""},
		{jobs.Hire{OnExpiry: "refund"}, "aether-1", ""},
	} {
		v.ProtectedOn = append(v.ProtectedOn, jobProtectedOnVector{Hire: c.hire, ChainID: c.chain, Trusted: c.trusted, Want: c.hire.SellerProtectedOn(c.chain, c.trusted)})
	}

	// The escrow messages a hire and its settlement sign.
	payer := "aether18ekv03uy6a62xcav8cmcyz2ud54kjuz4nzs87w7lxdla24se0fwszhwdm7"
	payee := "aether1vmafl8f3s6uuzwnxkqz0eza47v6ecn0tdhs46k"
	msgs := []struct {
		name string
		m    interface {
			Marshal() ([]byte, error)
		}
		url string
	}{
		{"create", &escrow.MsgCreateEscrow{Payer: payer, Payee: payee, Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_500_000)),
			ExpiresAt: 1_800_000_000, OnExpiry: escrow.ON_EXPIRY_RELEASE, Terms: jobs.Terms(id)}, "/aether.escrow.v1.MsgCreateEscrow"},
		{"create with arbiter, refund", &escrow.MsgCreateEscrow{Payer: payer, Payee: payee, Arbiter: v.Address,
			Amount:    sdk.NewCoins(sdk.NewInt64Coin("ibc/794C7D7F3B857713878A3A1927251FA6AC1EEE520424C1F6FAFE9BA26D476138", 2_000_000)),
			ExpiresAt: 1_700_000_123, OnExpiry: escrow.ON_EXPIRY_REFUND, Terms: jobs.Terms(id)}, "/aether.escrow.v1.MsgCreateEscrow"},
		{"release", &escrow.MsgReleaseEscrow{Sender: payer, Id: 42}, "/aether.escrow.v1.MsgReleaseEscrow"},
		{"refund", &escrow.MsgRefundEscrow{Sender: payee, Id: 300}, "/aether.escrow.v1.MsgRefundEscrow"},
	}
	for _, m := range msgs {
		bz, err := m.m.Marshal()
		require.NoError(t, err)
		fields, err := json.Marshal(m.m)
		require.NoError(t, err)
		v.EscrowMsgs = append(v.EscrowMsgs, jobMsgVector{Name: m.name, TypeURL: m.url, Fields: fields, Bytes: hex.EncodeToString(bz)})
	}
	for _, c := range []jobDockerArgsVector{
		{Check: jobs.Check{Image: "docker.io/library/alpine@sha256:" + strings.Repeat("1", 64), Command: []string{"sh", jobs.CheckScriptPath}, Script: "true"},
			DeliveryFile: "/tmp/aether-check-1/delivery", ScriptFile: "/tmp/aether-check-1/check"},
		{Check: jobs.Check{Image: "ghcr.io/x/y@sha256:" + strings.Repeat("2", 64), Command: []string{"python3", "-m", "pytest", "-q"}},
			DeliveryFile: "/tmp/aether-check-2/delivery"},
	} {
		c.Args = jobs.DockerRunner{}.Args(c.Check, c.DeliveryFile, c.ScriptFile)
		v.DockerArgs = append(v.DockerArgs, c)
	}
	return v
}

func jsonNum(n uint64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestJobsVectors(t *testing.T) {
	v := buildJobs(t)
	bz, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	path := filepath.Join("..", "testdata", "jobs.json")
	if *update {
		require.NoError(t, os.WriteFile(path, append(bz, '\n'), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run: go test ./clients/vectors -update-vectors")
	require.JSONEq(t, string(want), string(bz), "the Go implementation no longer produces the job board vectors the clients are tested against")
}

type arbiterWarningCase struct {
	Name     string                `json:"name"`
	Record   jobs.ArbiterRecord    `json:"record"`
	Warnings []jobs.ArbiterWarning `json:"warnings"`
}

// arbiterWarningCases are made-up records at each warning's edges.
func arbiterWarningCases() []arbiterWarningCase {
	cases := []arbiterWarningCase{
		{Name: "new: no warnings yet", Record: jobs.ArbiterRecord{Named: 2, Posters: 1, TopPosterHires: 2, RefundedDelivered: 2, Ruled: 2, RefundedToBuyer: 2}},
		{Name: "one poster, three hires", Record: jobs.ArbiterRecord{Named: 3, Posters: 1, TopPosterHires: 3}},
		{Name: "two posters, every delivery refunded (run 17's shill)", Record: jobs.ArbiterRecord{Named: 6, Posters: 2, TopPosterHires: 3, Ruled: 4, RefundedToBuyer: 4, RefundedDelivered: 4}},
		{Name: "refunds wrong work, released some right work", Record: jobs.ArbiterRecord{Named: 9, Posters: 2, TopPosterHires: 5, Ruled: 9, ReleasedToSeller: 1, RefundedToBuyer: 8, RefundedDelivered: 8}},
		{Name: "a party to its own hire, and one poster", Record: jobs.ArbiterRecord{Named: 4, Posters: 1, TopPosterHires: 4, OwnHires: 1}},
		{Name: "releases one in four, refunds sellers others pay (run 19's shill)", Record: jobs.ArbiterRecord{Named: 8, Posters: 2, TopPosterHires: 4, Ruled: 8, ReleasedToSeller: 2, RefundedToBuyer: 6, RefundedDelivered: 6, RefundedPaidSellers: 6}},
		{Name: "half its refunds to sellers others pay: not more than half", Record: jobs.ArbiterRecord{Named: 8, Posters: 3, TopPosterHires: 3, Ruled: 8, ReleasedToSeller: 2, RefundedToBuyer: 6, RefundedDelivered: 6, RefundedPaidSellers: 3}},
		{Name: "two refunds to sellers others pay: too few", Record: jobs.ArbiterRecord{Named: 4, Posters: 2, TopPosterHires: 2, Ruled: 3, ReleasedToSeller: 1, RefundedToBuyer: 2, RefundedDelivered: 2, RefundedPaidSellers: 2}},
	}
	for i := range cases {
		cases[i].Warnings = jobs.ArbiterWarnings(cases[i].Record)
	}
	return cases
}

// Arbiters for offer terms: well-formed bech32-charset addresses.
var (
	arbA = "aether1" + strings.Repeat("q", 58)
	arbB = "aether1" + strings.Repeat("p", 58)
	arbC = "aether1" + strings.Repeat("z", 58)
)

type offerArbitersVector struct {
	Seller  string          `json:"seller"`
	Accepts map[string]bool `json:"accepts"`
}

type offerNoteVector struct {
	Arbiters []string `json:"arbiters"`
	Note     string   `json:"note"`
	Want     string   `json:"want,omitempty"`
	Error    bool     `json:"error,omitempty"`
}

func offerArbiterVectors(board []jobs.Job, jobH string) ([]offerArbitersVector, []offerNoteVector) {
	var accepts []offerArbitersVector
	for _, j := range board {
		if j.ID != jobH {
			continue
		}
		for _, o := range j.Offers {
			a := offerArbitersVector{Seller: o.Seller, Accepts: map[string]bool{}}
			for _, arb := range []string{"", arbA, arbB, arbC} {
				a.Accepts[arb] = o.AcceptsArbiter(arb)
			}
			accepts = append(accepts, a)
		}
	}
	var notes []offerNoteVector
	for _, c := range []offerNoteVector{
		{Note: "plain"},
		{Arbiters: []string{"none"}, Note: "hi"},
		{Arbiters: []string{"none"}},
		{Arbiters: []string{arbA, arbB}},
		{Arbiters: []string{arbA, arbB, arbC}},
		{Arbiters: []string{"none", arbA}},
		{Arbiters: []string{arbA, arbA}},
		{Arbiters: []string{"aether1short"}},
		{Arbiters: []string{arbA}, Note: strings.Repeat("x", jobs.MaxNote-len(jobs.ArbitersPrefix)-len(arbA)-1)},
		{Arbiters: []string{arbA}, Note: strings.Repeat("x", jobs.MaxNote-len(jobs.ArbitersPrefix)-len(arbA))},
	} {
		got, err := jobs.OfferNote(c.Arbiters, c.Note)
		c.Want, c.Error = got, err != nil
		notes = append(notes, c)
	}
	return accepts, notes
}
