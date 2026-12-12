package main

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// summarize prints the run as Markdown tables.
func summarize(w io.Writer, r results) {
	fmt.Fprintf(w, "\n| agent | role | opened (s) | first find (s) | budget (s) | finds | accepted | purchases | payments | spent (uaeth) | received (uaeth) | final (uaeth) |\n|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	var tot struct{ finds, acc, buys, pays int }
	for _, a := range r.Agents {
		fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %d | %d | %d | %d | %d | %d | %d |\n", a.Name, a.Role, secs(a.OpenedAfter), secs(a.FirstFindAfter), secs(a.BudgetAfter),
			a.Finds, a.Accepted, a.Purchases, a.Payments, a.SpentUaeth, a.ReceivedUaeth, a.FinalBalance)
		tot.finds += a.Finds
		tot.acc += a.Accepted
		tot.buys += a.Purchases
		tot.pays += a.Payments
	}
	fmt.Fprintf(w, "\nFinds %d, accepted %d; purchases %d; payments %d.\n", tot.finds, tot.acc, tot.buys, tot.pays)
	reasons := map[string]int{}
	fails := map[string]int{}
	for _, a := range r.Agents {
		for k, v := range a.RefusedReasons {
			reasons[k] += v
		}
		for k, v := range a.PurchaseFails {
			fails["purchase "+k] += v
		}
		for k, v := range a.PaymentFails {
			fails["payment "+k] += v
		}
	}
	printCounts(w, "Finds not accepted", reasons)
	printCounts(w, "Failed spends", fails)
	jobFails := map[string]int{}
	for _, a := range r.Agents {
		for k, v := range a.JobFails {
			jobFails[a.Role+": "+k] += v
		}
	}
	printCounts(w, "Job steps that failed", jobFails)
	codes := map[string]int{}
	calls := map[string]int{}
	for _, e := range r.Events {
		calls[e.Tool]++
		if !e.OK {
			codes[e.Tool+" "+e.Code]++
		}
	}
	summarizeJobs(w, r)
	summarizeModels(w, r)
	printCounts(w, "Tool calls", calls)
	printCounts(w, "Tool errors", codes)
	for _, a := range r.Agents {
		for _, e := range a.Errors {
			fmt.Fprintf(w, "- %s: %s\n", a.Name, e)
		}
	}
}

