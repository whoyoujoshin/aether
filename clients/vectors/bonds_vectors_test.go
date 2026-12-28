package vectors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// clients/testdata/bonds.json: sellers' bonds (package jobs, docs/JOBS.md
// "Bonds") as the Go implementation reads them, for the TypeScript and
// Python clients: how bond terms parse, which escrows are bonds, each
// seller's open ones (at what they hold now) and the record buyers see. Regenerate with go test ./clients/vectors
// -update-vectors.

type bondEscrowVector struct {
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
	Open      bool   `json:"open"`
	// Held is what the bond holds on chain now (its amount unless
	// arbiters have taken from it).
	Held     string   `json:"held"`
	IsBond   bool     `json:"isBond"`
	Arbiters []string `json:"arbiters,omitempty"`
}

type bondTermsVector struct {
	Terms    string   `json:"terms"`
	OK       bool     `json:"ok"`
	Seller   string   `json:"seller,omitempty"`
	Arbiters []string `json:"arbiters,omitempty"`
}

// hireCheckVector is one arbiter refund the clients check against the
// board before it may take from a seller's bonds: the problem codes, in
// order, none when the board shows the hire. With Arbiter it is
// jobs.CheckArbiterHire for the arbiter the hire names (the seller's
// offer must accept it too); without, jobs.CheckHire.
type hireCheckVector struct {
	Name      string   `json:"name"`
	JobID     string   `json:"jobId"`
	EscrowID  uint64   `json:"escrowId"`
	Seller    string   `json:"seller"`
	HireUaeth string   `json:"hireUaeth"`
	Arbiter   string   `json:"arbiter,omitempty"`
	Codes     []string `json:"codes"`
}

// bondTakeVector is when the chain's bond rule is on: from MainnetHeight
// on aether-1, from block 1 on chain IDs starting RehearsalPrefix, never
// elsewhere (gates.AfterLaunchAt, app.BondTakeHeight).
type bondTakeVector struct {
	MainnetChainID  string            `json:"mainnetChainId"`
	MainnetHeight   int64             `json:"mainnetHeight"`
	RehearsalPrefix string            `json:"rehearsalPrefix"`
	ErrorCode       string            `json:"errorCode"`
	Board           []jobs.Job        `json:"board"`
	Checks          []hireCheckVector `json:"checks"`
}

type bondsVectors struct {
	Comment     string                      `json:"comment"`
	Board       string                      `json:"board"`
	TermsPrefix string                      `json:"termsPrefix"`
	MinSeconds  int64                       `json:"minSeconds"`
	MaxSeconds  int64                       `json:"maxSeconds"`
	Now         int64                       `json:"now"`
	MaxArbiters int                         `json:"maxArbiters"`
	TermsCases  []bondTermsVector           `json:"termsCases"`
	Escrows     []bondEscrowVector          `json:"escrows"`
	Records     map[string]*jobs.BondRecord `json:"records"`
	BondTake    bondTakeVector              `json:"bondTake"`
	// Takes are escrow_bond_taken events as a node lists them (oldest
	// first); TakeRecords is jobs.BondTakeRecordOf for each seller.
	Takes       []wallet.BondTake               `json:"takes"`
	MaxTakes    int                             `json:"maxTakesListed"`
	TakeRecords map[string]*jobs.BondTakeRecord `json:"takeRecords"`
	// SellerBonds is jobs.SellerBondsOf(records[s], takeRecords[s]) for
	// each seller: what a listing says about its payee's bonds
	// (find_services, a paywall's extra.aether.bond). SellerBondsUnknown
	// is what it says when the chain couldn't be read.
	SellerBonds        map[string]jobs.SellerBonds `json:"sellerBonds"`
	SellerBondsUnknown jobs.SellerBonds            `json:"sellerBondsUnknown"`
}

