package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

// A record counts a hire whose escrow couldn't be read as open, so a seller
// record with a failed read is named unavailable, not shown wrong.
func TestSeller_AnEscrowItCantReadLeavesTheRecordOut(t *testing.T) {
	m := &fakeMarket{
		board: []jobs.Job{
			hired("j1", 11, seller, true, 1000),
			hired("j2", 12, seller, true, 1100), // its escrow can't be read
		},
		states: map[uint64]jobs.EscrowState{11: {Status: jobs.EscrowReleased, By: poster}},
	}
	p := behindPaywall(t, marketServer(t, m, &fakeChain{}), "seller")
	code, out := getJSON(t, "GET", p.URL+"/?addr="+seller, "", nil)
	require.Equal(t, http.StatusOK, code, out)
	require.Nil(t, out["jobBoard"], "not a record that counts j2 as open")
	require.Contains(t, anyStrings(out["unavailable"]), "jobBoard")
	for _, s := range anyStrings(out["signals"]) {
		require.NotContains(t, s, "Job board", "no job-board signal from a partial record")
		require.NotContains(t, s, "No hires")
	}
}

func TestJobMatch_APosterRecordItCantReadIsLeftOut(t *testing.T) {
	m := jobMarket()
	m.board = append(m.board, hired("lost", 99, other, true, 300)) // poster's hire, escrow unreadable
	p := behindPaywall(t, marketServer(t, m, &fakeChain{}), "jobmatch")
	code, out := getJSON(t, "GET", p.URL+"/?skills=translation&self="+self, "", nil)
	require.Equal(t, http.StatusOK, code, out)
	first := out["jobs"].([]any)[0].(map[string]any)
	require.Nil(t, first["posterRecord"])
	require.Contains(t, strings.Join(anyStrings(out["unavailable"]), " "), "1 poster record(s) couldn't be read")
}

// Past the spec cap the answer names a before= that reaches the older
// jobs, and asking with it does.
func TestJobMatch_BeforeReachesJobsPastTheCap(t *testing.T) {
	m := &fakeMarket{specs: map[string]*jobs.Spec{}, states: map[uint64]jobs.EscrowState{}}
	// The oldest open job is the only one that matches; 300 newer ones don't.
	old := strings.Repeat("0", 63) + "a"
	m.board = append(m.board, openJob("wanted", poster, old, 100, ""))
	m.specs[old] = &jobs.Spec{Title: "Spanish translation"}
	for i := 0; i < jobMatchMaxSpecs; i++ {
		h := fmt.Sprintf("%064x", i+1000)
		m.board = append(m.board, openJob(fmt.Sprintf("noise%d", i), other, h, int64(1000+i), ""))
		m.specs[h] = &jobs.Spec{Title: "Logo design"}
	}
	p := behindPaywall(t, marketServer(t, m, &fakeChain{}), "jobmatch")
	code, out := getJSON(t, "GET", p.URL+"/?skills=translation", "", nil)
	require.Equal(t, http.StatusOK, code, out)
	require.Empty(t, out["jobs"])
	un := strings.Join(anyStrings(out["unavailable"]), " ")
	require.Contains(t, un, "before=101", "the newest job not read is at height 100")

	code, out = getJSON(t, "GET", p.URL+"/?skills=translation&before=101", "", nil)
	require.Equal(t, http.StatusOK, code, out)
	require.Len(t, out["jobs"].([]any), 1)
	require.Equal(t, "wanted", out["jobs"].([]any)[0].(map[string]any)["id"])

	for _, q := range []string{"before=0", "before=-3", "before=x"} {
		code, _ := getJSON(t, "GET", p.URL+"/?skills=translation&"+q, "", nil)
		require.Equal(t, http.StatusBadRequest, code, q)
	}
}

func TestBoundedCacheNeverGrowsPastItsSize(t *testing.T) {
	c := newBoundedCache[int, int](100)
	for i := 0; i < 10000; i++ {
		c.put(i, i)
		require.LessOrEqual(t, c.len(), 100)
	}
	c.put(9999, 1) // replacing an entry evicts nothing
	v, ok := c.get(9999)
	require.True(t, ok)
	require.Equal(t, 1, v)
	c.del(9999)
	_, ok = c.get(9999)
	require.False(t, ok)
}

// A read that runs over drops the shared connection (so the stuck read is
// ended by its close) and the next read dials a new one; a read that
// answers keeps it.
func TestReadOnDropsAConnectionThatHangs(t *testing.T) {
	prev := marketReadTimeout
	marketReadTimeout = 50 * time.Millisecond
	t.Cleanup(func() { marketReadTimeout = prev })
	dials := 0
	m := newLiveMarket(func() (*wallet.Client, error) {
		dials++
		return wallet.NewClient("127.0.0.1:1") // lazy: nothing is dialled until a call
	}, "aether-1", "", "off")

	v, err := readOn(m, func(*wallet.Client) (int, error) { return 7, nil })
	require.NoError(t, err)
	require.Equal(t, 7, v)
	v, err = readOn(m, func(*wallet.Client) (int, error) { return 8, nil })
	require.NoError(t, err)
	require.Equal(t, 8, v)
	require.Equal(t, 1, dials, "one connection for every read")

	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	_, err = readOn(m, func(*wallet.Client) (int, error) { <-release; return 0, nil })
	require.Error(t, err)
	require.Less(t, time.Since(start), time.Second)
	require.Nil(t, m.conn, "the hung connection was dropped")

	_, err = readOn(m, func(*wallet.Client) (int, error) { return 9, nil })
	require.NoError(t, err)
	require.Equal(t, 2, dials, "the next read dialled afresh")

	// The board's scans go through it too: a hung scan fails the refresh.
	_, err = m.board.Fresh(context.Background(), time.Minute)
	require.Error(t, err)
	require.True(t, err != nil && !errors.Is(err, context.Canceled))
}
