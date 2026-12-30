package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

func addrN(n byte) string { return sdk.AccAddress(bytes.Repeat([]byte{n}, 32)).String() }

// Set after main_test.go's init has set the aether prefixes.
var seller, poster, other, self, arbiterA string

func init() {
	seller, poster, other, self, arbiterA = addrN(1), addrN(2), addrN(3), addrN(4), addrN(5)
}

type fakeMarket struct {
	listings  []directory.Listing
	listErr   error
	board     []jobs.Job
	boardErr  error
	states    map[uint64]jobs.EscrowState
	bonds     map[string]jobs.SellerBonds
	bondsErr  error
	agent     *erc8004.AgentInfo
	specs     map[string]*jobs.Spec
	specReads int
}

func (f *fakeMarket) Listings(context.Context) ([]directory.Listing, error) {
	return f.listings, f.listErr
}
func (f *fakeMarket) Board(context.Context) ([]jobs.Job, error) { return f.board, f.boardErr }
func (f *fakeMarket) EscrowState(context.Context) jobs.EscrowStateFunc {
	return func(h jobs.Hire) (jobs.EscrowState, error) {
		st, ok := f.states[h.EscrowID]
		if !ok {
			return jobs.EscrowState{}, errors.New("unknown escrow")
		}
		return st, nil
	}
}
func (f *fakeMarket) SellerBonds(_ context.Context, sellers []string) (map[string]jobs.SellerBonds, error) {
	if f.bondsErr != nil {
		return nil, f.bondsErr
	}
	out := map[string]jobs.SellerBonds{}
	for _, s := range sellers {
		if b, ok := f.bonds[s]; ok {
			out[s] = b
		} else {
			out[s] = jobs.SellerBondsOf(nil, nil)
		}
	}
	return out, nil
}
func (f *fakeMarket) Agent(context.Context, string) (*erc8004.AgentInfo, error) { return f.agent, nil }
func (f *fakeMarket) Spec(_ context.Context, hash string) *jobs.Spec {
	f.specReads++
	return f.specs[hash]
}

func marketServer(t *testing.T, m *fakeMarket, chain *fakeChain) *httptest.Server {
	t.Helper()
	assets, err := wallet.NewAssetsFor(wallet.TestnetUSDC)
	require.NoError(t, err)
	s := &server{chain: chain, assets: assets, market: m,
		now: func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) }}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)
	return srv
}

func listing(name, url, payTo string, payments, payers int) directory.Listing {
	return directory.Listing{
		Announcement: directory.Announcement{URL: url, Announcer: payTo, Height: 387272},
		Manifest:     paywall.Manifest{X402Version: paywall.X402Version, Name: name, PayTo: payTo, Price: "1000", PriceAeth: "0.001"},
		Reputation:   &directory.Reputation{Stats: directory.Stats{Payments: payments, Payers: payers, Volume: sdkmath.NewInt(int64(payments) * 1000)}},
	}
}

func hired(id string, escrowID uint64, sellerAddr string, delivered bool, height int64) jobs.Job {
	j := jobs.Job{ID: id, Poster: poster, State: jobs.StateHired, Height: height - 5,
		Offers: []jobs.Offer{{Seller: sellerAddr, Price: "0.1 AETH", Height: height - 2}},
		Hire:   &jobs.Hire{EscrowID: escrowID, Seller: sellerAddr, Amount: "100000uaeth", OnExpiry: "release", Height: height}}
	if delivered {
		j.State = jobs.StateDelivered
		j.Deliveries = []jobs.Delivery{{Hash: "h", Height: height + 20}}
	}
	return j
}

