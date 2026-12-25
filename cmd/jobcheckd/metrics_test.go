package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/whoyoujoshin/aether/jobcheck"
	"github.com/whoyoujoshin/aether/jobs"
)

const testImage = "docker.io/library/alpine@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc"

func TestJobcheckMetricsPassFailTimeout(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte(strings.Repeat("k", 32))
	exec := jobcheck.Mock{Handler: func(_ context.Context, _ jobs.Check, delivery []byte) (jobcheck.Result, error) {
		res := jobcheck.Result{Output: "x", OutputBytes: 1, Seconds: 0.01, OutputHash: jobs.Hash([]byte("x"))}
		switch string(delivery) {
		case "PASS":
			res.Passed = true
		case "TIME":
			res.TimedOut = true
			res.ExitCode = 1
		default:
			res.ExitCode = 1
		}
		return res, nil
	}}
	srv := &jobcheck.Server{Secret: secret, Key: priv, Exec: exec, Now: time.Now}
	jm := newJobcheckMetrics()
	h := jm.wrap(srv.Handler())

	run := func(delivery string) {
		body, _ := json.Marshal(jobcheck.Request{
			Version: jobcheck.RequestVersion, JobID: "0123456789abcdef",
			DeliveryHash: jobs.Hash([]byte(delivery)), Delivery: []byte(delivery),
			Check: jobs.Check{Image: testImage, Command: []string{"true"}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/run", bytes.NewReader(body))
		jobcheck.SignRequest(secret, req, body, time.Now())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", delivery, rec.Code, rec.Body.String())
		}
	}
	run("PASS")
	run("FAIL")
	run("TIME")

	text := jm.reg.Gather()
	for _, want := range []string{
		`aether_jobcheckd_runs_total{result="pass"} 1`,
		`aether_jobcheckd_runs_total{result="fail"} 1`,
		`aether_jobcheckd_runs_total{result="timeout"} 1`,
		"aether_jobcheckd_duration_seconds_count 3",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
}

func TestJobcheckMetricsOffLeavesHealth(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	srv := &jobcheck.Server{Secret: []byte(strings.Repeat("k", 32)), Key: priv, Exec: jobcheck.Mock{}}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		// ServeMux returns 404 for unknown paths.
		if rec.Code != 404 {
			t.Fatalf("metrics on the service port: %d", rec.Code)
		}
	}
}