func buildBondTake() bondTakeVector {
	const poster, seller, other = "aether1poster", "aether1seller", "aether1other"
	const arb, arb2 = "aether1arbiter", "aether1arbiter2"
	terms := func(o jobs.Offer, t string) jobs.Offer {
		o.ArbiterTerms = t
		return o
	}
	offer := func(s, price string) jobs.Offer {
		return jobs.Offer{Seller: s, Price: price, TxHash: "O" + s + price, Height: 11}
	}
	hire := func(id uint64, s string) *jobs.Hire {
		return &jobs.Hire{EscrowID: id, Seller: s, Amount: "2000000uaeth", OnExpiry: "release", ExpiresAt: 1_800_100_000, TxHash: "H", Height: 12}
	}
	job := func(id string, h *jobs.Hire, offers ...jobs.Offer) jobs.Job {
		return jobs.Job{ID: id, Poster: poster, SpecHash: "ab", TxHash: "P" + id, Height: 10, State: "hired", Offers: offers, Hire: h, Deliveries: []jobs.Delivery{}}
	}
	board := []jobs.Job{
		job("aaaaaaaaaaaaaaa1", hire(41, seller), offer(seller, "2 AETH"), offer(other, "1 AETH")),
		job("aaaaaaaaaaaaaaa2", hire(42, seller), offer(other, "1 AETH")),                                      // hired someone who never offered
		job("aaaaaaaaaaaaaaa3", hire(43, seller), offer(seller, "5 USDC")),                                     // offered in another unit
		job("aaaaaaaaaaaaaaa4", hire(44, seller), offer(seller, "1500000uaeth")),                               // offered in uaeth
		job("aaaaaaaaaaaaaaa5", nil, offer(seller, "2 AETH")),                                                  // not hired yet
		job("aaaaaaaaaaaaaaa6", hire(46, seller), offer(seller, "0.5 aeth"), offer(seller+"x", "9 AETH")),      // lower case unit
		job("aaaaaaaaaaaaaaa7", hire(47, seller), terms(offer(seller, "2 AETH"), arb), offer(other, "1 AETH")), // the offer names one arbiter
		job("aaaaaaaaaaaaaaa8", hire(48, seller), terms(offer(seller, "2 AETH"), arb+","+arb2)),                // the offer names two
		job("aaaaaaaaaaaaaaa9", hire(49, seller), terms(offer(seller, "2 AETH"), jobs.AboutNone)),              // the offer accepts no arbiter
	}
	cases := []hireCheckVector{
		{Name: "the job's hire, at the offer", JobID: "aaaaaaaaaaaaaaa1", EscrowID: 41, Seller: seller, HireUaeth: "2000000"},
		{Name: "the job's hire, under the offer", JobID: "aaaaaaaaaaaaaaa1", EscrowID: 41, Seller: seller, HireUaeth: "1"},
		{Name: "above the offer", JobID: "aaaaaaaaaaaaaaa1", EscrowID: 41, Seller: seller, HireUaeth: "2000001"},
		{Name: "another escrow with the job's terms", JobID: "aaaaaaaaaaaaaaa1", EscrowID: 99, Seller: seller, HireUaeth: "1000000"},
		{Name: "no such job", JobID: "ffffffffffffffff", EscrowID: 41, Seller: seller, HireUaeth: "1000000"},
		{Name: "the seller never offered", JobID: "aaaaaaaaaaaaaaa2", EscrowID: 42, Seller: seller, HireUaeth: "1000000"},
		{Name: "an offer in USDC", JobID: "aaaaaaaaaaaaaaa3", EscrowID: 43, Seller: seller, HireUaeth: "1000000"},
		{Name: "an offer in uaeth, at it", JobID: "aaaaaaaaaaaaaaa4", EscrowID: 44, Seller: seller, HireUaeth: "1500000"},
		{Name: "an offer in uaeth, above it", JobID: "aaaaaaaaaaaaaaa4", EscrowID: 44, Seller: seller, HireUaeth: "1500001"},
		{Name: "a job not hired yet", JobID: "aaaaaaaaaaaaaaa5", EscrowID: 45, Seller: seller, HireUaeth: "1000000"},
		{Name: "a lower-case unit, above it", JobID: "aaaaaaaaaaaaaaa6", EscrowID: 46, Seller: seller, HireUaeth: "600000"},

		{Name: "an offer accepting any arbiter", JobID: "aaaaaaaaaaaaaaa1", EscrowID: 41, Seller: seller, HireUaeth: "2000000", Arbiter: arb},
		{Name: "an offer accepting any arbiter, above it", JobID: "aaaaaaaaaaaaaaa1", EscrowID: 41, Seller: seller, HireUaeth: "2000001", Arbiter: arb},
		{Name: "the arbiter the offer names", JobID: "aaaaaaaaaaaaaaa7", EscrowID: 47, Seller: seller, HireUaeth: "2000000", Arbiter: arb},
		{Name: "an arbiter the offer doesn't name", JobID: "aaaaaaaaaaaaaaa7", EscrowID: 47, Seller: seller, HireUaeth: "2000000", Arbiter: arb2},
		{Name: "the named arbiter in upper case", JobID: "aaaaaaaaaaaaaaa7", EscrowID: 47, Seller: seller, HireUaeth: "2000000", Arbiter: strings.ToUpper(arb)},
		{Name: "the named arbiter with a space after it", JobID: "aaaaaaaaaaaaaaa7", EscrowID: 47, Seller: seller, HireUaeth: "2000000", Arbiter: arb + " "},
		{Name: "an arbiter the offer doesn't name, not the hire", JobID: "aaaaaaaaaaaaaaa7", EscrowID: 99, Seller: seller, HireUaeth: "2000000", Arbiter: arb2},
		{Name: "the first of two arbiters the offer names", JobID: "aaaaaaaaaaaaaaa8", EscrowID: 48, Seller: seller, HireUaeth: "1000000", Arbiter: arb},
		{Name: "the second of two arbiters the offer names", JobID: "aaaaaaaaaaaaaaa8", EscrowID: 48, Seller: seller, HireUaeth: "1000000", Arbiter: arb2},
		{Name: "a third arbiter", JobID: "aaaaaaaaaaaaaaa8", EscrowID: 48, Seller: seller, HireUaeth: "1000000", Arbiter: "aether1arbiter3"},
		{Name: "an offer accepting no arbiter", JobID: "aaaaaaaaaaaaaaa9", EscrowID: 49, Seller: seller, HireUaeth: "1000000", Arbiter: arb},
		{Name: "an arbiter named none", JobID: "aaaaaaaaaaaaaaa9", EscrowID: 49, Seller: seller, HireUaeth: "1000000", Arbiter: jobs.AboutNone},
		{Name: "another seller's offer names the arbiter", JobID: "aaaaaaaaaaaaaaa7", EscrowID: 47, Seller: other, HireUaeth: "1000000", Arbiter: arb2},
	}
	for i := range cases {
		c := &cases[i]
		hireUaeth, _ := math.NewIntFromString(c.HireUaeth)
		c.Codes = []string{}
		problems := jobs.CheckHire(board, c.JobID, c.EscrowID, c.Seller, hireUaeth)
		if c.Arbiter != "" {
			problems = jobs.CheckArbiterHire(board, c.JobID, c.EscrowID, c.Seller, hireUaeth, c.Arbiter)
		}
		for _, p := range problems {
			c.Codes = append(c.Codes, p.Code)
		}
	}
	return bondTakeVector{MainnetChainID: gates.MainnetChainID, MainnetHeight: app.BondTakeHeight, RehearsalPrefix: gates.RehearsalPrefix,
		ErrorCode: jobs.BondTakeUnchecked, Board: board, Checks: cases}
}

