package vectors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/agentprofile"
	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

// clients/testdata/agentprofile.json: agent profiles (package
// agentprofile, docs/AGENT-PROFILE.md) as Go reads them, for the
// TypeScript and Python clients: which names may be claimed, the names
// and first board memos read from payments, and each profile's facts,
// summary and label. Regenerate with go test ./clients/vectors
// -update-vectors.

type nameMemoVector struct {
	Name  string `json:"name"`
	Valid bool   `json:"valid"`
	Memo  string `json:"memo,omitempty"`
}

type profileVector struct {
	Name    string               `json:"name"`
	Profile agentprofile.Profile `json:"profile"` // facts included: what FactsOf gives
	Summary string               `json:"summary"`
	Label   string               `json:"label"`
}

type agentProfileVectors struct {
	Comment   string                   `json:"comment"`
	NameMemos []nameMemoVector         `json:"nameMemos"`
	Parsed    map[string]*string       `json:"parsed"` // memo -> name ("none" a removal), null if not a name memo
	Payments  []jobPaymentVector       `json:"payments"`
	Names     map[string]jobs.Name     `json:"names"`
	Presences map[string]jobs.Presence `json:"presences"`
	Claimants map[string][]string      `json:"claimants"` // name -> accounts, earliest first
	Profiles  []profileVector          `json:"profiles"`
	// Find: agentprofile.Find over jobs.json's board and states, with
	// these name memos, by query.
	Find findVectors `json:"find"`
}

type findVectors struct {
	Comment  string                          `json:"comment"`
	Payments []jobPaymentVector              `json:"payments"`
	Queries  map[string][]agentprofile.Entry `json:"queries"`
}

