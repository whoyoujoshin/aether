package x402

// An exact payment on Aether is a signed bank send that the resource
// server broadcasts when it settles. Without an expiry it stays valid
// until the payer's account sends something else, so a server (or anyone
// it leaked to) could hold it and broadcast it much later. A buyer sets
// the transaction's timeout_height so the chain refuses it once the
// payment's window is over; the facilitator already refuses one whose
// timeout height has passed ("expired"). Reported by Venci (2026-12-20).
//
// The rule, the same in every client (clients/testdata/x402exact.json):
//
//	timeout_height = latest + clamp(maxTimeoutSeconds, 60, 600) + 20
//
// It counts one block per second, faster than Aether's blocks have ever
// been, so it never expires a payment before the server's own deadline:
// at aether-1's ~6 s blocks a 60 s window gives about 8 minutes.

const (
	// ExactMinTimeoutSeconds is the shortest window a payment is given,
	// whatever the requirement's maxTimeoutSeconds (0 or missing included).
	ExactMinTimeoutSeconds = 60
	// ExactMaxTimeoutSeconds is the longest.
	ExactMaxTimeoutSeconds = 600
	// ExactTimeoutMarginBlocks covers a tip that is a few blocks behind.
	ExactTimeoutMarginBlocks = 20
)

// ExactTimeoutHeight is the timeout_height a buyer signs into an exact
// payment on Aether, given the latest block height it knows and the
// requirement's maxTimeoutSeconds.
func ExactTimeoutHeight(latest int64, maxTimeoutSeconds int) uint64 {
	s := maxTimeoutSeconds
	if s < ExactMinTimeoutSeconds {
		s = ExactMinTimeoutSeconds
	}
	if s > ExactMaxTimeoutSeconds {
		s = ExactMaxTimeoutSeconds
	}
	if latest < 0 {
		latest = 0
	}
	return uint64(latest) + uint64(s) + ExactTimeoutMarginBlocks
}

// RequireTimeoutSlackBlocks is how far past a buyer's own rule a
// timeout_height may sit before a facilitator that requires one refuses
// it: the buyer's node may be a few blocks ahead of the facilitator's.
const RequireTimeoutSlackBlocks = 20

// RequireTimeoutLimit is the furthest timeout_height a facilitator with
// RequireTimeout accepts, given its own latest height: what
// ExactTimeoutHeight gives a buyer at that height, plus
// RequireTimeoutSlackBlocks. A payment signed by Aether's clients is
// always under it; one meant to be held for later is not.
func RequireTimeoutLimit(latest int64, maxTimeoutSeconds int) uint64 {
	return ExactTimeoutHeight(latest, maxTimeoutSeconds) + RequireTimeoutSlackBlocks
}