func buildBonds(t *testing.T) bondsVectors {
	now := time.Unix(1_800_000_000, 0)
	day := int64(24 * 3600)
	a, b := "aether1sellera", "aether1sellerb"
	bond := func(id uint64, payer, amount string, days int64, open bool) bondEscrowVector {
		return bondEscrowVector{ID: id, Payer: payer, Payee: jobs.Address(), Amount: amount, ExpiresAt: now.Unix() + days*day,
			OnExpiry: "ON_EXPIRY_REFUND", Terms: jobs.BondTerms(payer), TxHash: "B" + string(rune('A'+id)), Height: int64(100 + id), Open: open, Held: amount}
	}
	es := []bondEscrowVector{
		bond(1, a, "5000000uaeth", 30, true),
		bond(2, a, "20000000uaeth", 10, true),
		bond(3, a, "7000000uaeth", 60, false), // released early or refunded
		bond(4, a, "1000000uaeth", -1, true),  // past its deadline
		bond(5, b, "1500000uaeth", 400, true),
		bond(6, b, "2500000uaeth,10ibc/ABC", 20, true), // only the AETH counts
		bond(7, b, "8000000uaeth", 90, true),           // names arbiters, partly taken
		bond(8, a, "3000000uaeth", 50, true),           // names one arbiter, taken to nothing
	}
	es[6].Terms, es[6].Held = jobs.BondTerms(b, "aether1arbx", "aether1arby"), "5500000uaeth"
	es[7].Terms, es[7].Held = jobs.BondTerms(a, "aether1arbx"), ""
	odd := []func(*bondEscrowVector){
		func(e *bondEscrowVector) { e.Payee = "aether1someone" },
		func(e *bondEscrowVector) { e.Arbiter = "aether1arbiter" },
		func(e *bondEscrowVector) { e.OnExpiry = "ON_EXPIRY_RELEASE" },
		func(e *bondEscrowVector) { e.Terms = jobs.BondTerms(b) },
		func(e *bondEscrowVector) { e.Amount = "9ibc/ABC" },
		func(e *bondEscrowVector) { e.Terms = "bond:" },
		func(e *bondEscrowVector) { e.Terms = jobs.BondTerms(a, a) },                                  // names itself
		func(e *bondEscrowVector) { e.Terms = jobs.BondTerms(a, "aether1x", "aether1y", "aether1z") }, // too many
	}
	for i, f := range odd {
		e := bond(uint64(10+i), a, "9000000uaeth", 30, true)
		f(&e)
		es = append(es, e)
	}
	created := make([]wallet.EscrowCreated, len(es))
	open := map[uint64]bool{}
	held := map[uint64]sdk.Coins{}
	for i := range es {
		e := es[i]
		created[i] = wallet.EscrowCreated{ID: e.ID, Payer: e.Payer, Payee: e.Payee, Arbiter: e.Arbiter, Amount: e.Amount,
			ExpiresAt: e.ExpiresAt, OnExpiry: e.OnExpiry, Terms: e.Terms, TxHash: e.TxHash, Height: e.Height}
		es[i].IsBond = jobs.IsBond(created[i])
		if es[i].IsBond {
			es[i].Arbiters = jobs.BondArbiters(created[i])
		}
		if e.Held == "" {
			es[i].Open = false // taken to nothing: closed on chain
		}
		open[e.ID] = es[i].Open
		coins, err := sdk.ParseCoinsNormalized(e.Held)
		require.NoError(t, err)
		held[e.ID] = coins
	}
	var cases []bondTermsVector
	for _, terms := range []string{
		"bond:aether1s", "bond:aether1s:aether1a", "bond:aether1s:aether1a,aether1b", "bond:aether1s:aether1a,aether1b,aether1c",
		"bond:aether1s:", "bond:aether1s:aether1a,aether1a", "bond:aether1s:aether1s", "bond:aether1s:aether1a,", "bond:", "bond::aether1a", "job:x",
	} {
		seller, arbiters, ok := escrow.ParseBondTerms(terms)
		cases = append(cases, bondTermsVector{Terms: terms, OK: ok, Seller: seller, Arbiters: arbiters})
	}
	recs := map[string]*jobs.BondRecord{}
	for _, s := range []string{a, b, "aether1nobody"} {
		bonds, err := jobs.BondsOf(created, s, now, func(id uint64) (sdk.Coins, bool, error) { return held[id], open[id], nil })
		require.NoError(t, err)
		recs[s] = jobs.BondRecordOf(bonds)
	}
	takes := []wallet.BondTake{
		{BondID: 7, HireID: 40, Seller: b, Buyer: "aether1buyerp", Arbiter: "aether1arbx", Amount: "2500000uaeth", TxHash: "T1", Height: 300},
		{BondID: 8, HireID: 41, Seller: a, Buyer: "aether1buyerq", Arbiter: "aether1arbx", Amount: "2000000uaeth", TxHash: "T2", Height: 310},
		{BondID: 9, HireID: 41, Seller: a, Buyer: "aether1buyerq", Arbiter: "aether1arbx", Amount: "1000000uaeth", TxHash: "T2", Height: 310}, // one refund, two bonds
		{BondID: 8, HireID: 44, Seller: a, Buyer: "aether1buyerr", Arbiter: "aether1arby", Amount: "1000000uaeth", TxHash: "T3", Height: 320},
	}
	c := "aether1sellerc" // more takes than a record lists
	for i := 0; i < jobs.MaxBondTakesListed+3; i++ {
		takes = append(takes, wallet.BondTake{BondID: 50, HireID: uint64(60 + i), Seller: c, Buyer: "aether1buyer" + string(rune('a'+i%3)),
			Arbiter: "aether1arbz", Amount: "100000uaeth", TxHash: "C" + string(rune('A'+i)), Height: int64(400 + i)})
	}
	takeRecs := map[string]*jobs.BondTakeRecord{}
	for _, s := range []string{a, b, c, "aether1nobody"} {
		takeRecs[s] = jobs.BondTakeRecordOf(takes, s)
	}
	summed := map[string]jobs.SellerBonds{}
	for _, s := range []string{a, b, c, "aether1nobody"} {
		summed[s] = jobs.SellerBondsOf(recs[s], takeRecs[s])
	}
	return bondsVectors{
		SellerBonds: summed, SellerBondsUnknown: jobs.SellerBondsUnknown(),
		Takes: takes, MaxTakes: jobs.MaxBondTakesListed, TakeRecords: takeRecs,
		Comment: "go test ./clients/vectors -update-vectors regenerates this from package jobs",
		Board:   jobs.Address(), TermsPrefix: jobs.BondTermsPrefix,
		MinSeconds: int64(jobs.BondMinDuration.Seconds()), MaxSeconds: int64(jobs.BondMaxDuration.Seconds()),
		Now: now.Unix(), MaxArbiters: jobs.MaxBondArbiters, TermsCases: cases, Escrows: es, Records: recs,
		BondTake: buildBondTake(),
	}
}

func TestBondsVectors(t *testing.T) {
	v := buildBonds(t)
	bz, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	path := filepath.Join("..", "testdata", "bonds.json")
	if *update {
		require.NoError(t, os.WriteFile(path, append(bz, '\n'), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run: go test ./clients/vectors -update-vectors")
	require.JSONEq(t, string(want), string(bz), "the Go implementation no longer produces the bond vectors the clients are tested against")
}
