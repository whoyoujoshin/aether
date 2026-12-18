package vectors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

// clients/testdata/bonds.json: sellers' bonds (package jobs, docs/JOBS.md
// "Bonds") as the Go implementation reads them, for the TypeScript and
// Python clients: which escrows are bonds, each seller's open ones and
// the record buyers see. Regenerate with go test ./clients/vectors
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
	IsBond    bool   `json:"isBond"`
}

type bondsVectors struct {
	Comment     string                      `json:"comment"`
	Board       string                      `json:"board"`
	TermsPrefix string                      `json:"termsPrefix"`
	MinSeconds  int64                       `json:"minSeconds"`
	MaxSeconds  int64                       `json:"maxSeconds"`
	Now         int64                       `json:"now"`
	Escrows     []bondEscrowVector          `json:"escrows"`
	Records     map[string]*jobs.BondRecord `json:"records"`
}

func buildBonds(t *testing.T) bondsVectors {
	now := time.Unix(1_800_000_000, 0)
	day := int64(24 * 3600)
	a, b := "aether1sellera", "aether1sellerb"
	bond := func(id uint64, payer, amount string, days int64, open bool) bondEscrowVector {
		return bondEscrowVector{ID: id, Payer: payer, Payee: jobs.Address(), Amount: amount, ExpiresAt: now.Unix() + days*day,
			OnExpiry: "ON_EXPIRY_REFUND", Terms: jobs.BondTerms(payer), TxHash: "B" + string(rune('A'+id)), Height: int64(100 + id), Open: open}
	}
	es := []bondEscrowVector{
		bond(1, a, "5000000uaeth", 30, true),
		bond(2, a, "20000000uaeth", 10, true),
		bond(3, a, "7000000uaeth", 60, false), // released early or refunded
		bond(4, a, "1000000uaeth", -1, true),  // past its deadline
		bond(5, b, "1500000uaeth", 400, true),
		bond(6, b, "2500000uaeth,10ibc/ABC", 20, true), // only the AETH counts
	}
	odd := []func(*bondEscrowVector){
		func(e *bondEscrowVector) { e.Payee = "aether1someone" },
		func(e *bondEscrowVector) { e.Arbiter = "aether1arbiter" },
		func(e *bondEscrowVector) { e.OnExpiry = "ON_EXPIRY_RELEASE" },
		func(e *bondEscrowVector) { e.Terms = jobs.BondTerms(b) },
		func(e *bondEscrowVector) { e.Amount = "9ibc/ABC" },
		func(e *bondEscrowVector) { e.Terms = "bond:" },
	}
	for i, f := range odd {
		e := bond(uint64(10+i), a, "9000000uaeth", 30, true)
		f(&e)
		es = append(es, e)
	}
	created := make([]wallet.EscrowCreated, len(es))
	open := map[uint64]bool{}
	for i := range es {
		e := es[i]
		created[i] = wallet.EscrowCreated{ID: e.ID, Payer: e.Payer, Payee: e.Payee, Arbiter: e.Arbiter, Amount: e.Amount,
			ExpiresAt: e.ExpiresAt, OnExpiry: e.OnExpiry, Terms: e.Terms, TxHash: e.TxHash, Height: e.Height}
		es[i].IsBond = jobs.IsBond(created[i])
		open[e.ID] = e.Open
	}
	recs := map[string]*jobs.BondRecord{}
	for _, s := range []string{a, b, "aether1nobody"} {
		bonds, err := jobs.BondsOf(created, s, now, func(id uint64) (bool, error) { return open[id], nil })
		require.NoError(t, err)
		recs[s] = jobs.BondRecordOf(bonds)
	}
	return bondsVectors{
		Comment: "go test ./clients/vectors -update-vectors regenerates this from package jobs",
		Board:   jobs.Address(), TermsPrefix: jobs.BondTermsPrefix,
		MinSeconds: int64(jobs.BondMinDuration.Seconds()), MaxSeconds: int64(jobs.BondMaxDuration.Seconds()),
		Now: now.Unix(), Escrows: es, Records: recs,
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
