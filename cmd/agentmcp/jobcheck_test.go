package main

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
)

// fakeRunner passes a delivery that contains "PASS".
type fakeRunner struct{ runs []string }

func (f *fakeRunner) Run(_ context.Context, c jobs.Check, delivery []byte) (jobs.CheckResult, error) {
	f.runs = append(f.runs, string(delivery))
	ok := strings.Contains(string(delivery), "PASS")
	res := jobs.CheckResult{Passed: ok, DeliveryHash: jobs.Hash(delivery), OutputHash: jobs.Hash([]byte("out")), Output: "ran " + c.Command[0]}
	if !ok {
		res.ExitCode = 1
	}
	return res, nil
}

var testCheck = jobs.Check{Image: "docker.io/library/alpine@sha256:" + strings.Repeat("ab", 32), Command: []string{"sh", jobs.CheckScriptPath}, Script: "grep -q PASS /aether/delivery"}

// A checked job: posted only if the poster's own solution passes, the
// seller's failing work isn't sent, and the buyer runs the check on the
// delivery before releasing.
func TestJobs_CheckedJob(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	host := fakeJobHost(t)
	prevURL, prevRunner := jobBoardURL, jobCheckRunner
	jobBoardURL = host.URL + "/jobs"
	t.Cleanup(func() { jobBoardURL, jobCheckRunner = prevURL, prevRunner })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	as(t, dir, "buyer")

	post := postJobInput{Title: "Write a FizzBuzz", Description: "Print PASS when done.", Check: &testCheck, Reference: "PASS reference",
		IdempotencyKey: "fizz", WaitSeconds: 1}
	jobCheckRunner = nil
	_, _, err := toolPostJob(ctx, nil, post)
	requireCode(t, err, codeChecksOff)

	runner := &fakeRunner{}
	jobCheckRunner = runner
	bad := post
	bad.Reference = "a reference that fails"
	_, out, err := toolPostJob(ctx, nil, bad)
	requireCode(t, err, codeCheckFailed)
	require.False(t, out.Check.Passed)
	noRef := post
	noRef.Reference = ""
	_, _, err = toolPostJob(ctx, nil, noRef)
	requireCode(t, err, codeInvalidArgument)

	_, posted, err := toolPostJob(ctx, nil, post)
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, posted.Status, posted.Message)
	require.True(t, posted.Check.Passed)
	id := posted.JobID

	// The spec on the host carries the check and only the reference's hash.
	spec := jobSpec(ctx, mustHash(t, posted.Hash))
	require.NotNil(t, spec.Check)
	require.Equal(t, jobs.Hash([]byte("PASS reference")), spec.Check.ReferenceHash)
	require.Equal(t, testCheck.Image, spec.Check.Image)

	as(t, dir, "seller")
	_, found, err := toolFindJobs(ctx, nil, findJobsInput{})
	require.NoError(t, err)
	require.True(t, found.Jobs[0].Checked)
	// A seller checks its own work before offering.
	_, ran, err := toolRunJobCheck(ctx, nil, runJobCheckInput{JobID: id, Content: "my PASS"})
	require.NoError(t, err)
	require.True(t, ran.Result.Passed)
	require.Equal(t, "content", ran.Checked)
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: id, Price: "0.4 AETH"})
	require.NoError(t, err)

	as(t, dir, "buyer")
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: id, Seller: seller, Amount: "0.4 AETH", ExpiresIn: "48h", IdempotencyKey: "h", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)

	// Failing work isn't sent; passing work is.
	as(t, dir, "seller")
	_, refused, err := toolDeliverJob(ctx, nil, deliverJobInput{JobID: id, Content: "wrong", WaitSeconds: 1})
	requireCode(t, err, codeCheckFailed)
	require.False(t, refused.Check.Passed)
	_, delivered, err := toolDeliverJob(ctx, nil, deliverJobInput{JobID: id, Content: "PASS: fizzbuzz", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, delivered.Status, delivered.Message)
	require.True(t, delivered.Check.Passed)

	// The buyer runs the check on the delivery, then releases.
	as(t, dir, "buyer")
	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: id})
	require.NoError(t, err)
	require.Contains(t, job.Next, "run_job_check")
	_, ran, err = toolRunJobCheck(ctx, nil, runJobCheckInput{JobID: id})
	require.NoError(t, err)
	require.True(t, ran.Result.Passed)
	require.Contains(t, ran.Checked, "latest delivery")
	require.Contains(t, ran.Next, "release_escrow")
	require.Equal(t, []string{"a reference that fails", "PASS reference", "my PASS", "wrong", "PASS: fizzbuzz", "PASS: fizzbuzz"}, runner.runs)

	// A job with no check says so.
	_, plain, err := toolPostJob(ctx, nil, postJobInput{Title: "Summarize", Description: "A page.", IdempotencyKey: "sum", WaitSeconds: 1})
	require.NoError(t, err)
	_, _, err = toolRunJobCheck(ctx, nil, runJobCheckInput{JobID: plain.JobID, Content: "x"})
	requireCode(t, err, codeJobNotAllowed)
}

func mustHash(t *testing.T, h string) string {
	t.Helper()
	require.True(t, jobs.ValidHash(h), h)
	return h
}
