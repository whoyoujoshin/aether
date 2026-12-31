package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
)

const (
	tPoster = "aether10pt75nhcvjr8dhs4su3sfcama67u32ju54ugusnyc00c0tlhages897tfw"
	tOther  = "aether1x2z2cguc44lj0sxkvu78lrprpjx82xqrlkywu0juw3t92ww5da0qm39zqx"
	tSeller = "aether12c97j4hspxjxuarawa6ss32dvjur2jsqn7lsr6vut06g7q62wkzs4rsf98"
)

type fakeBoard struct {
	board []jobs.Job
	err   error
	open  map[uint64]bool // escrow id -> open; missing: settled
	asked []uint64
}

func (f *fakeBoard) Jobs(context.Context) ([]jobs.Job, error) { return f.board, f.err }

func (f *fakeBoard) EscrowState(_ context.Context, h jobs.Hire) (jobs.EscrowState, error) {
	f.asked = append(f.asked, h.EscrowID)
	if f.open[h.EscrowID] {
		return jobs.EscrowState{Status: jobs.EscrowOpen}, nil
	}
	return jobs.EscrowState{Status: jobs.EscrowReleased}, nil
}

// recorder keeps the events minerwatch prints, one JSON object a line.
type recorder struct{ events []map[string]any }

func (r *recorder) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			return 0, err
		}
		r.events = append(r.events, m)
	}
	return len(p), nil
}

func jobWatcher(f *fakeBoard, rec *recorder) *watcher {
	return &watcher{out: &deliverer{stdout: rec, now: time.Now}, state: stateFile{Addresses: map[string]*addrState{}},
		posters: map[string]bool{tPoster: true}, jobs: f, jobPages: "https://explorer.example/job-board/"}
}

func jobNames(es []map[string]any) []string {
	var out []string
	for _, e := range es {
		out = append(out, e["event"].(string)+":"+e["txHash"].(string))
	}
	return out
}

// The board on aether-1 when this was built: an open job with an outside
// offer nobody answered, a released hire, and someone else's job.
func liveBoard() []jobs.Job {
	return []jobs.Job{
		{ID: "fd4155d083d78bb8", Poster: tPoster, State: jobs.StateOpen,
			Offers: []jobs.Offer{{Seller: tOther, Price: "0.3 AETH", TxHash: "OFFER1", Height: 357111}}},
		{ID: "64da0f3a3a60456b", Poster: tPoster, State: jobs.StateDelivered,
			Offers:     []jobs.Offer{{Seller: tSeller, Price: "0.05 AETH", TxHash: "OFFER0", Height: 394700}},
			Hire:       &jobs.Hire{EscrowID: 5, Seller: tSeller, OnExpiry: "release", ExpiresAt: 1767225600},
			Deliveries: []jobs.Delivery{{Hash: "abc", TxHash: "DELIV0", Height: 394800}},
			Questions:  []jobs.Question{{ID: "q1", Asker: tOther, TxHash: "Q0", Height: 394750}}},
		{ID: "e437dd74fcb076c1", Poster: tOther, State: jobs.StateOpen,
			Offers: []jobs.Offer{{Seller: tSeller, Price: "0.5 AETH", TxHash: "OTHERS", Height: 336921}}},
	}
}

func TestJobEvents_FirstRunReportsOnlyWhatWaits(t *testing.T) {
	f := &fakeBoard{board: liveBoard(), open: map[uint64]bool{}}
	rec := &recorder{}
	w := jobWatcher(f, rec)
	w.checkJobs(context.Background(), 400000)
	got := jobNames(rec.events)
	if len(got) != 1 || got[0] != "job_offer:OFFER1" {
		t.Fatalf("first run reported %v, want only the waiting offer", got)
	}
	e := rec.events[0]
	if e["seller"] != tOther || e["price"] != "0.3 AETH" || e["url"] != "https://explorer.example/job-board/fd4155d083d78bb8" || e["height"] != float64(357111) {
		t.Fatalf("fields %v", e)
	}
	// Everything looked at is remembered, the settled hire's items too.
	for _, k := range []string{"offer:OFFER1", "offer:OFFER0", "delivery:DELIV0", "question:Q0"} {
		if !w.state.JobItems[k] {
			t.Errorf("%s not remembered", k)
		}
	}
	if w.state.JobItems["offer:OTHERS"] {
		t.Error("another poster's job was followed")
	}

	// Nothing new: nothing reported again.
	rec.events = nil
	w.checkJobs(context.Background(), 400001)
	if len(rec.events) != 0 {
		t.Fatalf("repeat: %v", jobNames(rec.events))
	}
}

