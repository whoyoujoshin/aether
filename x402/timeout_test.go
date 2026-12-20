package x402

import (
	"encoding/json"
	"os"
	"testing"
)

// TestExactTimeoutHeight_SharedVectors holds the rule to the file the TS
// and Python clients test against too.
func TestExactTimeoutHeight_SharedVectors(t *testing.T) {
	raw, err := os.ReadFile("../clients/testdata/x402exact.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Min     int `json:"minTimeoutSeconds"`
		Cap     int `json:"maxTimeoutSecondsCap"`
		Margin  int `json:"marginBlocks"`
		Vectors []struct {
			Name              string `json:"name"`
			Latest            int64  `json:"latest"`
			MaxTimeoutSeconds int    `json:"maxTimeoutSeconds"`
			TimeoutHeight     uint64 `json:"timeoutHeight"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if f.Min != ExactMinTimeoutSeconds || f.Cap != ExactMaxTimeoutSeconds || f.Margin != ExactTimeoutMarginBlocks {
		t.Fatalf("constants %d/%d/%d, file %d/%d/%d", ExactMinTimeoutSeconds, ExactMaxTimeoutSeconds, ExactTimeoutMarginBlocks, f.Min, f.Cap, f.Margin)
	}
	if len(f.Vectors) == 0 {
		t.Fatal("no vectors")
	}
	for _, v := range f.Vectors {
		if got := ExactTimeoutHeight(v.Latest, v.MaxTimeoutSeconds); got != v.TimeoutHeight {
			t.Errorf("%s: got %d, want %d", v.Name, got, v.TimeoutHeight)
		}
	}
}
