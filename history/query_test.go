package history

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	keys := map[string]bool{"escrow_created.terms": true}
	for _, tc := range []struct {
		q    string
		want Plan
	}{
		{"transfer.recipient='aether1x'", Plan{Conds: []Cond{{Key: "transfer.recipient", Value: "aether1x"}}}},
		{"tx.height>=5 AND tx.height<=9", Plan{MinHeight: 5, MaxHeight: 9}},
		{"tx.height>5 AND tx.height<9", Plan{MinHeight: 6, MaxHeight: 8}},
		{"tx.height=7", Plan{MinHeight: 7, MaxHeight: 7}},
		{"tx.height='7'", Plan{MinHeight: 7, MaxHeight: 7}},
		{"tx.height>=10 AND tx.height>=3 AND tx.height<=20 AND tx.height<=15", Plan{MinHeight: 10, MaxHeight: 15}},
		{"tx.hash='abcd'", Plan{Hash: "ABCD"}},
		{"escrow_created.terms CONTAINS 'job:'", Plan{Conds: []Cond{{Key: "escrow_created.terms", Value: "job:", Contains: true}}}},
		{"tx.height>=1", Plan{MinHeight: 1}},
	} {
		got, err := Parse(tc.q, keys)
		require.NoError(t, err, tc.q)
		require.Equal(t, tc.want, got, tc.q)
		require.False(t, got.Empty(), tc.q)
	}
	for _, q := range []string{"tx.height<1", "tx.height=0", "tx.height>9 AND tx.height<5", "tx.hash='aa' AND tx.hash='bb'"} {
		p, err := Parse(q, keys)
		require.NoError(t, err, q)
		require.True(t, p.Empty(), q)
	}
}

func TestLikePatternEscapes(t *testing.T) {
	require.Equal(t, `%job:\%\_\\x%`, likePattern(`job:%_\x`))
}

func TestSQLHasNoValuesInline(t *testing.T) {
	q, args := sqlFor(Plan{MinHeight: 3, Conds: []Cond{{Key: "a.b", Value: "x' OR 1=1 --"}}}, "c", true, 10, 0)
	require.NotContains(t, q, "OR 1=1")
	require.Contains(t, args, "x' OR 1=1 --")
	require.Contains(t, q, "ORDER BY b.height DESC, t.index DESC")
}