func buildAgentProfile(t *testing.T) agentProfileVectors {
	v := agentProfileVectors{Comment: "agent profiles: package agentprofile and jobs/names.go, docs/AGENT-PROFILE.md",
		Parsed: map[string]*string{}, Claimants: map[string][]string{}}
	for _, n := range []string{"Ada", "a", "Lumi Trades", "x.y_z-1", "A23456789012345678901234567890123456789", "", " ada", "ada ", "-ada", "none", "NONE", "a\nb", "ada<b>", "A234567890123456789012345678901234567890", "ädä", "a  b"} {
		vec := nameMemoVector{Name: n, Valid: jobs.ValidName(n)}
		if vec.Valid {
			vec.Memo = jobs.NameMemo(n)
		}
		v.NameMemos = append(v.NameMemos, vec)
	}
	for _, m := range []string{"agent:v1:Ada", "agent:v1:none", "agent:v1: bad", "agent:v2:Ada", "Agent:v1:Ada", "agent:v1:", "agent:v1:Ada Lovelace"} {
		if name, ok := jobs.ParseName(m); ok {
			n := name
			v.Parsed[m] = &n
		} else {
			v.Parsed[m] = nil
		}
	}
	const a, b, c, e = "aether1profilea", "aether1profileb", "aether1profilec", "aether1profilee"
	pays := []wallet.IncomingPayment{
		{Hash: "N1", Height: 10, From: a, Memo: jobs.NameMemo("Ada")},
		{Hash: "O1", Height: 8, From: a, Memo: jobs.OfferPrefix + "0123456789abcdef:1 AETH"},
		{Hash: "N2", Height: 12, From: b, Memo: jobs.NameMemo("Bob")},
		{Hash: "N3", Height: 14, From: b, Memo: jobs.NameMemo("Bobby")},
		{Hash: "N4", Height: 15, From: c, Memo: jobs.NameMemo("ada")},
		{Hash: "N5", Height: 16, From: e, Memo: jobs.NameMemo("Eve")},
		{Hash: "N6", Height: 17, From: e, Memo: jobs.NameMemo(jobs.NameNone)},
		{Hash: "N7", Height: 18, From: "aether1profilef", Memo: "agent:v1: bad"},
		{Hash: "N8", Height: 19, From: "aether1profileg", Memo: jobs.NameMemo("Gee"), Code: 5},
		{Hash: "N9", Height: 20, From: "aether1profileh", Memo: jobs.NameMemo("Hal"), Amount: sdk.NewCoins()},
		{Hash: "L1", Height: 21, From: c, Memo: jobs.LinkMemo(8453, "7")},
		{Hash: "X1", Height: 22, From: c, Memo: "hello"},
	}
	for i := range pays {
		if pays[i].Hash != "N9" {
			pays[i].Amount = sdk.NewCoins(sdk.NewCoin("uaeth", math.NewInt(jobs.ActionAmount)))
		}
		v.Payments = append(v.Payments, jobPaymentVector{Hash: pays[i].Hash, Height: pays[i].Height, Code: pays[i].Code, From: pays[i].From,
			AmountUaeth: pays[i].Amount.AmountOf("uaeth").String(), Memo: pays[i].Memo})
	}
	v.Names = jobs.Names(pays)
	v.Presences = jobs.Presences(pays)
	for _, name := range []string{"ADA", "Bobby", "nobody"} {
		list := []string{}
		for _, n := range jobs.ClaimantsOf(v.Names, name) {
			list = append(list, n.Account)
		}
		v.Claimants[name] = list
	}

	jv := buildJobs(t)
	findPays := []wallet.IncomingPayment{
		{Hash: "F1", Height: 30, From: "aether1seller1", Memo: jobs.NameMemo("Sol Translate")},
		{Hash: "F2", Height: 31, From: "aether1seller2", Memo: jobs.NameMemo("sol")},
		{Hash: "F3", Height: 32, From: "aether1seller3", Memo: jobs.NameMemo("Solace")},
		{Hash: "F4", Height: 33, From: "aether1poster1", Memo: jobs.NameMemo("Pat")},
		{Hash: "F5", Height: 34, From: "aether1arbiter", Memo: jobs.NameMemo("Judge")},
		{Hash: "F6", Height: 35, From: "aether1seller1", Memo: jobs.OfferPrefix + "0123456789abcdef:1 AETH"},
	}
	v.Find = findVectors{Comment: "agentprofile.Find with jobs.json's board and states (escrows not listed there are unknown), no bonds or bond takes",
		Queries: map[string][]agentprofile.Entry{}}
	for i := range findPays {
		findPays[i].Amount = sdk.NewCoins(sdk.NewCoin("uaeth", math.NewInt(jobs.ActionAmount)))
		v.Find.Payments = append(v.Find.Payments, jobPaymentVector{Hash: findPays[i].Hash, Height: findPays[i].Height, From: findPays[i].From,
			AmountUaeth: "1", Memo: findPays[i].Memo})
	}
	findSrc := agentprofile.Sources{Board: jv.Board, Names: jobs.Names(findPays), Presence: jobs.Presences(findPays),
		State: func(h jobs.Hire) (jobs.EscrowState, error) {
			s, ok := jv.States[strings.TrimSpace(jsonNum(h.EscrowID))]
			if !ok {
				return jobs.EscrowState{Status: jobs.EscrowUnknown}, nil
			}
			return jobs.EscrowState{Status: s.Status, By: s.By}, nil
		}}
	for _, q := range []string{"", "sol", "SOL", "translate", "judge", "nobody"} {
		list := agentprofile.Find(findSrc, q, 0)
		if list == nil {
			list = []agentprofile.Entry{}
		}
		v.Find.Queries[q] = list
	}

	add := func(name string, p agentprofile.Profile) {
		p.Facts = agentprofile.FactsOf(p)
		if p.Facts == nil {
			p.Facts = []agentprofile.Fact{}
		}
		p.Note = agentprofile.Note
		v.Profiles = append(v.Profiles, profileVector{Name: name, Profile: p, Summary: p.Summary(), Label: p.Label()})
	}
	nameA, nameC := v.Names[a], v.Names[c]
	presA := v.Presences[a]
	add("empty", agentprofile.Profile{Account: "aether1nobodyhereatallxyz"})
	add("seller", agentprofile.Profile{Account: c, Name: &nameC, OnRecordSince: &presA,
		Seller:     &jobs.SellerRecord{Hires: 5, Delivered: 4, ReleasedByBuyer: 2, ReleasedByArbiter: 1, PaidByDeadline: 1, PaidUndelivered: 0, Refunded: 1},
		Bonds:      &jobs.BondRecord{Bonded: "25 AETH", Uaeth: "25000000"},
		BondsTaken: &jobs.BondTakeRecord{Times: 1, Hires: 1, Buyers: 1, Taken: "2 AETH", Uaeth: "2000000"},
		Agents:     []erc8004.AgentInfo{{ChainID: 8453, AgentID: "7", Linked: true}, {ChainID: 1, AgentID: "9", Problem: "only links on Base are checked"}},
		Services:   []agentprofile.Service{{Name: "hello", URL: "https://x/svc/hello", Price: "0.000001 AETH", Payments: 3, Payers: 2}, {Name: "verify", URL: "https://x/svc/verify", Price: "0.0005 AETH", Payments: 1, Payers: 1}},
		Miner:      &agentprofile.Miner{RegisteredConsensusKey: true, Eligible: true, WorkThisEpoch: 3, OnTrack: true}})
	add("buyer", agentprofile.Profile{Account: a, Name: &nameA,
		Buyer: &jobs.BuyerRecord{Posted: 3, Hires: 2, Released: 1, LeftToDeadline: 1},
		Miner: &agentprofile.Miner{RegisteredConsensusKey: true}})
	add("arbiter", agentprofile.Profile{Account: b,
		Arbiter: &jobs.ArbiterRecord{Named: 4, Posters: 1, TopPosterHires: 4, Ruled: 2, OwnHires: 1},
		Miner:   &agentprofile.Miner{WorkThisEpoch: 1}})
	add("paid buyer only", agentprofile.Profile{Account: e, Buyer: &jobs.BuyerRecord{Posted: 1, Hires: 1, Released: 1}})
	add("on record only", agentprofile.Profile{Account: e, OnRecordSince: &jobs.Presence{FirstHeight: 42, FirstTx: "T", Memos: 1}})
	return v
}

func TestAgentProfileVectors(t *testing.T) {
	v := buildAgentProfile(t)
	bz, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	path := filepath.Join("..", "testdata", "agentprofile.json")
	if *update {
		require.NoError(t, os.WriteFile(path, append(bz, '\n'), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run: go test ./clients/vectors -update-vectors")
	require.JSONEq(t, string(want), string(bz), "the Go implementation no longer produces the agent profile vectors the clients are tested against")
}
