package main

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

// Posters told when work comes in. The first offers on aether-1 from a
// seller outside the project (two, around block 356,000) waited days for
// an answer: an agent can read job_inbox, but nothing asked a person to
// look. --job-poster names posters whose jobs minerwatch follows. It
// reports, once each (by transaction hash), every offer on a job still
// open, every question the poster hasn't answered on a live job, and every
// delivery whose escrow is still open: the same "waiting on the poster"
// rule as job_inbox. Items already settled when first seen are remembered
// and never reported, so the first run reports only what is waiting now.
//
//	MINERWATCH_DISCORD_WEBHOOK=https://discord.com/api/webhooks/... \
//	  minerwatch --job-poster <poster address> --discord-mention <your Discord user ID>

// Job board events: part of the interface, never renamed.
const (
	EventJobOffer    = "job_offer"
	EventJobQuestion = "job_question"
	EventJobDelivery = "job_delivery"
)

// jobSource reads the job board and a hire's escrow.
type jobSource interface {
	Jobs(ctx context.Context) ([]jobs.Job, error)
	EscrowState(ctx context.Context, h jobs.Hire) (jobs.EscrowState, error)
}

// boardSource reads the board through minerwatch's own node connection.
// The board keeps what it has read and asks only for what is new.
type boardSource struct {
	c *wallet.Client
	b *jobs.Board
}

func newBoardSource(c *wallet.Client) *boardSource {
	return &boardSource{c: c, b: &jobs.Board{
		Scan: func(ctx context.Context, from int64) ([]wallet.IncomingPayment, error) {
			return c.GetIncomingPayments(jobs.Address(), from, jobs.ScanLimit)
		},
		Escrows: func(ctx context.Context, from int64) ([]wallet.EscrowCreated, error) {
			return c.EscrowsCreatedWithTerms(ctx, jobs.TermsPrefix, from, jobs.ScanLimit)
		},
	}}
}

func (s *boardSource) Jobs(ctx context.Context) ([]jobs.Job, error) {
	return s.b.Fresh(ctx, time.Second)
}

func (s *boardSource) EscrowState(ctx context.Context, h jobs.Hire) (jobs.EscrowState, error) {
	return jobs.EscrowStatus(ctx, s.c, h.EscrowID)
}

// jobPageBase is where a job's explorer page lives, from the network's job
// board host: https://explorer.aethchain.org/jobs -> .../job-board/.
func jobPageBase(jobBoard string) string {
	base := strings.TrimSuffix(strings.TrimSuffix(jobBoard, "/"), "/jobs")
	if base == "" {
		return ""
	}
	return base + "/job-board/"
}

// checkJobs reports what is newly waiting on each watched poster. An
// unreadable board is logged and retried at the next block; nothing is
// marked seen from a failed read.
func (w *watcher) checkJobs(ctx context.Context, h int64) {
	if w.jobs == nil || len(w.posters) == 0 {
		return
	}
	board, err := w.jobs.Jobs(ctx)
	if err != nil {
		log.Printf("job board at %d: %v", h, err)
		return
	}
	if w.state.JobItems == nil {
		w.state.JobItems = map[string]bool{}
	}
	events, seen := jobEvents(board, w.posters, w.state.JobItems, func(hire jobs.Hire) bool {
		st, err := w.jobs.EscrowState(ctx, hire)
		// As job_inbox: an escrow that can't be read, or settled moments
		// ago, counts as open.
		return err != nil || st.Status == jobs.EscrowOpen || st.Status == jobs.EscrowUnknown
	}, w.jobPages)
	for _, e := range events {
		w.out.deliver(ctx, e)
	}
	for k := range seen {
		w.state.JobItems[k] = true
	}
}