func TestJobEvents_NewItemsAsTheyArrive(t *testing.T) {
	f := &fakeBoard{board: liveBoard(), open: map[uint64]bool{}}
	rec := &recorder{}
	w := jobWatcher(f, rec)
	w.checkJobs(context.Background(), 400000)
	rec.events = nil

	// A second offer and a question on the open job; the poster hires on
	// another job and the seller delivers; a question after the hire.
	f.board[0].Offers = append(f.board[0].Offers, jobs.Offer{Seller: tSeller, Price: "0.25 AETH", TxHash: "OFFER2", Height: 400010})
	f.board[0].Questions = []jobs.Question{{ID: "q2", Asker: tSeller, TxHash: "Q2", Height: 400011}}
	f.board = append(f.board, jobs.Job{ID: "d8fff9fdb60803ae", Poster: tPoster, State: jobs.StateDelivered,
		Hire:       &jobs.Hire{EscrowID: 9, Seller: tSeller, OnExpiry: "release", ExpiresAt: 1767225600},
		Deliveries: []jobs.Delivery{{Hash: "def", TxHash: "DELIV9", Height: 400012}},
		Questions:  []jobs.Question{{ID: "q3", Asker: tOther, TxHash: "Q3", Height: 400009}}})
	f.open[9] = true
	w.checkJobs(context.Background(), 400013)
	want := []string{"job_question:Q3", "job_offer:OFFER2", "job_question:Q2", "job_delivery:DELIV9"}
	if got := jobNames(rec.events); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v, want %v (oldest first)", got, want)
	}
	d := rec.events[3]
	if d["escrowId"] != float64(9) || d["expiresAt"] != "2026-01-01T00:00:00Z" || d["onExpiry"] != "release" {
		t.Fatalf("delivery fields %v", d)
	}
	txt := discordText(Event{Name: EventJobDelivery, Fields: map[string]any{"job": d["job"], "seller": d["seller"], "escrowId": d["escrowId"],
		"onExpiry": d["onExpiry"], "expiresAt": d["expiresAt"], "url": d["url"]}})
	if !strings.Contains(txt, "pays the seller") || !strings.Contains(txt, "2026-01-01T00:00:00Z") || !strings.Contains(txt, "/job-board/d8fff9fdb60803ae") {
		t.Fatalf("delivery text %q", txt)
	}
}

func TestJobEvents_AnsweredQuestionsClosedJobsAndSettledEscrows(t *testing.T) {
	f := &fakeBoard{board: []jobs.Job{
		{ID: "a", Poster: tPoster, State: jobs.StateOpen,
			Questions: []jobs.Question{{ID: "q", Asker: tOther, TxHash: "QA", Height: 5, AnswerTx: "ANS"}}},
		{ID: "b", Poster: tPoster, State: jobs.StateClosed,
			Offers: []jobs.Offer{{Seller: tOther, Price: "1 AETH", TxHash: "OB", Height: 6}}},
		{ID: "c", Poster: tPoster, State: jobs.StateHired,
			Hire:      &jobs.Hire{EscrowID: 3, Seller: tSeller},
			Questions: []jobs.Question{{ID: "q", Asker: tOther, TxHash: "QC", Height: 7}}},
	}, open: map[uint64]bool{}}
	rec := &recorder{}
	w := jobWatcher(f, rec)
	w.checkJobs(context.Background(), 10)
	if len(rec.events) != 0 {
		t.Fatalf("reported %v: an answered question, a closed job and a settled hire wait on nobody", jobNames(rec.events))
	}
	if !w.state.JobItems["question:QC"] || !w.state.JobItems["question:QA"] {
		t.Fatalf("settled items not remembered: %v", w.state.JobItems)
	}
	if len(f.asked) != 1 || f.asked[0] != 3 {
		t.Fatalf("escrows asked %v, want only the hired job's", f.asked)
	}
}

func TestJobEvents_UnreadableBoardMarksNothing(t *testing.T) {
	f := &fakeBoard{err: errors.New("history has 1 unrepaired gap(s)")}
	rec := &recorder{}
	w := jobWatcher(f, rec)
	w.checkJobs(context.Background(), 10)
	if len(rec.events) != 0 || len(w.state.JobItems) != 0 {
		t.Fatalf("events %v, state %v", jobNames(rec.events), w.state.JobItems)
	}
	// Once it reads, the waiting offer is reported.
	f.err, f.board = nil, liveBoard()
	w.checkJobs(context.Background(), 11)
	if got := jobNames(rec.events); len(got) != 1 || got[0] != "job_offer:OFFER1" {
		t.Fatalf("after recovery: %v", got)
	}
}

func TestJobText_NamesNoUntrustedText(t *testing.T) {
	e := Event{Name: EventJobQuestion, Fields: map[string]any{"job": "a", "asker": tOther, "unanswered": 1, "question": "q",
		"url": "https://explorer.example/job-board/a"}}
	txt := discordText(e)
	if !strings.Contains(txt, "New question on job a") || strings.Contains(txt, "@everyone") {
		t.Fatalf("%q", txt)
	}
	if jobPageBase("https://explorer.aethchain.org/jobs") != "https://explorer.aethchain.org/job-board/" || jobPageBase("") != "" {
		t.Fatal("jobPageBase")
	}
	if _, err := parsePosters("cosmos1xyz"); err == nil {
		t.Fatal("bad poster accepted")
	}
}
