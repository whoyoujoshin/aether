package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
)

// A checked job's spec comes back with its check, and only when the host's
// bytes hash to the job's spec hash.
func TestJobSpecFor_Check(t *testing.T) {
	spec := jobs.Spec{Title: "Address checker", Description: "Write it.", Check: &jobs.Check{
		Image:   "docker.io/library/python@sha256:bc21b0346f531d55bcf3759f1f03df668fa0f0ba6bb1f5fa50f395f9dd680ea7",
		Command: []string{"python3", "-I", "/aether/check"}, Script: "print('ok')", TimeoutSeconds: 120,
		ReferenceHash: "a7173cda8696379ba6804d3f0930f784f43a709856e28ffa9f67b4254a22aea2",
	}}
	b, hash, err := spec.Encode()
	require.NoError(t, err)
	tampered := append([]byte{}, b...)
	tampered[len(tampered)-3] ^= 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jobs/blobs/" + hash:
			_, _ = w.Write(b)
		default:
			_, _ = w.Write(tampered)
		}
	}))
	defer srv.Close()
	defer func(prev string) { jobBoardURL = prev }(jobBoardURL)
	jobBoardURL = srv.URL + "/jobs"

	got := jobSpecFor(context.Background(), hash)
	require.NotNil(t, got)
	require.Equal(t, spec.Check, got.Check)

	other := jobs.Hash([]byte("something else"))
	require.Nil(t, jobSpecFor(context.Background(), other), "bytes that don't hash to the job's spec are refused")
}

// A spec the host doesn't have yet (asked before the post's block reached
// it) is asked again after a short wait, not remembered as missing for good.
func TestJobSpecFor_MissIsRetried(t *testing.T) {
	spec := jobs.Spec{Title: "Arbiter test B", Description: "List the first five primes."}
	b, hash, err := spec.Encode()
	require.NoError(t, err)
	stored, asked := false, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		if !stored {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	defer func(prev string) { jobBoardURL = prev }(jobBoardURL)
	jobBoardURL = srv.URL + "/jobs"
	defer func(prev time.Duration) { jobSpecMissTTL = prev }(jobSpecMissTTL)
	jobSpecMissTTL = 50 * time.Millisecond

	require.Nil(t, jobSpecFor(context.Background(), hash))
	stored = true
	require.Nil(t, jobSpecFor(context.Background(), hash), "a miss is kept for a moment")
	require.Equal(t, 1, asked, "and the host isn't asked again meanwhile")

	time.Sleep(60 * time.Millisecond)
	got := jobSpecFor(context.Background(), hash)
	require.NotNil(t, got, "after the wait the host is asked again")
	require.Equal(t, "Arbiter test B", got.Title)

	stored = false
	require.NotNil(t, jobSpecFor(context.Background(), hash), "a found spec stays found")
	require.Equal(t, 2, asked)
}
