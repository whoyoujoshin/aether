// Package conformance is a third-party checker for Aether's x402 v2
// exact scheme, discovery listings, and paid-response receipts. Anyone
// can run it against a seller, facilitator, gateway, or catalog: it
// holds no chain key unless a suite is explicitly told to pay.
package conformance

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

// Status is one check's outcome.
type Status string

const (
	Pass Status = "pass"
	Fail Status = "fail"
	Skip Status = "skip"
)

// Check is one named assertion.
type Check struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Report is a probe, discovery, receipt, or suite result.
type Report struct {
	Command string  `json:"command"`
	Target  string  `json:"target,omitempty"`
	OK      bool    `json:"ok"`
	Checks  []Check `json:"checks"`
}

func (r *Report) add(name string, status Status, detail string) {
	r.Checks = append(r.Checks, Check{Name: name, Status: status, Detail: detail})
}

func (r *Report) pass(name, detail string) { r.add(name, Pass, detail) }
func (r *Report) fail(name, detail string) { r.add(name, Fail, detail) }
func (r *Report) skip(name, detail string) { r.add(name, Skip, detail) }

func (r *Report) check(name string, ok bool, passDetail, failDetail string) {
	if ok {
		r.pass(name, passDetail)
		return
	}
	r.fail(name, failDetail)
}

// Finish sets OK: every check passed or was skipped, and at least one
// check ran.
func (r *Report) Finish() {
	r.OK = len(r.Checks) > 0
	for _, c := range r.Checks {
		if c.Status == Fail {
			r.OK = false
			return
		}
	}
}

// Failed is the number of failed checks.
func (r *Report) Failed() int {
	n := 0
	for _, c := range r.Checks {
		if c.Status == Fail {
			n++
		}
	}
	return n
}

// WriteJSON writes the report as indented JSON.
func (r *Report) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// WriteTable writes a human-readable pass/fail table.
func (r *Report) WriteTable(w io.Writer) error {
	if r.Target != "" {
		if _, err := fmt.Fprintf(w, "%s %s\n", r.Command, r.Target); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintf(w, "%s\n", r.Command); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CHECK\tRESULT\tDETAIL")
	for _, c := range r.Checks {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", c.Name, strings.ToUpper(string(c.Status)), c.Detail)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	result := "FAIL"
	if r.OK {
		result = "PASS"
	}
	_, err := fmt.Fprintf(w, "%s (%d failed, %d checks)\n", result, r.Failed(), len(r.Checks))
	return err
}
