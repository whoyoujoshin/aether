package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/whoyoujoshin/aether/jobs"
)

// ARB-2: the Arbiter rules only on a hire the seller agreed to, and a
// seller whose offer says which arbiters it accepts didn't agree to a
// hire naming another. A refund of such a hire would also be paid from
// the seller's bonds that name the Arbiter, posted for other jobs.

const otherArbiter = "aether1otherarbiter"

func TestAudit3_OfferThatRefusesThisArbiter(t *testing.T) {
	cases := []struct {
		name   string
		offers func(o jobs.Offer) []jobs.Offer
		rules  bool
	}{
		{"offer says no arbiter", func(o jobs.Offer) []jobs.Offer { o.ArbiterTerms = "none"; return []jobs.Offer{o} }, false},
		{"offer names another arbiter", func(o jobs.Offer) []jobs.Offer { o.ArbiterTerms = otherArbiter; return []jobs.Offer{o} }, false},
		{"offer names two others", func(o jobs.Offer) []jobs.Offer {
			o.ArbiterTerms = otherArbiter + ",aether1third"
			return []jobs.Offer{o}
		}, false},
		{"this arbiter in another spelling", func(o jobs.Offer) []jobs.Offer { o.ArbiterTerms = strings.ToUpper(me); return []jobs.Offer{o} }, false},
		{"this arbiter as part of a longer address", func(o jobs.Offer) []jobs.Offer { o.ArbiterTerms = me + "x"; return []jobs.Offer{o} }, false},
		// The board keeps one offer a seller (the latest before the hire).
		// Should a reader ever show two, any that refuses is a refusal.
		{"two offers, the first refuses", func(o jobs.Offer) []jobs.Offer {
			a, b := o, o
			a.ArbiterTerms, b.ArbiterTerms = "none", me
			return []jobs.Offer{a, b}
		}, false},
		{"two offers, the second refuses", func(o jobs.Offer) []jobs.Offer {
			a, b := o, o
			a.ArbiterTerms, b.ArbiterTerms = me, otherArbiter
			return []jobs.Offer{a, b}
		}, false},
		{"another seller's offer accepts, the hired seller's refuses", func(o jobs.Offer) []jobs.Offer {
			a, b := o, o
			a.Seller, a.ArbiterTerms = "aether1bystander", me
			b.ArbiterTerms = "none"
			return []jobs.Offer{a, b}
		}, false},

		{"offer names this arbiter", func(o jobs.Offer) []jobs.Offer { o.ArbiterTerms = me; return []jobs.Offer{o} }, true},
		{"offer names this arbiter among two", func(o jobs.Offer) []jobs.Offer {
			o.ArbiterTerms = otherArbiter + "," + me
			return []jobs.Offer{o}
		}, true},
		{"offer sets no terms (any arbiter)", func(o jobs.Offer) []jobs.Offer { return []jobs.Offer{o} }, true},
		{"another seller's offer refuses, the hired seller's accepts", func(o jobs.Offer) []jobs.Offer {
			a, b := o, o
			a.Seller, a.ArbiterTerms = "aether1bystander", "none"
			return []jobs.Offer{a, b}
		}, true},
	}
	for _, delivered := range []bool{false, true} {
		for _, tc := range cases {
			name := tc.name + map[bool]string{false: " (nothing delivered: a refund that takes the bond)", true: " (delivered)"}[delivered]
			t.Run(name, func(t *testing.T) {
				w := newWorld(t, plainSpec, delivered)
				w.board.jobs[0].Offers = tc.offers(w.board.jobs[0].Offers[0])
				ctx := context.Background()

				// The free check and the paid request must agree.
				h := &handler{svc: w.svc}
				srv := httptest.NewServer(h.routes())
				defer srv.Close()
				res, err := http.Get(srv.URL + "/check?job=" + jobID)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				_, perr := w.svc.precheck(ctx, jobID)
				rec, err := w.svc.rule(ctx, jobID)

				if tc.rules {
					if err != nil || perr != nil || res.StatusCode != http.StatusOK {
						t.Fatalf("a hire the seller's offer accepts was turned down: rule %v, precheck %v, GET /check %d", err, perr, res.StatusCode)
					}
					return
				}
				if err == nil {
					t.Fatalf("the seller's offer doesn't accept this arbiter (terms %q), but it ruled %s (%s) on the hire and sent %d settlement(s)",
						w.board.jobs[0].OfferOf(seller).ArbiterTerms, rec.ruling.Verdict, rec.ruling.Method, len(w.chain.sends))
				}
				if got := refusalCode(t, err); got != "hire_unchecked" {
					t.Fatalf("refused %s, want hire_unchecked", got)
				}
				if perr == nil || refusalCode(t, perr) != "hire_unchecked" || res.StatusCode != http.StatusConflict {
					t.Fatalf("the free check disagrees with the paid request: precheck %v, GET /check %d", perr, res.StatusCode)
				}
				if len(w.chain.sends) != 0 || w.svc.store.forJob(jobID) != nil || w.judge.calls != 0 {
					t.Fatal("a refusal sent, kept or asked something")
				}
			})
		}
	}
}
