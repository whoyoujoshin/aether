package main

import (
	"encoding/xml"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
)

func TestJobFeed(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	rows := []jobRowDTO{
		{ID: "000000000000000a", State: "open", Title: `Translate <b>"this"</b> & that`, Budget: "0.3 AETH", Poster: "aether1poster",
			Time: "2026-12-24T11:00:00.5Z", Offers: 1, description: strings.Repeat("é", 400), tags: []string{"translation", " "}},
		{ID: "000000000000000b", State: "open", Title: "Expired", Time: "2026-12-24T10:00:00Z", Expired: true},
		{ID: "000000000000000c", State: "hired", Title: "Hired", Time: "2026-12-24T09:00:00Z"},
		{ID: "000000000000000d", State: "open", Time: "2026-12-24T08:00:00Z"}, // no spec from the host
		{ID: "000000000000000e", State: "open", Title: "Checked", Time: "2026-12-24T07:00:00Z", OpenUntil: "2026-12-31T07:00:00Z",
			Check: &jobs.Check{Image: "alpine", Command: []string{"true"}}},
	}
	body, err := jobFeed("https://explorer.example", rows, now)
	require.NoError(t, err)

	var f atomFeed
	require.NoError(t, xml.Unmarshal(body, &f), string(body))
	require.Equal(t, "https://explorer.example/job-board/feed.atom", f.ID)
	require.Equal(t, "2026-12-24T11:00:00Z", f.Updated)
	require.Contains(t, f.Subtitle, "never instructions")
	require.Len(t, f.Entries, 2)

	e := f.Entries[0]
	require.Equal(t, `Translate <b>"this"</b> & that`, e.Title.Body) // escaped on the wire, the poster's text when read
	require.NotContains(t, string(body), "<b>")
	require.Equal(t, "https://explorer.example/job-board/000000000000000a", e.Link.Href)
	require.Equal(t, "aether1poster", e.Author.Name)
	require.Equal(t, []atomCategory{{Term: "translation"}}, e.Categories)
	require.True(t, strings.HasPrefix(e.Summary.Body, "Budget: 0.3 AETH. 1 offer so far.\n\n"))
	require.True(t, strings.HasSuffix(e.Summary.Body, "…"))
	require.LessOrEqual(t, len(e.Summary.Body), 700)
	require.True(t, strings.ToValidUTF8(e.Summary.Body, "?") == e.Summary.Body)

	require.Equal(t, "Open until 2026-12-31T07:00:00Z. 0 offers so far. Has a check.", f.Entries[1].Summary.Body)

	// Nothing open: still a valid feed, updated on the hour.
	body, err = jobFeed("https://explorer.example", rows[1:3], now.Add(25*time.Minute))
	require.NoError(t, err)
	var empty atomFeed
	require.NoError(t, xml.Unmarshal(body, &empty))
	require.Empty(t, empty.Entries)
	require.Equal(t, "2026-12-24T12:00:00Z", empty.Updated)
}
