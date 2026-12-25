package vectors

import (
	"encoding/json"
	"fmt"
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
	// About: jobs/about.go's text format and memos.
	About aboutVectors `json:"about"`
	// Match: jobs/match.go and agentprofile.Suggest.
	Match matchVectors `json:"match"`
}

type matchWordsVector struct {
	Text  string   `json:"text"`
	Words []string `json:"words"`
}

type skillsForVector struct {
	Title   string   `json:"title"`
	Tags    []string `json:"tags"`
	Skills  []string `json:"skills"`
	Matched []string `json:"matched"`
}

type suggestVector struct {
	Title   string                    `json:"title"`
	Tags    []string                  `json:"tags"`
	Exclude string                    `json:"exclude"`
	Want    []agentprofile.Suggestion `json:"want"`
}

type matchVectors struct {
	Comment   string             `json:"comment"`
	Words     []matchWordsVector `json:"words"`
	SkillsFor []skillsForVector  `json:"skillsFor"`
	// Suggest runs over find's payments, aboutTexts and jobs.json's board.
	Suggest []suggestVector `json:"suggest"`
}

type findVectors struct {
	Comment  string             `json:"comment"`
	Payments []jobPaymentVector `json:"payments"`
	// AboutTexts are the host's stored about texts, by hash (a memo whose
	// hash isn't here has no text).
	AboutTexts map[string]string               `json:"aboutTexts"`
	Queries    map[string][]agentprofile.Entry `json:"queries"`
	// Accepting is agentprofile.Accepting over the "" query, by arbiter.
	Accepting map[string][]agentprofile.Entry `json:"accepting"`
}

type aboutInputVector struct {
	Summary string   `json:"summary"`
	Skills  []string `json:"skills"`
	// Arbiters, when present, go through AboutText.WithArbiters after
	// NewAbout; Terms is the result's ArbiterTerms.
	Arbiters []string `json:"arbiters,omitempty"`
	Terms    string   `json:"terms,omitempty"`
	Valid    bool     `json:"valid"`
	Encoded  string   `json:"encoded,omitempty"` // canonical bytes, as UTF-8
	Hash     string   `json:"hash,omitempty"`
}

