package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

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