func TestSeller_OneCallSaysWhatTheChainKnows(t *testing.T) {
	m := &fakeMarket{
		listings: []directory.Listing{
			listing("Genesis402 market snapshot", "https://aether.genesis402.example", seller, 1, 1),
			listing("someone else", "https://other.example", other, 9, 9),
		},
		board: []jobs.Job{
			hired("j1", 11, seller, true, 1000),  // released by the buyer
			hired("j2", 12, seller, false, 1100), // paid by the deadline, nothing delivered
			hired("j3", 13, seller, true, 1200),  // refunded
			hired("j4", 14, other, true, 1300),   // someone else's
		},
		states: map[uint64]jobs.EscrowState{
			11: {Status: jobs.EscrowReleased, By: poster},
			12: {Status: jobs.EscrowReleased, By: "expiry"},
			13: {Status: jobs.EscrowRefunded, By: arbiterA},
			14: {Status: jobs.EscrowReleased, By: poster},
		},
		bonds: map[string]jobs.SellerBonds{seller: {Status: jobs.SellerBonded, Bonded: "25 AETH", Uaeth: "25000000",
			Covered: "20 AETH", CoveredUaeth: "20000000", Bonds: 2, Takes: 1, Taken: "1 AETH"}},
		agent: &erc8004.AgentInfo{ChainID: 8453, AgentID: "1237117", Linked: true},
	}
	srv := marketServer(t, m, &fakeChain{balance: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 2500000))})
	p := behindPaywall(t, srv, "seller")

	code, out := getJSON(t, "GET", p.URL+"/?addr="+seller, "", nil)
	require.Equal(t, http.StatusOK, code, out)
	require.Equal(t, seller, out["address"])
	ls := out["listings"].([]any)
	require.Len(t, ls, 1, "only the listings that pay this address")
	l := ls[0].(map[string]any)
	require.Equal(t, "Genesis402 market snapshot", l["name"])
	require.Equal(t, "0.001 AETH", l["price"])
	require.EqualValues(t, 1, l["payments"])

	jb := out["jobBoard"].(map[string]any)["asSeller"].(map[string]any)
	require.EqualValues(t, 3, jb["hires"])
	require.EqualValues(t, 1, jb["releasedByBuyer"])
	require.EqualValues(t, 1, jb["paidByDeadline"])
	require.EqualValues(t, 1, jb["paidUndelivered"])
	require.EqualValues(t, 1, jb["refunded"])
	require.Equal(t, "bonded", out["bonds"].(map[string]any)["status"])
	require.Equal(t, true, out["erc8004Agent"].(map[string]any)["linked"])
	require.Nil(t, out["unavailable"])

	signals := strings.Join(anyStrings(out["signals"]), "\n")
	for _, want := range []string{
		"1 listed service(s) pay this address", "1 payer(s)",
		"Bonded: 25 AETH locked, 20 AETH of it in bonds naming an arbiter",
		"took from its bonds 1 time(s)",
		"3 hire(s), 1 released by the buyer, 1 paid only by the deadline (1 with nothing delivered), 1 refunded",
		"Linked both ways to ERC-8004 agent 1237117",
	} {
		require.Contains(t, signals, want)
	}
	require.NotEmpty(t, out["note"])
}

func TestSeller_ANewAccountReadsAsNew(t *testing.T) {
	m := &fakeMarket{listings: []directory.Listing{listing("fresh", "https://fresh.example", seller, 0, 0)}}
	p := behindPaywall(t, marketServer(t, m, &fakeChain{}), "seller")
	code, out := getJSON(t, "GET", p.URL+"/?addr="+seller, "", nil)
	require.Equal(t, http.StatusOK, code)
	signals := strings.Join(anyStrings(out["signals"]), "\n")
	require.Contains(t, signals, "No purchase yet")
	require.Contains(t, signals, "No bond")
	require.Contains(t, signals, "No hires on the job board as a seller")
	require.NotContains(t, signals, "ERC-8004", "no link claimed, nothing said")
}

// A section that can't be read is named, never shown as zero.
func TestSeller_UnreadableSectionsAreNamedNotZero(t *testing.T) {
	m := &fakeMarket{listErr: errors.New("node down"), bondsErr: errors.New("node down"), boardErr: errors.New("node down"),
		agent: &erc8004.AgentInfo{AgentID: "7", Problem: "Base is limiting requests"}}
	p := behindPaywall(t, marketServer(t, m, &fakeChain{}), "seller")
	code, out := getJSON(t, "GET", p.URL+"/?addr="+seller, "", nil)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, []string{"listings", "bonds", "jobBoard"}, anyStrings(out["unavailable"]), "named, without the node's error text")
	signals := strings.Join(anyStrings(out["signals"]), "\n")
	require.NotContains(t, signals, "No service in the directory", "listings weren't read")
	require.NotContains(t, signals, "No bond", "bonds weren't read")
	require.NotContains(t, signals, "No hires", "the board wasn't read")
	require.Contains(t, signals, "Base couldn't confirm it")
	require.NotContains(t, signals, "doesn't name this address back")
}

