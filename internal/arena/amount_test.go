package arena

import "testing"

func TestMatchStatus(t *testing.T) {
	if MatchStatus("open", "", "") != StatusOpen {
		t.Fatal("open")
	}
	if MatchStatus("delivered", "open", "") != StatusDelivered {
		t.Fatal("delivered")
	}
	if MatchStatus("delivered", "released", "release") != StatusRelease {
		t.Fatal("release")
	}
	if MatchStatus("delivered", "refunded", "refund") != StatusRefund {
		t.Fatal("refund")
	}
}

func TestRequirementsOf(t *testing.T) {
	got := RequirementsOf("Do the work.\n1. First\n2. Second\n- Third")
	if len(got) != 3 || got[0] != "First" || got[2] != "Third" {
		t.Fatalf("%v", got)
	}
}
