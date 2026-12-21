package arena

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func demoServer() *httptest.Server {
	return httptest.NewServer(NewServer(NewDemo()).Handler())
}

func TestDemoAPI_HealthMatchesVerifyCompose(t *testing.T) {
	srv := demoServer()
	defer srv.Close()

	res, err := http.Get(srv.URL + "/api/health")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var health map[string]any
	_ = json.NewDecoder(res.Body).Decode(&health)
	if health["mode"] != "demo" || health["ok"] != true {
		t.Fatalf("health: %+v", health)
	}

	res, err = http.Get(srv.URL + "/api/matches?filter=release")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var feed struct {
		Matches []Match `json:"matches"`
	}
	_ = json.NewDecoder(res.Body).Decode(&feed)
	if len(feed.Matches) != 1 || feed.Matches[0].ID != "419605f5dd8bba74" {
		t.Fatalf("release feed: %+v", feed.Matches)
	}

	res, err = http.Get(srv.URL + "/api/matches/c95bb3a0054aa3b4")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var m Match
	_ = json.NewDecoder(res.Body).Decode(&m)
	if m.Status != StatusRefund || m.Ruling == nil || m.Ruling.Verdict != VerdictRefund {
		t.Fatalf("primes match: %+v", m)
	}

	body, _ := json.Marshal(RulingVerifyRequest{JobID: "419605f5dd8bba74"})
	res, err = http.Post(srv.URL+"/api/verify/ruling", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var vr RulingVerifyResult
	_ = json.NewDecoder(res.Body).Decode(&vr)
	if !vr.Valid {
		t.Fatalf("verify: %+v", vr)
	}

	res, err = http.Get(srv.URL + "/api/leaderboard")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var lb Leaderboard
	_ = json.NewDecoder(res.Body).Decode(&lb)
	if len(lb.Agents) == 0 {
		t.Fatal("empty leaderboard")
	}

	comp, _ := json.Marshal(ComposeRequest{Title: "Haiku", Requirements: []string{"Three lines", "5-7-5"}, Amount: "0.02 AETH"})
	res, err = http.Post(srv.URL+"/api/bounties/compose", "application/json", bytes.NewReader(comp))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("compose status %d", res.StatusCode)
	}
	var cr ComposeResult
	_ = json.NewDecoder(res.Body).Decode(&cr)
	if cr.SpecSHA256 == "" {
		t.Fatal("compose hash")
	}

	res, err = http.Get(srv.URL + "/api/stats")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var st Stats
	_ = json.NewDecoder(res.Body).Decode(&st)
	if st.Releases != 1 || st.Refunds != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func TestDemoAPI_NotaryVerify(t *testing.T) {
	d := NewDemo()
	m, err := d.Match(t.Context(), "b2c3d4e5f6071829")
	if err != nil {
		t.Fatal(err)
	}
	if m.Notary == nil || !m.Notary.Present || len(m.Notary.Receipts) == 0 {
		t.Fatalf("expected a demo notary receipt: %+v", m.Notary)
	}
	srv := httptest.NewServer(NewServer(d).Handler())
	defer srv.Close()
	body, _ := json.Marshal(NotaryVerifyRequest{Receipt: &m.Notary.Receipts[0]})
	res, err := http.Post(srv.URL+"/api/verify/notary", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Valid bool `json:"valid"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	if !out.Valid {
		t.Fatalf("notary verify failed: %+v receipt %+v", out, m.Notary.Receipts[0])
	}
}

func TestDemoAPI_BadCompose(t *testing.T) {
	srv := demoServer()
	defer srv.Close()
	res, err := http.Post(srv.URL+"/api/bounties/compose", "application/json", bytes.NewReader([]byte(`{"title":""}`)))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatalf("status %d", res.StatusCode)
	}
}
