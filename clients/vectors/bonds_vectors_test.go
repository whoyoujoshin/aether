package vectors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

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
	return bondsVectors{
		Comment: "go test ./clients/vectors -update-vectors regenerates this from package jobs",
		Board:   jobs.Address(), TermsPrefix: jobs.BondTermsPrefix,
		MinSeconds: int64(jobs.BondMinDuration.Seconds()), MaxSeconds: int64(jobs.BondMaxDuration.Seconds()),
		Now: now.Unix(), MaxArbiters: jobs.MaxBondArbiters, TermsCases: cases, Escrows: es, Records: recs,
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
