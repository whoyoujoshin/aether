package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// askAs asks for a ruling on job as the paywall forwards a paid request:
// payer is who paid ("" for a request that came past no paywall).
func askAs(t *testing.T, url, job, payer string) (status int, code, body string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+"/", strings.NewReader(`{"jobId":"`+job+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if payer != "" {
		req.Header.Set("X-Aether-Payer", payer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	var out struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(b, &out)
	return res.StatusCode, out.Error.Code, string(b)
}

const (
	basePayer  = "0x63Bf00000000000000000000000000000000cA72"
	aetherUser = "aether1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqcqp5j9"
)

// The ARB-3 leftover. A payment in USDC on Base is settled only after a
// ruling, so an ask the model declines costs its requester nothing. With
// two asks a job a day and twenty jobs of its own (posting, offering and
// hiring are open to anyone), one requester spent the whole day's forty
// asks for free, and nobody else got a ruling until midnight UTC.
//
// Now free asks get part of the day: once ten asks have ended without a
// ruling, requests paid on Base aren't put to the model, and a requester
// who pays for the ask (AETH, settled before the request is served) is
// still ruled on.
func TestUnruledLimit_FreeAsksCannotUseUpTheDay(t *testing.T) {
	w := newWorld(t, plainSpec, true)
	w.svc.maxModelJobDay = defaultModelAsksPerJobDay
	var attackerJobs []string
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("00000000000a%04d", i)
		w.addJob(t, id, uint64(300+i))
		attackerJobs = append(attackerJobs, id)
	}
	h := &handler{svc: w.svc}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()

	// The attacker: every one of its jobs, twice, paying on Base, with
	// deliveries the model declines.
	w.judge.err = fmt.Errorf("%w (test)", errDeclined)
	var last int
	var lastCode, lastBody string
	for round := 0; round < 2; round++ {
		for _, id := range attackerJobs {
			last, lastCode, lastBody = askAs(t, srv.URL, id, basePayer)
			if last/100 == 2 {
				t.Fatalf("job %s was ruled on without a judgment: %s", id, lastBody)
			}
		}
	}
	if w.judge.calls > 10 {
		t.Errorf("the model was asked %d times by one requester whose asks are free; want at most 10 of the day's 40", w.judge.calls)
	}
	if last != http.StatusTooManyRequests || lastCode != "unruled_limit" {
		t.Errorf("the attacker's last ask: %d %s, want 429 unruled_limit\n%s", last, lastCode, lastBody)
	}

	// Somebody else's dispute, the same day, paid for in AETH.
	w.judge.err = nil
	status, code, body := askAs(t, srv.URL, jobID, aetherUser)
	if status != http.StatusOK {
		t.Fatalf("an honest requester was turned away after one requester's free asks: %d %s\n%s", status, code, body)
	}
}
