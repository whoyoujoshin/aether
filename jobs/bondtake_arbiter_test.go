package jobs

import (
	"strings"
	"testing"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"
)

// CheckArbiterHire is CheckHire plus the offer's arbiter terms: the
// arbiter a hire names may settle it only if the seller's offer accepts
// that arbiter, compared as written.
func TestCheckArbiterHire(t *testing.T) {
	const seller, arb, arb2 = "aether1seller", "aether1arbiter", "aether1arbiter2"
	board := func(terms string) []Job {
		return []Job{{ID: "j", Hire: &Hire{EscrowID: 7, Seller: seller, Arbiter: arb},
			Offers: []Offer{{Seller: "aether1other", Price: "1 AETH", ArbiterTerms: "none"}, {Seller: seller, Price: "2 AETH", ArbiterTerms: terms}}}}
	}
	codes := func(terms, arbiter string, uaeth int64) []string {
		var out []string
		for _, p := range CheckArbiterHire(board(terms), "j", 7, seller, math.NewInt(uaeth), arbiter) {
			require.NotEmpty(t, p.Message)
			out = append(out, p.Code)
		}
		return out
	}
	refused := []string{HireArbiterNotAccepted}
	require.Empty(t, codes("", arb, 2_000_000), "an offer with no terms accepts any arbiter")
	require.Empty(t, codes(arb, arb, 2_000_000))
	require.Empty(t, codes(arb2+","+arb, arb, 2_000_000))
	require.Equal(t, refused, codes(arb2, arb, 2_000_000))
	require.Equal(t, refused, codes("none", arb, 2_000_000))
	require.Equal(t, refused, codes(arb, strings.ToUpper(arb), 2_000_000), "another spelling of the address is refused")
	// CheckHire's problems come first, unchanged.
	require.Equal(t, []string{HireAboveOffer}, codes(arb2, arb, 2_000_001))
	require.Equal(t, []string{HireNotTheHire}, func() []string {
		p := CheckArbiterHire(board(arb2), "j", 8, seller, math.NewInt(1), arb)
		return []string{p[0].Code}
	}())
	// Should the board ever show two offers by the seller, both must accept.
	two := board(arb)
	two[0].Offers = append(two[0].Offers, Offer{Seller: seller, Price: "2 AETH", ArbiterTerms: arb2})
	p := CheckArbiterHire(two, "j", 7, seller, math.NewInt(1), arb)
	require.Len(t, p, 1)
	require.Equal(t, HireArbiterNotAccepted, p[0].Code)
	require.Contains(t, p[0].Message, "accepts only the arbiter(s) "+arb2+", not this arbiter ("+arb+")")
}
