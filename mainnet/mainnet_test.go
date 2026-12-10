package mainnet

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"testing"
)

func TestGenesisIsThePublishedOne(t *testing.T) {
	sum := sha256.Sum256(Genesis)
	if got := hex.EncodeToString(sum[:]); got != GenesisSHA256 {
		t.Fatalf("embedded genesis sha256 %s, want %s", got, GenesisSHA256)
	}
	var doc struct {
		ChainID string `json:"chain_id"`
	}
	if err := json.Unmarshal(Genesis, &doc); err != nil || doc.ChainID != ChainID {
		t.Fatalf("chain_id %q (%v), want %q", doc.ChainID, err, ChainID)
	}
}

// Every seed is id@host:port with a 40-hex-digit node ID, as CometBFT
// needs, and none repeats.
func TestSeedsAreWellFormed(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{40}@[a-z0-9.-]+:[0-9]+$`)
	seen := map[string]bool{}
	for _, s := range Seeds {
		if !re.MatchString(s) {
			t.Errorf("malformed seed %q", s)
		}
		if seen[s] {
			t.Errorf("repeated seed %q", s)
		}
		seen[s] = true
	}
	if len(Seeds) < 2 {
		t.Errorf("want at least two seeds, have %d", len(Seeds))
	}
}
