package main

import (
	"fmt"
	"io"
	"math/big"
	"sort"
	"strings"
	"text/tabwriter"
)

// report prints the state file: the jobs by status, each job, the model
// spend per UTC day, and what the delivered jobs earn.
func report(out io.Writer, st *state) {
	st.mu.Lock()
	defer st.mu.Unlock()

	byStatus := map[string]int{}
	ids := make([]string, 0, len(st.Jobs))
	for id, r := range st.Jobs {
		byStatus[statusOf(r)]++
		ids = append(ids, id)
	}
	statuses := make([]string, 0, len(byStatus))
	for s := range byStatus {
		statuses = append(statuses, s)
	}
	sort.Strings(statuses)
	// Newest first.
	sort.Slice(ids, func(a, b int) bool {
		ra, rb := st.Jobs[ids[a]], st.Jobs[ids[b]]
		if !ra.At.Equal(rb.At) {
			return ra.At.After(rb.At)
		}
		return ids[a] < ids[b]
	})

	fmt.Fprintf(out, "jobworker state %s: %d jobs\n\n", st.path, len(st.Jobs))
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "STATUS\tJOBS")
	for _, s := range statuses {
		fmt.Fprintf(tw, "%s\t%d\n", s, byStatus[s])
	}
	tw.Flush()

	fmt.Fprintln(out)
	tw = tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "JOB\tSTATUS\tPRICE\tMODEL $\tAT (UTC)\tNOTE")
	paid, waiting, refunded := new(big.Rat), new(big.Rat), new(big.Rat)
	var nPaid, nWaiting, nRefunded int
	total := 0.0
	for _, id := range ids {
		r := st.Jobs[id]
		total += r.CostUSD
		note := r.Reason
		switch {
		case r.Status == jobAsked || r.Status == jobAsking || r.Status == jobWouldAsk:
			note = "asked: " + r.Question
		case r.Status == jobDelivered && r.Settled == "":
			note = "awaiting payment"
		case r.Status == jobDelivered:
			note = r.Settled
		}
		if r.InviteDeclined {
			note += " (invitation declined)"
		}
		switch {
		case r.RefundOwed:
			note = "REFUND OWED to the buyer; " + note
		case r.RefundNote != "":
			note = "escrow " + r.RefundNote + "; " + note
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%.4f\t%s\t%s\n", id, statusOf(r), dash(r.Price), r.CostUSD, r.At.UTC().Format("2006-01-02 15:04"), clip(note, 70))
		if r.Status != jobDelivered {
			continue
		}
		v := aeth(r.Price)
		switch r.Settled {
		case settledPaid:
			paid.Add(paid, v)
			nPaid++
		case settledRefunded:
			refunded.Add(refunded, v)
			nRefunded++
		default:
			waiting.Add(waiting, v)
			nWaiting++
		}
	}
	tw.Flush()

	fmt.Fprintln(out)
	days := make([]string, 0, len(st.Spent))
	sum := 0.0
	for d, v := range st.Spent {
		days = append(days, d)
		sum += v
	}
	sort.Strings(days)
	tw = tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "DAY (UTC)\tMODEL $")
	for _, d := range days {
		fmt.Fprintf(tw, "%s\t%.4f\n", d, st.Spent[d])
	}
	fmt.Fprintf(tw, "total\t%.4f\n", sum)
	tw.Flush()

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Delivered jobs, at the price offered (a hire may lock more):")
	tw = tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "paid\t%d\t%s AETH\n", nPaid, amount(paid))
	fmt.Fprintf(tw, "awaiting payment\t%d\t%s AETH\n", nWaiting, amount(waiting))
	fmt.Fprintf(tw, "refunded to the buyer\t%d\t%s AETH\n", nRefunded, amount(refunded))
	tw.Flush()
	fmt.Fprintf(out, "\nModel spend across these jobs: $%.4f\n", total)
}

func statusOf(r *jobRecord) string {
	if r.Status == "" {
		return "(looked at)"
	}
	return r.Status
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// aeth reads a recorded price ("0.2 AETH"); zero for anything else.
func aeth(price string) *big.Rat {
	v := new(big.Rat)
	if m := budgetPattern.FindStringSubmatch(price); m != nil {
		v.SetString(m[1])
	}
	return v
}

func amount(v *big.Rat) string {
	s := v.FloatString(6)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}
