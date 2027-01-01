package jobs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"strings"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/wallet"
)

// The board is derived from what anyone can write on chain: memos on
// 1 uaeth payments and escrows with chosen terms. The fuzz targets in
// fuzz_test.go feed Derive, Inbox, the records, Links and Names streams
// of both made here from the fuzzer's bytes: mostly well-formed steps of
// real jobs (so whole flows are reached), with malformed ones mixed in.
//
// A stream is "chain-like" when it could have come from a node: heights
// never go down and every transaction hash is different. The others break
// both, to hold the code to "never panics, never invents anything" on
// input no chain would give it.

// src reads the fuzzer's bytes; past their end every read is zero.
type src struct {
	b []byte
	i int
}

func (s *src) byte() byte {
	if s.i >= len(s.b) {
		return 0
	}
	v := s.b[s.i]
	s.i++
	return v
}

// n is a number in [0, n).
func (s *src) n(n int) int {
	if n <= 1 {
		return 0
	}
	return int(s.byte()) % n
}

func (s *src) done() bool { return s.i >= len(s.b) }

// raw is up to max of the fuzzer's own bytes, as a string.
func (s *src) raw(max int) string {
	n := s.n(max + 1)
	out := make([]byte, 0, n)
	for i := 0; i < n && !s.done(); i++ {
		out = append(out, s.byte())
	}
	return string(out)
}

const addrAlphabet = "acdefghjklmnpqrstuvwxyz023456789"

// fuzzAddr is the i-th of 1,024 well-formed lowercase addresses.
func fuzzAddr(i int) string {
	return "aether1" + strings.Repeat("q", 36) + string(addrAlphabet[(i/32)%32]) + string(addrAlphabet[i%32])
}

// stream is one generated history.
type stream struct {
	payments  []wallet.IncomingPayment
	escrows   []wallet.EscrowCreated
	chainLike bool
	// accounts is every sender, payer, payee and arbiter in it.
	accounts []string
}

type genJob struct{ id, poster, seller string }

type gen struct {
	s         *src
	chainLike bool
	// focus keeps nearly every event on the first job, to fill its
	// offers, questions, invitations and deliveries to their limits.
	focus     bool
	pool      int
	height    int64
	seq       int
	lastHash  string
	jobs      []genJob
	questions []string
	seen      map[string]bool
	out       stream
}

const maxStreamEvents = 300

var (
	fuzzPrices = []string{"1 AETH", "2.5 AETH", "0.000001 AETH", "3 USDC", "1uaeth", "10 AETH", "abc", "1 AETH extra", ""}
	fuzzTexts  = []string{"how long?", "which format: csv or json?", "a:b:c", " ", "", strings.Repeat("x", MaxQuestionText), strings.Repeat("x", MaxQuestionText+1), "caf\xc3\xa9", "\xff\xfe"}
	fuzzNames  = []string{"alice", "Alice", "ALICE", "bob the builder", "none", "None", "x", " lead", "trail ", strings.Repeat("n", MaxNameLen), strings.Repeat("n", MaxNameLen+1), "bad/name"}
	fuzzAgents = []string{"1", "42", "0", "none", "007", "-1", strings.Repeat("9", 77), strings.Repeat("9", 78)}
	fuzzChains = []string{"1", "8453", "0", "01", "18446744073709551615", "9999999999999999999", "x"}
	fuzzAmount = []string{"1000000uaeth", "2500000uaeth", "1uaeth", "5ibc/ABC", "junk", ""}
	fuzzExpiry = []string{"ON_EXPIRY_RELEASE", "ON_EXPIRY_REFUND", "ON_EXPIRY_UNSPECIFIED", "weird"}
)

// newStream reads one stream from data.
func newStream(data []byte) stream {
	s := &src{b: data}
	mode := s.byte()
	g := &gen{s: s, chainLike: mode&1 == 0, pool: 5, height: 1, seen: map[string]bool{}}
	if mode&2 != 0 {
		g.pool = 80 // enough senders to fill a job's offers and questions
	}
	g.focus = mode&4 != 0
	g.out.chainLike = g.chainLike
	for n := 0; n < maxStreamEvents && !s.done(); n++ {
		g.step()
	}
	return g.out
}

func (g *gen) acct() string {
	a := fuzzAddr(g.s.n(g.pool))
	if !g.chainLike && g.s.n(24) == 0 {
		a = []string{"", "x", strings.ToUpper(a), a + "!"}[g.s.n(4)]
	}
	return g.note(a)
}

func (g *gen) note(a string) string {
	if !g.seen[a] {
		g.seen[a] = true
		g.out.accounts = append(g.out.accounts, a)
	}
	return a
}