func TestSeller_RefusesABadAddress(t *testing.T) {
	p := behindPaywall(t, marketServer(t, &fakeMarket{}, &fakeChain{}), "seller")
	code, _ := getJSON(t, "GET", p.URL+"/", "", nil)
	require.Equal(t, http.StatusBadRequest, code)
	code, _ = getJSON(t, "GET", p.URL+"/?addr=cosmos1abc", "", nil)
	require.Equal(t, http.StatusBadRequest, code)
}

func openJob(id, posterAddr, specHash string, height int64, posted string) jobs.Job {
	return jobs.Job{ID: id, Poster: posterAddr, SpecHash: specHash, State: jobs.StateOpen, Height: height, Time: posted}
}

func jobMarket() *fakeMarket {
	h := func(c byte) string { return strings.Repeat(string(c), 64) }
	recent := "2026-12-30T10:00:00Z"
	m := &fakeMarket{
		board: []jobs.Job{
			openJob("translate", poster, h('a'), 500, recent),
			openJob("checked", poster, h('b'), 490, recent),
			openJob("mine", self, h('c'), 480, recent),
			openJob("offered", poster, h('d'), 470, recent),
			openJob("expired", poster, h('e'), 460, "2026-12-01T10:00:00Z"),
			openJob("nospec", poster, h('f'), 450, recent),
			openJob("unrelated", poster, h('9'), 440, recent),
			hired("taken", 21, other, true, 400),
		},
		states: map[uint64]jobs.EscrowState{21: {Status: jobs.EscrowReleased, By: "expiry"}},
		specs: map[string]*jobs.Spec{
			h('a'): {Title: "Spanish translation of a short paragraph", Budget: "0.1 AETH", DeliverWithin: "48h", OpenFor: "7d"},
			h('b'): {Title: "Summary of a release note", Budget: "0.2 AETH", Tags: []string{"summaries"}, Check: &jobs.Check{}},
			h('c'): {Title: "Spanish translation, my own job"},
			h('d'): {Title: "Spanish translation I offered on"},
			h('e'): {Title: "Spanish translation, closed for offers", OpenFor: "24h"},
			h('9'): {Title: "Logo design"},
		},
	}
	m.board[3].Offers = []jobs.Offer{{Seller: self, Price: "0.1 AETH"}}
	return m
}

func TestJobMatch_FindsWhatFitsAndLeavesOutTheRest(t *testing.T) {
	m := jobMarket()
	p := behindPaywall(t, marketServer(t, m, &fakeChain{}), "jobmatch")
	code, out := getJSON(t, "GET", p.URL+"/?skills=Translation,summaries&self="+self, "", nil)
	require.Equal(t, http.StatusOK, code, out)
	require.Equal(t, []string{"translation", "summaries"}, anyStrings(out["skills"]))
	var ids []string
	for _, j := range out["jobs"].([]any) {
		ids = append(ids, j.(map[string]any)["id"].(string))
	}
	require.Equal(t, []string{"translate", "checked"}, ids, "own, offered-on, expired, unrelated, hired and specless jobs left out")
	first := out["jobs"].([]any)[0].(map[string]any)
	require.Equal(t, "0.1 AETH", first["budget"])
	require.Equal(t, "48h", first["deliverWithin"])
	require.Equal(t, []string{"translation"}, anyStrings(first["matchedSkills"]))
	require.Equal(t, false, first["hasCheck"])
	require.Equal(t, "2027-01-06T10:00:00Z", first["openUntil"])
	require.NotNil(t, first["posterRecord"])
	require.Equal(t, true, out["jobs"].([]any)[1].(map[string]any)["hasCheck"])
	require.Contains(t, strings.Join(anyStrings(out["unavailable"]), " "), "1 open job(s) whose spec")
	require.NotEmpty(t, out["next"])

	// unchecked=true leaves out the job a check decides.
	code, out = getJSON(t, "GET", p.URL+"/?skills=translation,summaries&self="+self+"&unchecked=true&limit=5", "", nil)
	require.Equal(t, http.StatusOK, code)
	require.Len(t, out["jobs"].([]any), 1)

	// Without self, the seller's own and offered-on jobs come back too.
	code, out = getJSON(t, "GET", p.URL+"/?skills=spanish+translation", "", nil)
	require.Equal(t, http.StatusOK, code)
	require.Len(t, out["jobs"].([]any), 3)
}