type aboutVectors struct {
	Comment string             `json:"comment"`
	Inputs  []aboutInputVector `json:"inputs"`
	// Decode: bytes -> whether DecodeAbout accepts them.
	Decode map[string]bool `json:"decode"`
	// Parsed: memo -> hash ("none" a removal), null if not an about memo.
	Parsed map[string]*string `json:"parsed"`
	// Abouts: jobs.Abouts over Payments.
	Payments []jobPaymentVector    `json:"payments"`
	Abouts   map[string]jobs.About `json:"abouts"`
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
	aboutTexts := map[string]*jobs.AboutText{}
	v.Find.AboutTexts = map[string]string{}
	findArbA, findArbB := "aether1"+strings.Repeat("q", 58), "aether1"+strings.Repeat("p", 58)
	arbitersFor := map[string][]string{"legal": {findArbA, findArbB}, "summaries": {"none"}}
	aboutOf := func(summary string, skills ...string) string {
		a, err := jobs.NewAbout(summary, skills)
		if err != nil {
			t.Fatal(err)
		}
		if l := arbitersFor[skills[0]]; l != nil {
			if a, err = a.WithArbiters(l); err != nil {
				t.Fatal(err)
			}
		}
		b, err := a.Encode()
		if err != nil {
			t.Fatal(err)
		}
		aboutTexts[jobs.Hash(b)], v.Find.AboutTexts[jobs.Hash(b)] = &a, string(b)
		return jobs.AboutMemo(jobs.Hash(b))
	}
	findPays = append(findPays,
		wallet.IncomingPayment{Hash: "F7", Height: 36, From: "aether1seller1", Memo: aboutOf("Translates READMEs between English and Spanish.", "translation", "spanish")},
		wallet.IncomingPayment{Hash: "F8", Height: 37, From: "aether1seller3", Memo: aboutOf("Reads contracts and flags risky clauses.", "legal", "contracts")},
		wallet.IncomingPayment{Hash: "F9", Height: 38, From: "aether1writer", Memo: aboutOf("Plain-language summaries; also light translation.", "summaries", "translation work")},
		wallet.IncomingPayment{Hash: "FA", Height: 39, From: "aether1ghost", Memo: jobs.AboutMemo(strings.Repeat("e", 64))},
		wallet.IncomingPayment{Hash: "FB", Height: 40, From: "aether1poster1", Memo: aboutOf("Posts jobs.", "hiring")},
		wallet.IncomingPayment{Hash: "FC", Height: 41, From: "aether1poster1", Memo: jobs.AboutMemo(jobs.AboutNone)},
	)
	v.Find.Comment = "agentprofile.Find with jobs.json's board and states (escrows not listed there are unknown), no bonds or bond takes, about texts from aboutTexts"
	v.Find.Queries = map[string][]agentprofile.Entry{}
	for i := range findPays {
		findPays[i].Amount = sdk.NewCoins(sdk.NewCoin("uaeth", math.NewInt(jobs.ActionAmount)))
		v.Find.Payments = append(v.Find.Payments, jobPaymentVector{Hash: findPays[i].Hash, Height: findPays[i].Height, From: findPays[i].From,
			AmountUaeth: "1", Memo: findPays[i].Memo})
	}
	findSrc := agentprofile.Sources{Board: jv.Board, Names: jobs.Names(findPays), Presence: jobs.Presences(findPays),
		Abouts: jobs.Abouts(findPays), AboutText: func(h string) (*jobs.AboutText, error) { return aboutTexts[h], nil },
		State: func(h jobs.Hire) (jobs.EscrowState, error) {
			s, ok := jv.States[strings.TrimSpace(jsonNum(h.EscrowID))]
			if !ok {
				return jobs.EscrowState{Status: jobs.EscrowUnknown}, nil
			}
			return jobs.EscrowState{Status: s.Status, By: s.By}, nil
		}}
	for _, q := range []string{"", "sol", "SOL", "translate", "judge", "nobody", "translation", "spanish", "legal", "hiring"} {
		list := agentprofile.Find(findSrc, q, 0)
		if list == nil {
			list = []agentprofile.Entry{}
		}
		v.Find.Queries[q] = list
	}
	v.Find.Accepting = map[string][]agentprofile.Entry{}
	for _, arb := range []string{findArbA, findArbB, "none", "aether1" + strings.Repeat("z", 58)} {
		v.Find.Accepting[arb] = agentprofile.Accepting(agentprofile.Find(findSrc, "", 0), arb)
	}

	v.About = buildAbout(t)
	v.Match = matchVectors{Comment: "jobs.MatchWords, jobs.SkillsFor, and agentprofile.Suggest over find's payments, aboutTexts and jobs.json's board"}
	for _, s := range []string{"Fix Node.js... in C#!", "İstanbul café", "Machine-Learning / NLP", "go/rust", "  ", "a.b.c. d..", "C++ & c# + .net", "UPPER lower 123"} {
		w := jobs.MatchWords(s)
		if w == nil {
			w = []string{}
		}
		v.Match.Words = append(v.Match.Words, matchWordsVector{Text: s, Words: w})
	}
	for _, c := range []skillsForVector{
		{Title: "Translate a README into Spanish", Tags: []string{"Translation", "Machine Learning"}, Skills: []string{"translation", "spanish", "machine learning", "learning machine", "go", "span"}},
		{Title: "Port a go rust crate", Skills: []string{"go/rust", "rust"}},
		{Title: "Review C++ code", Skills: []string{"c++", "c", "code review"}},
		{Title: "", Tags: []string{"node.js"}, Skills: []string{"node.js", "node"}},
		{Title: "Draw a logo", Skills: []string{"logos"}},
	} {
		if c.Tags == nil {
			c.Tags = []string{}
		}
		c.Matched = jobs.SkillsFor(c.Title, c.Tags, c.Skills)
		if c.Matched == nil {
			c.Matched = []string{}
		}
		v.Match.SkillsFor = append(v.Match.SkillsFor, c)
	}
	for _, c := range []suggestVector{
		{Title: "Translate a README into Spanish", Tags: []string{"translation"}},
		{Title: "Translate a contract", Tags: []string{"legal"}, Exclude: "aether1seller3"},
		{Title: "Review contracts", Tags: []string{}},
		{Title: "Draw a logo", Tags: []string{}},
	} {
		got := agentprofile.Suggest(findSrc, c.Title, c.Tags, c.Exclude, 0)
		if got == nil {
			got = []agentprofile.Suggestion{}
		}
		c.Want = got
		v.Match.Suggest = append(v.Match.Suggest, c)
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
	add("arbiter that never releases", agentprofile.Profile{Account: b,
		Arbiter: &jobs.ArbiterRecord{Named: 6, Posters: 2, TopPosterHires: 3, Ruled: 4, RefundedToBuyer: 4, RefundedDelivered: 4, RefundedPaidSellers: 1}})
	add("arbiter that refunds sellers others pay", agentprofile.Profile{Account: b,
		Arbiter: &jobs.ArbiterRecord{Named: 8, Posters: 2, TopPosterHires: 4, Ruled: 8, ReleasedToSeller: 2, RefundedToBuyer: 6, RefundedDelivered: 6, RefundedPaidSellers: 5}})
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

func buildAbout(t *testing.T) aboutVectors {
	v := aboutVectors{Comment: "about texts (jobs/about.go): canonical JSON {v,summary,skills[,arbiters]}, no HTML escaping, arbiters left out when empty; the memo names its sha256",
		Decode: map[string]bool{}, Parsed: map[string]*string{}}
	arbA, arbB := "aether1"+strings.Repeat("q", 58), "aether1"+strings.Repeat("p", 58)
	for _, in := range []struct {
		summary  string
		skills   []string
		arbiters []string
	}{
		{"Translates docs between English and Spanish.", []string{"Translation", "spanish ", "translation", "C#", "go/rust", "  Machine   Learning "}, nil},
		{"  Summaries <of> papers & \"reports\" — fast.  ", nil, nil},
		{"Ünïcödé summary ✓", []string{"node.js", "c++"}, nil},
		{"", nil, nil},
		{"two\nlines", nil, nil},
		{"tab\there", nil, nil},
		{"line\u2028sep", nil, nil},
		{"para\u2029sep", nil, nil},
		{"del\u007fchar", nil, nil},
		{strings.Repeat("é", jobs.MaxAboutSummary), nil, nil},
		{strings.Repeat("é", jobs.MaxAboutSummary+1), nil, nil},
		{"ok", []string{"-lead"}, nil},
		{"ok", []string{"trail-"}, nil},
		{"ok", []string{"trail/"}, nil},
		{"ok", []string{strings.Repeat("a", jobs.MaxSkillLen)}, nil},
		{"ok", []string{strings.Repeat("a", jobs.MaxSkillLen+1)}, nil},
		{"ok", []string{"émoji"}, nil},
		{"ok", []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}, nil},
		{"ok", []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"}, nil},
		{"ok", []string{"a", "A", "a ", "b", "c", "d", "e", "f", "g", "h", "i", "j"}, nil},
		{"ok", []string{""}, nil},
		{"Arbitrated work.", []string{"go"}, []string{arbA, " " + arbB + " ", arbA}},
		{"Only unarbitrated hires.", nil, []string{"NONE"}},
		{"ok", nil, []string{"", " "}},
		{"ok", nil, []string{"none", arbA}},
		{"ok", nil, []string{"aether1short"}},
		{"ok", nil, []string{arbA, arbB, "aether1" + strings.Repeat("z", 58), "aether1" + strings.Repeat("x", 58), "aether1" + strings.Repeat("y", 58)}},
		{"ok", nil, []string{arbA, arbB, "aether1" + strings.Repeat("z", 58), "aether1" + strings.Repeat("x", 58), "aether1" + strings.Repeat("y", 58), "aether1" + strings.Repeat("w", 58)}},
	} {
		vec := aboutInputVector{Summary: in.summary, Skills: in.skills, Arbiters: in.arbiters}
		if vec.Skills == nil {
			vec.Skills = []string{}
		}
		a, err := jobs.NewAbout(in.summary, in.skills)
		if err == nil && in.arbiters != nil {
			a, err = a.WithArbiters(in.arbiters)
			vec.Terms = a.ArbiterTerms()
		}
		if err != nil {
			vec.Terms = ""
		}
		if err == nil {
			b, err := a.Encode()
			if err != nil {
				t.Fatal(err)
			}
			vec.Valid, vec.Encoded, vec.Hash = true, string(b), jobs.Hash(b)
			if _, err := jobs.DecodeAbout(b); err != nil {
				t.Fatal(err)
			}
		}
		v.Inputs = append(v.Inputs, vec)
	}
	for _, b := range []string{
		`{"v":1,"summary":"x","skills":[]}`,
		`{"v":1,"summary":"x","skills":["a","b"]}`,
		`{"v":1,"summary":"<b>","skills":[]}`,
		`{"v":1,"summary":"\u003cb\u003e","skills":[]}`,
		`{"summary":"x","v":1,"skills":[]}`,
		`{"v":1, "summary":"x","skills":[]}`,
		`{"v":1,"summary":"x","skills":["B"]}`,
		`{"v":1,"summary":"x","skills":["a","a"]}`,
		`{"v":1,"summary":"x","skills":[],"extra":1}`,
		`{"v":1,"summary":"x"}`,
		`{"v":1,"summary":"x","skills":null}`,
		`{"v":2,"summary":"x","skills":[]}`,
		`{"v":1,"summary":" x","skills":[]}`,
		`{"v":1,"summary":"x","skills":[]}` + "\n",
		`not json`,
		`{"v":1,"summary":"x","skills":[],"arbiters":["none"]}`,
		`{"v":1,"summary":"x","skills":[],"arbiters":[]}`,
		`{"v":1,"summary":"x","skills":[],"arbiters":["none","` + arbA + `"]}`,
		`{"v":1,"summary":"x","skills":[],"arbiters":["` + arbA + `","` + arbA + `"]}`,
		`{"v":1,"summary":"x","skills":[],"arbiters":["` + arbA + `","` + arbB + `"]}`,
		`{"v":1,"summary":"x","skills":[],"arbiters":["NONE"]}`,
		`{"v":1,"summary":"x","arbiters":["none"],"skills":[]}`,
		`{"v":1,"summary":"x","skills":[],"arbiters":null}`,
	} {
		_, err := jobs.DecodeAbout([]byte(b))
		v.Decode[b] = err == nil
	}
	h := strings.Repeat("a", 64)
	for _, m := range []string{"about:v1:" + h, "about:v1:none", "about:v1:" + strings.Repeat("A", 64), "about:v1:" + h[:63], "about:v1:", "about:v2:" + h, "agent:v1:Ada", "about:v1:None"} {
		if got, ok := jobs.ParseAbout(m); ok {
			g := got
			v.Parsed[m] = &g
		} else {
			v.Parsed[m] = nil
		}
	}
	h2 := strings.Repeat("b", 64)
	pays := []wallet.IncomingPayment{
		{Hash: "A2", Height: 5, From: "aether1x", Memo: jobs.AboutMemo(h2)},
		{Hash: "A1", Height: 3, From: "aether1x", Memo: jobs.AboutMemo(h)},
		{Hash: "A3", Height: 4, From: "aether1y", Memo: jobs.AboutMemo(h)},
		{Hash: "A4", Height: 6, From: "aether1y", Memo: jobs.AboutMemo(jobs.AboutNone)},
		{Hash: "A5", Height: 7, From: "aether1z", Memo: "about:v1:notahash"},
		{Hash: "A6", Height: 8, From: "aether1w", Memo: jobs.AboutMemo(h2)},
	}
	for i := range pays {
		amt := jobs.ActionAmount
		if pays[i].Hash == "A6" {
			amt = 0 // doesn't count: under the action amount
		}
		pays[i].Amount = sdk.NewCoins(sdk.NewCoin("uaeth", math.NewInt(int64(amt))))
		v.Payments = append(v.Payments, jobPaymentVector{Hash: pays[i].Hash, Height: pays[i].Height, From: pays[i].From,
			AmountUaeth: fmt.Sprint(amt), Memo: pays[i].Memo})
	}
	v.Abouts = jobs.Abouts(pays)
	return v
}