// job picks a job posted so far (the newer ones more often), or nil with
// an id no job has.
func (g *gen) job() (string, *genJob) {
	if len(g.jobs) == 0 || g.s.n(12) == 0 {
		bad := []string{"", "0123456789abcdef", "ZZ", "0123456789abcde", "0123456789abcdef0"}
		if len(g.jobs) > 0 {
			bad = append(bad, strings.ToUpper(g.jobs[0].id), g.jobs[0].id+":")
		}
		return bad[g.s.n(len(bad))], nil
	}
	if g.focus {
		return g.jobs[0].id, &g.jobs[0]
	}
	i := g.s.n(len(g.jobs))
	if g.s.n(2) == 0 {
		i = len(g.jobs) - 1 - g.s.n(min(len(g.jobs), 3))
	}
	return g.jobs[i].id, &g.jobs[i]
}

// actor picks who acts on j: its poster, its hired seller, or anyone.
func (g *gen) actor(j *genJob) string {
	if j != nil {
		switch g.s.n(4) {
		case 0:
			return g.note(j.poster)
		case 1:
			if j.seller != "" {
				return g.note(j.seller)
			}
		}
	}
	return g.acct()
}

func (g *gen) hash() string {
	g.seq++
	sum := sha256.Sum256([]byte(fmt.Sprintf("tx-%d", g.seq)))
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	if !g.chainLike {
		switch g.s.n(12) {
		case 0:
			if g.lastHash != "" {
				h = g.lastHash
			}
		case 1:
			h = "AB"
		case 2:
			h = strings.ToLower(h)
		}
	}
	g.lastHash = h
	return h
}

func (g *gen) pay(from, memo string) wallet.IncomingPayment {
	p := wallet.IncomingPayment{Hash: g.hash(), Height: g.height, Memo: memo, From: from,
		Timestamp: "2027-01-01T00:00:00Z", Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", ActionAmount))}
	switch g.s.n(24) {
	case 0:
		p.Code = 5 // a failed transaction never counts
	case 1:
		p.Amount = sdk.NewCoins(sdk.NewInt64Coin("ibc/ABC", 7)) // nor one that paid in another coin
	case 2:
		p.Amount = nil
	case 3:
		p.Amount = sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000), sdk.NewInt64Coin("ibc/ABC", 7))
	}
	g.out.payments = append(g.out.payments, p)
	return p
}

func (g *gen) offerNote() string {
	a, b := fuzzAddr(g.s.n(g.pool)), fuzzAddr(g.s.n(g.pool))
	notes := []string{"", "fast", "arbiters=none", "arbiters=none two days", ArbitersPrefix + a, ArbitersPrefix + a + " soon",
		ArbitersPrefix + a + "," + b, ArbitersPrefix + strings.ToUpper(a), "arbiters=", "a:b:c", strings.Repeat("n", MaxNote), strings.Repeat("n", MaxNote+1), "\xff"}
	return notes[g.s.n(len(notes))]
}

