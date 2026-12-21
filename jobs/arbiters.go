package jobs

// KnownArbiter is an arbiter run for a network by its operators, not
// chosen by either side of a hire: the Aether Arbiter (docs/ARBITER.md).
// It rules only when asked and paid, publishes every ruling, and names
// the ruling's sha256 in the memo of the transaction that settles the
// escrow, so how it rules is on the record (ArbiterRecordOf).
type KnownArbiter struct {
	Address string `json:"address"`
	Name    string `json:"name"`
	// URL is where a buyer or seller asks it for a ruling (POST, paid)
	// and reads its rulings; URL + "/help" describes it.
	URL string `json:"url"`
}

// KnownArbiters lists, by chain ID, the arbiters a seller's tools trust
// without being told to: a hire naming one protects the seller as a hire
// that releases at its deadline does, since the arbiter can release it to
// them. The first is what hire_for_job names when the buyer names none.
// An arbiter anyone could name isn't here: the buyer picks a hire's
// arbiter, so it could be the buyer's own account.
var KnownArbiters = map[string][]KnownArbiter{
	"aether-1": {{
		// Opened by the opener at 262,226 (5D271DD9…F312); live on
		// Tokyo since 2026-12-20 9:06 PM CST.
		Address: "aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c",
		Name:    "Aether Arbiter",
		URL:     "https://explorer.aethchain.org/svc/arbiter",
	}},
}

// KnownArbiterOf returns chainID's known arbiter at addr, if there is one.
func KnownArbiterOf(chainID, addr string) (KnownArbiter, bool) {
	if addr == "" {
		return KnownArbiter{}, false
	}
	for _, a := range KnownArbiters[chainID] {
		if a.Address == addr {
			return a, true
		}
	}
	return KnownArbiter{}, false
}

// DefaultArbiter is the arbiter a hire on chainID names when the buyer
// names none, if the network has one.
func DefaultArbiter(chainID string) (KnownArbiter, bool) {
	if as := KnownArbiters[chainID]; len(as) > 0 {
		return as[0], true
	}
	return KnownArbiter{}, false
}

// SellerProtectedOn is SellerProtectedWith on chainID, where a hire
// naming one of the network's known arbiters protects the seller too.
func (h Hire) SellerProtectedOn(chainID, trusted string) bool {
	if _, ok := KnownArbiterOf(chainID, h.Arbiter); ok {
		return true
	}
	return h.SellerProtectedWith(trusted)
}
