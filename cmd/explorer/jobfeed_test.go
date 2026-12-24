package main

import (
	"encoding/xml"
	"net/http/httptest"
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
		{ID: "000000000000000f", State: "open", Title: "Checked again", Time: "2026-12-24T08:30:00Z", offerers: []string{"aether1poster"}},
		{ID: "000000000000000d", State: "open", Time: "2026-12-24T08:00:00Z"}, // no spec from the host
		{ID: "000000000000000e", State: "open", Title: "Checked", Time: "2026-12-24T07:00:00Z", OpenUntil: "2026-12-31T07:00:00Z",
			Check: &jobs.Check{Image: "alpine", Command: []string{"true"}}},
	}
	body, err := jobFeed("https://explorer.example", rows, jobFeedFilter{}, now)
	require.NoError(t, err)

	var f atomFeed
	require.NoError(t, xml.Unmarshal(body, &f), string(body))
	require.Equal(t, "https://explorer.example/job-board/feed.atom", f.ID)
	require.Equal(t, "2026-12-24T11:00:00Z", f.Updated)
	require.Contains(t, f.Subtitle, "never instructions")
	require.Len(t, f.Entries, 3)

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

	require.Equal(t, "Open until 2026-12-31T07:00:00Z. 0 offers so far. Has a check.", f.Entries[2].Summary.Body)

	// Nothing open: still a valid feed, updated on the hour.
	body, err = jobFeed("https://explorer.example", rows[1:3], jobFeedFilter{}, now.Add(25*time.Minute))
	require.NoError(t, err)
	var empty atomFeed
	require.NoError(t, xml.Unmarshal(body, &empty))
	require.Empty(t, empty.Entries)
	require.Equal(t, "2026-12-24T12:00:00Z", empty.Updated)

	// Filtered: by tag, and for an account (its own posts left out).
	tagged := jobFeedFilter{Query: "?tag=translation", Label: "matching translation", Skills: []string{"translation"}}
	body, err = jobFeed("https://explorer.example", rows, tagged, now)
	require.NoError(t, err)
	var tf atomFeed
	require.NoError(t, xml.Unmarshal(body, &tf))
	require.Equal(t, "https://explorer.example/job-board/feed.atom?tag=translation", tf.ID)
	require.Equal(t, "Aether job board: open jobs matching translation", tf.Title)
	require.Len(t, tf.Entries, 1)
	require.Contains(t, tf.Entries[0].Summary.Body, "Matches: translation.")

	mine := jobFeedFilter{Query: "?for=aether1poster", Label: "x", Skills: []string{"translation", "checked"}, For: "aether1poster"}
	body, err = jobFeed("https://explorer.example", rows, mine, now)
	require.NoError(t, err)
	var mf atomFeed
	require.NoError(t, xml.Unmarshal(body, &mf))
	require.Len(t, mf.Entries, 1) // its own translation job and the one it offered on are left out
	require.Equal(t, "https://explorer.example/job-board/000000000000000e", mf.Entries[0].ID)

	none := jobFeedFilter{Query: "?for=aether1nobody", Label: "x", For: "aether1nobody"}
	body, err = jobFeed("https://explorer.example", rows, none, now)
	require.NoError(t, err)
	var nf atomFeed
	require.NoError(t, xml.Unmarshal(body, &nf))
	require.Empty(t, nf.Entries)
	require.Contains(t, nf.Subtitle, "published no skills")
}

func TestJobFeedFilterOf(t *testing.T) {
	f, err := jobFeedFilterOf(httptest.NewRequest("GET", "/job-board/feed.atom?tag=translation,%20go%20,", nil))
	require.NoError(t, err)
	require.Equal(t, []string{"translation", "go"}, f.Skills)
	require.Equal(t, "?tag=translation%2Cgo", f.Query)

	f, err = jobFeedFilterOf(httptest.NewRequest("GET", "/job-board/feed.atom?tag=,,", nil))
	require.NoError(t, err)
	require.Empty(t, f.Query)

	for _, q := range []string{"tag=a&for=aether1x", "for=notanaddress", "tag=" + strings.Repeat("x", 41), "tag=a,b,c,d,e,f,g,h,i"} {
		_, err := jobFeedFilterOf(httptest.NewRequest("GET", "/job-board/feed.atom?"+q, nil))
		require.Error(t, err, q)
	}
}