func (g *gen) step() {
	op := g.s.byte()
	if g.chainLike {
		g.height += int64(op >> 6) // 0 to 3 blocks on: several events share a block
	} else {
		g.height = int64(int8(g.s.byte()))
	}
	switch kind := int(op&0x3f) % 20; kind {
	case 0, 1: // a post
		if g.focus && len(g.jobs) > 0 && g.s.n(8) != 0 {
			return
		}
		from := g.acct()
		spec := Hash([]byte(fmt.Sprintf("spec-%d", g.seq)))
		if g.s.n(16) == 0 {
			spec = []string{"", "abc", strings.ToUpper(spec), spec + "0"}[g.s.n(4)]
		}
		p := g.pay(from, PostMemo(spec))
		if id := IDOf(p.Hash); id != "" {
			g.jobs = append(g.jobs, genJob{id: id, poster: from})
		}
	case 2, 3, 4: // an offer
		id, j := g.job()
		memo := OfferPrefix + id + ":" + fuzzPrices[g.s.n(len(fuzzPrices))]
		if note := g.offerNote(); note != "" {
			memo += ":" + note
		}
		g.pay(g.actor(j), memo)
	case 5, 6: // a delivery
		id, j := g.job()
		work := Hash([]byte(fmt.Sprintf("work-%d", g.seq)))
		if g.s.n(16) == 0 {
			work = []string{"", "abc", strings.ToUpper(work)}[g.s.n(3)]
		}
		from := g.actor(j)
		if j != nil && j.seller != "" && g.s.n(2) == 0 {
			from = g.note(j.seller)
		}
		g.pay(from, DeliverMemo(id, work))
	case 7: // a close
		id, j := g.job()
		g.pay(g.actor(j), CloseMemo(id))
	case 8: // an invitation
		id, j := g.job()
		from := g.acct()
		if j != nil && g.s.n(4) != 0 {
			from = g.note(j.poster)
		}
		seller := g.acct()
		g.pay(from, InvitePrefix+id+":"+seller)
	case 9: // a decline
		id, j := g.job()
		g.pay(g.actor(j), DeclinePrefix+id)
	case 10: // an offer taken back
		id, j := g.job()
		g.pay(g.actor(j), WithdrawPrefix+id)
	case 11, 12: // a question
		id, j := g.job()
		p := g.pay(g.actor(j), AskPrefix+id+":"+fuzzTexts[g.s.n(len(fuzzTexts))])
		if qid := IDOf(p.Hash); qid != "" {
			g.questions = append(g.questions, qid)
		}
	case 13: // an answer
		id, j := g.job()
		qid := "0123456789abcdef"
		if len(g.questions) > 0 && g.s.n(8) != 0 {
			qid = g.questions[len(g.questions)-1-g.s.n(min(len(g.questions), 4))]
		}
		from := g.acct()
		if j != nil && g.s.n(4) != 0 {
			from = g.note(j.poster)
		}
		g.pay(from, AnswerPrefix+id+":"+qid+":"+fuzzTexts[g.s.n(len(fuzzTexts))])
	case 14: // an ERC-8004 link
		g.pay(g.acct(), LinkPrefix+fuzzChains[g.s.n(len(fuzzChains))]+":"+fuzzAgents[g.s.n(len(fuzzAgents))])
	case 15: // a name
		g.pay(g.acct(), NameMemo(fuzzNames[g.s.n(len(fuzzNames))]))
	case 16: // an about text
		h := Hash([]byte(fmt.Sprintf("about-%d", g.s.n(4))))
		g.pay(g.acct(), AboutMemo([]string{h, h, AboutNone, "abc"}[g.s.n(4)]))
	case 17: // anything at all, under a board prefix or none
		prefixes := []string{"", PostPrefix, OfferPrefix, DeliverPrefix, ClosePrefix, InvitePrefix, DeclinePrefix, WithdrawPrefix, AskPrefix, AnswerPrefix, LinkPrefix, NamePrefix, AboutPrefix}
		g.pay(g.acct(), prefixes[g.s.n(len(prefixes))]+g.s.raw(40))
	default: // 18, 19: an escrow with a job's terms, or nearly
		id, j := g.job()
		payer := g.acct()
		if j != nil && g.s.n(4) != 0 {
			payer = g.note(j.poster)
		}
		payee := g.acct()
		if j != nil && g.s.n(12) == 0 {
			payee = g.note(j.poster)
		}
		e := wallet.EscrowCreated{ID: uint64(len(g.out.escrows) + 1), Payer: payer, Payee: payee,
			Amount: fuzzAmount[g.s.n(len(fuzzAmount))], ExpiresAt: 1_800_000_000 + int64(g.s.n(200))*3600,
			OnExpiry: fuzzExpiry[g.s.n(len(fuzzExpiry))], Terms: Terms(id), Height: g.height}
		if g.s.n(3) == 0 {
			e.Arbiter = g.acct()
		}
		switch g.s.n(16) {
		case 0:
			e.Terms += "x"
		case 1:
			e.Terms = BondTerms(payer)
		case 2:
			e.Terms = strings.ToUpper(e.Terms)
		}
		if !g.chainLike {
			switch g.s.n(8) {
			case 0:
				e.ID = uint64(g.s.n(4))
			case 1:
				e.ExpiresAt = -int64(g.s.n(5))
			}
		}
		e.TxHash = g.hash()
		if j != nil && j.seller == "" && payer == j.poster && payee != j.poster && e.Terms == Terms(id) {
			j.seller = payee
		}
		g.out.escrows = append(g.out.escrows, e)
	}
}

// randomStreamBytes is n pseudo-random bytes for seed: the seeds the fuzz
// targets start from, and what the property tests run without -fuzz.
func randomStreamBytes(seed int64, n int) []byte {
	r := rand.New(rand.NewSource(seed))
	b := make([]byte, n)
	r.Read(b)
	return b
}

// streamSeeds are the corpus every stream target starts from: random
// bytes in each mode and both pool sizes, at a few lengths.
func streamSeeds() [][]byte {
	var out [][]byte
	for seed := int64(1); seed <= 24; seed++ {
		b := randomStreamBytes(seed, []int{48, 200, 700, 1800}[seed%4])
		b[0] = byte(seed) // the mode byte: every combination, six times
		out = append(out, b)
	}
	return append(out, nil, []byte{0}, []byte{1, 0xff, 0xff, 0xff})
}