// jobEvents lists the events for items not in known, and every item it
// looked at (to remember, reported or not). open says whether a hire's
// escrow is still open; it is asked only for hired and delivered jobs.
func jobEvents(board []jobs.Job, posters map[string]bool, known map[string]bool, open func(jobs.Hire) bool, pages string) ([]Event, map[string]bool) {
	var out []Event
	seen := map[string]bool{}
	for _, j := range board {
		if !posters[j.Poster] || j.State == jobs.StateClosed {
			continue
		}
		escrowOpen := false
		if j.Hire != nil && (j.State == jobs.StateHired || j.State == jobs.StateDelivered) {
			escrowOpen = open(*j.Hire)
		}
		live := j.State == jobs.StateOpen || escrowOpen
		fields := func(kv ...any) map[string]any {
			f := map[string]any{"job": j.ID, "poster": j.Poster}
			if pages != "" {
				f["url"] = pages + j.ID
			}
			for i := 0; i+1 < len(kv); i += 2 {
				f[kv[i].(string)] = kv[i+1]
			}
			return f
		}
		item := func(kind, tx string) (string, bool) {
			k := kind + ":" + tx
			isNew := tx != "" && !known[k] && !seen[k]
			if tx != "" {
				seen[k] = true
			}
			return k, isNew
		}
		for _, o := range j.Offers {
			if k, isNew := item("offer", o.TxHash); isNew && j.State == jobs.StateOpen {
				out = append(out, Event{Name: EventJobOffer, Height: o.Height, key: k,
					Fields: fields("seller", o.Seller, "price", o.Price, "offers", len(j.Offers), "txHash", o.TxHash)})
			}
		}
		for _, q := range j.Questions {
			if k, isNew := item("question", q.TxHash); isNew && q.AnswerTx == "" && live {
				out = append(out, Event{Name: EventJobQuestion, Height: q.Height, key: k,
					Fields: fields("asker", q.Asker, "question", q.ID, "unanswered", j.Unanswered(), "txHash", q.TxHash)})
			}
		}
		for _, d := range j.Deliveries {
			if k, isNew := item("delivery", d.TxHash); isNew && j.State == jobs.StateDelivered && escrowOpen {
				f := fields("seller", j.Hire.Seller, "deliveryHash", d.Hash, "escrowId", j.Hire.EscrowID, "onExpiry", j.Hire.OnExpiry, "txHash", d.TxHash)
				if j.Hire.ExpiresAt > 0 {
					f["expiresAt"] = time.Unix(j.Hire.ExpiresAt, 0).UTC().Format(time.RFC3339)
				}
				out = append(out, Event{Name: EventJobDelivery, Height: d.Height, key: k, Fields: f})
			}
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Height < out[b].Height })
	return out, seen
}

// jobText is a job event as a sentence. It names accounts and amounts
// only: a job's title, a seller's note and a question's text are written
// by others, so they stay on the job's page.
func jobText(e Event) (string, bool) {
	f := func(k string) any { return e.Fields[k] }
	link := ""
	if u, ok := e.Fields["url"].(string); ok && u != "" {
		link = " " + u
	}
	switch e.Name {
	case EventJobOffer:
		return fmt.Sprintf("New offer on job %v: %v from %v (%v offer(s) waiting). Hire one, or ignore it.%s", f("job"), f("price"), f("seller"), f("offers"), link), true
	case EventJobQuestion:
		return fmt.Sprintf("New question on job %v from %v (%v unanswered). Answers are public, for every seller.%s", f("job"), f("asker"), f("unanswered"), link), true
	case EventJobDelivery:
		pay := "refunds you"
		if f("onExpiry") == "release" {
			pay = "pays the seller"
		}
		at := ""
		if s, ok := e.Fields["expiresAt"].(string); ok {
			at = " at " + s
		}
		return fmt.Sprintf("Delivery in on job %v from %v (escrow %v). Check it, then release or dispute: at its deadline%s the escrow %s.%s", f("job"), f("seller"), f("escrowId"), at, pay, link), true
	}
	return "", false
}

// parsePosters reads --job-poster: addresses, comma-separated.
func parsePosters(list string) (map[string]bool, error) {
	out := map[string]bool{}
	if strings.TrimSpace(list) == "" {
		return out, nil
	}
	as, err := parseAddresses(list, nil)
	if err != nil {
		return nil, fmt.Errorf("--job-poster: %w", err)
	}
	for _, a := range as {
		out[a] = true
	}
	return out, nil
}