func TestJobMatch_RefusesBadInput(t *testing.T) {
	p := behindPaywall(t, marketServer(t, jobMarket(), &fakeChain{}), "jobmatch")
	for _, q := range []string{
		"", // no skills
		"?skills=" + strings.Repeat("a", 40),
		"?skills=a,b,c,d,e,f,g,h,i,j,k",
		"?skills=translation&self=nope",
		"?skills=translation&limit=0",
		"?skills=translation&limit=26",
	} {
		code, _ := getJSON(t, "GET", p.URL+"/"+q, "", nil)
		require.Equal(t, http.StatusBadRequest, code, q)
	}
}

func TestJobMatch_ABoardItCantReadIsAnError(t *testing.T) {
	p := behindPaywall(t, marketServer(t, &fakeMarket{boardErr: errors.New("node down")}, &fakeChain{}), "jobmatch")
	code, _ := getJSON(t, "GET", p.URL+"/?skills=translation", "", nil)
	require.Equal(t, http.StatusBadGateway, code, "a paid answer never pretends the board is empty")
}

func TestSellerAndJobMatchHaveHelp(t *testing.T) {
	srv := marketServer(t, &fakeMarket{}, &fakeChain{})
	for _, name := range []string{"seller", "jobmatch"} {
		code, out := getJSON(t, "GET", behindPaywall(t, srv, name).URL+"/help", "", nil)
		require.Equal(t, http.StatusOK, code, name)
		require.NotEmpty(t, out["summary"], name)
	}
	// Without a market neither is served.
	resp, err := http.Get(behindPaywall(t, newTestServer(t, &fakeChain{}), "seller").URL + "/help")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
}

func anyStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// The live market's spec reader checks the host's answer against the
// spec hash posted on chain, and doesn't ask again right after a 404.
func TestLiveMarket_SpecIsCheckedAgainstItsHash(t *testing.T) {
	good := jobs.Spec{Title: "Spanish translation", Description: "Translate this.", Budget: "0.1 AETH"}
	body, hash, err := good.Encode()
	require.NoError(t, err)
	liar := strings.Repeat("b", 64)
	hits := map[string]int{}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := strings.TrimPrefix(r.URL.Path, "/jobs/blobs/")
		hits[h]++
		switch h {
		case hash, liar:
			_, _ = w.Write(body) // the liar serves the right bytes under the wrong hash
		default:
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	m := newLiveMarket(nil, "aether-1", host.URL+"/jobs/", "off")

	got := m.Spec(context.Background(), hash)
	require.NotNil(t, got)
	require.Equal(t, "Spanish translation", got.Title)
	require.NotNil(t, m.Spec(context.Background(), hash))
	require.Equal(t, 1, hits[hash], "a found spec is kept")

	require.Nil(t, m.Spec(context.Background(), liar), "bytes that don't hash to the posted hash are refused")

	missing := strings.Repeat("c", 64)
	require.Nil(t, m.Spec(context.Background(), missing))
	require.Nil(t, m.Spec(context.Background(), missing))
	require.Equal(t, 1, hits[missing], "a 404 isn't asked again at once")

	require.Nil(t, m.Spec(context.Background(), "not-a-hash"))
	require.Zero(t, hits["not-a-hash"])
}
