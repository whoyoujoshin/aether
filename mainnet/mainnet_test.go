package mainnet

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
