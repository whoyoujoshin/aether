package main

import (
	"fmt"
	"io"
	"sort"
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
	codes := map[string]int{}
	calls := map[string]int{}
	for _, e := range r.Events {
		calls[e.Tool]++
		if !e.OK {
			codes[e.Tool+" "+e.Code]++
		}
	}
	printCounts(w, "Tool calls", calls)
	printCounts(w, "Tool errors", codes)
	for _, a := range r.Agents {
		for _, e := range a.Errors {
			fmt.Fprintf(w, "- %s: %s\n", a.Name, e)
		}
	}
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
