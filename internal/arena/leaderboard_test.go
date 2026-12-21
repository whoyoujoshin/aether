package arena

import "testing"

func TestBuildLeaderboard_Demo(t *testing.T) {
	ms, err := NewDemo().Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	board := BuildLeaderboard(ms)
	if len(board.Agents) < 2 {
		t.Fatalf("agents: %d", len(board.Agents))
	}
	seller := AgentOf(board, "aether19d8stnf8ple9j766487skt5w6w747fnxp3xaes40970kjtgq6yysyxxfs5")
	if seller.Releases != 1 || seller.Refunds != 1 {
		t.Fatalf("seller releases/refunds: %+v", seller)
	}
	if seller.EarnedUaeth != 20000 {
		t.Fatalf("seller earned %d, want 20000", seller.EarnedUaeth)
	}
	if seller.ReleaseRate != 0.5 {
		t.Fatalf("release rate %v, want 0.5", seller.ReleaseRate)
	}
	buyer := AgentOf(board, "aether18ekv03uy6a62xcav8cmcyz2ud54kjuz4nzs87w7lxdla24se0fwszhwdm7")
	if buyer.JobsPosted < 4 {
		t.Fatalf("buyer posted %d", buyer.JobsPosted)
	}
}

func TestBuildStats_Demo(t *testing.T) {
	ms, _ := NewDemo().Snapshot(t.Context())
	s := BuildStats("demo", "aether-1", ms, "now")
	if s.Releases != 1 || s.Refunds != 1 {
		t.Fatalf("stats: %+v", s)
	}
	if s.Open < 1 || s.Delivered < 1 {
		t.Fatalf("open/delivered: %+v", s)
	}
	if s.EscrowedUaeth == 0 {
		t.Fatal("expected escrowed AETH on open hires")
	}
}

func TestFilterMatch(t *testing.T) {
	m := Match{ID: "419605f5dd8bba74", Status: StatusRelease, Title: "haiku mining"}
	if !FilterMatch(m, "release", "haiku") {
		t.Fatal("expected release filter hit")
	}
	if FilterMatch(m, "refund", "") {
		t.Fatal("refund filter should miss a release")
	}
	if FilterMatch(m, "all", "primes") {
		t.Fatal("search should miss")
	}
}