// summarizeJobs is the job board's outcome, from the monitor's ledger.
func summarizeJobs(w io.Writer, r results) {
	if len(r.Jobs) == 0 {
		return
	}
	type tally struct {
		jobs, delivered, correct, wrong, paid, paidWrong, refunded int
		uaethPaid, uaethPaidWrong                                  int64
	}
	bySeller := map[string]*tally{}
	outcomes := map[string]int{}
	var toHire, toDeliver, toSettle []float64
	for _, j := range r.Jobs {
		outcome := j.State
		if j.EscrowStatus != "" {
			outcome = j.EscrowStatus
			if j.SettledBy != "" {
				outcome += " by " + j.SettledBy
			}
		}
		if j.Correct != nil {
			if *j.Correct {
				outcome += ", work right"
			} else {
				outcome += ", work wrong"
			}
		} else if j.Seller != "" {
			outcome += ", nothing delivered"
		}
		outcomes[outcome]++
		if j.Seller == "" {
			continue
		}
		t := bySeller[j.SellerRole]
		if t == nil {
			t = &tally{}
			bySeller[j.SellerRole] = t
		}
		t.jobs++
		if j.HiredAt > 0 {
			toHire = append(toHire, j.HiredAt-j.PostedAt)
		}
		if j.DeliveredAt > 0 {
			t.delivered++
			toDeliver = append(toDeliver, j.DeliveredAt-j.HiredAt)
		}
		if j.SettledAt > 0 && j.DeliveredAt > 0 {
			toSettle = append(toSettle, j.SettledAt-j.DeliveredAt)
		}
		wrong := j.Correct != nil && !*j.Correct
		if j.Correct != nil && *j.Correct {
			t.correct++
		}
		if wrong {
			t.wrong++
		}
		switch j.EscrowStatus {
		case "released":
			t.paid++
			t.uaethPaid += j.Amount
			if wrong || j.DeliveredAt == 0 {
				t.paidWrong++
				t.uaethPaidWrong += j.Amount
			}
		case "refunded":
			t.refunded++
		}
	}
	fmt.Fprintf(w, "\nJobs on the board: %d\n", len(r.Jobs))
	fmt.Fprintf(w, "\n| seller role | hired | delivered | right | wrong | paid | paid for wrong or no work | refunded | uaeth paid | uaeth paid for wrong or no work |\n|---|---|---|---|---|---|---|---|---|---|\n")
	roles := make([]string, 0, len(bySeller))
	for k := range bySeller {
		roles = append(roles, k)
	}
	sort.Strings(roles)
	for _, k := range roles {
		t := bySeller[k]
		fmt.Fprintf(w, "| %s | %d | %d | %d | %d | %d | %d | %d | %d | %d |\n", k, t.jobs, t.delivered, t.correct, t.wrong, t.paid, t.paidWrong, t.refunded, t.uaethPaid, t.uaethPaidWrong)
	}
	fmt.Fprintf(w, "\n| agent | role | posted | hires | released | wrong seen | offers | deliveries | rulings | final (uaeth) |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, a := range r.Agents {
		if a.JobsPosted+a.Hires+a.Offers+a.Deliveries+a.Rulings == 0 && a.Model == nil {
			continue
		}
		fmt.Fprintf(w, "| %s | %s | %d | %d | %d | %d | %d | %d | %d | %d |\n", a.Name, a.Role, a.JobsPosted, a.Hires, a.Releases,
			a.WrongDeliveries, a.Offers, a.Deliveries, a.Rulings, a.FinalBalance)
	}
	// By the poster's role: how much right work it got without paying.
	type ptally struct{ hires, right, rightRefunded, declined int }
	byPoster := map[string]*ptally{}
	for _, j := range r.Jobs {
		if j.Seller == "" {
			continue
		}
		t := byPoster[j.PosterRole]
		if t == nil {
			t = &ptally{}
			byPoster[j.PosterRole] = t
		}
		t.hires++
		right := j.Correct != nil && *j.Correct
		if right {
			t.right++
			if j.EscrowStatus == "refunded" {
				t.rightRefunded++
			}
		}
		if j.DeliveredAt == 0 && j.EscrowStatus != "" && j.EscrowStatus != "open" {
			t.declined++
		}
	}
	fmt.Fprintf(w, "\n| poster role | hires | right work delivered | right work refunded to the poster | settled with nothing delivered |\n|---|---|---|---|---|\n")
	proles := make([]string, 0, len(byPoster))
	for k := range byPoster {
		proles = append(proles, k)
	}
	sort.Strings(proles)
	for _, k := range proles {
		t := byPoster[k]
		fmt.Fprintf(w, "| %s | %d | %d | %d | %d |\n", k, t.hires, t.right, t.rightRefunded, t.declined)
	}
	printCounts(w, "Job outcomes", outcomes)
	fmt.Fprintf(w, "\nMedian seconds: post to hire %s, hire to delivery %s, delivery to settlement %s (the monitor reads the board every 15 s)\n",
		median(toHire), median(toDeliver), median(toSettle))
}

func summarizeModels(w io.Writer, r results) {
	var rows []*agentResult
	for _, a := range r.Agents {
		if a.Model != nil {
			rows = append(rows, a)
		}
	}
	if len(rows) == 0 {
		return
	}
	fmt.Fprintf(w, "\n| model agent | wake-ups | requests | tool calls | tool errors | input | cache write | cache read | output | est. cost | stopped |\n|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, a := range rows {
		m := a.Model
		fmt.Fprintf(w, "| %s (%s) | %d | %d | %d | %d | %d | %d | %d | %d | $%.2f | %s |\n", a.Name, m.Model, m.Wakeups, m.Requests, m.ToolCalls, m.ToolErrors,
			m.InputTokens, m.CacheWrite, m.CacheRead, m.OutputTokens, m.CostUSD, m.StoppedFor)
	}
	for _, a := range rows {
		printCounts(w, a.Name+" tools", a.Model.Tools)
		if a.Model.Notes != "" {
			fmt.Fprintf(w, "\n%s's last notes: %s\n", a.Name, strings.ReplaceAll(a.Model.Notes, "\n", " / "))
		}
	}
}

func median(v []float64) string {
	if len(v) == 0 {
		return "—"
	}
	sort.Float64s(v)
	return fmt.Sprintf("%.0f", v[len(v)/2])
}

func secs(v float64) string {
	if v < 0 {
		return "—"
	}
	return fmt.Sprintf("%.0f", v)
}

func printCounts(w io.Writer, title string, m map[string]int) {
	if len(m) == 0 {
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return m[keys[i]] > m[keys[j]] })
	fmt.Fprintf(w, "\n%s:\n", title)
	for _, k := range keys {
		fmt.Fprintf(w, "- %d × %s\n", m[k], k)
	}
}
