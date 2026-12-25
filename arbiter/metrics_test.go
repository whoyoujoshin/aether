package main

import (
	"strings"
	"testing"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
)

func TestArbiterMetricsCheckAndRuling(t *testing.T) {
	m := newArbiterMetrics()
	m.observeCheck(jobs.CheckResult{Passed: true}, nil, 20*time.Millisecond)
	m.observeCheck(jobs.CheckResult{ExitCode: 1}, nil, 30*time.Millisecond)
	m.observeCheck(jobs.CheckResult{TimedOut: true, ExitCode: 1}, nil, 40*time.Millisecond)
	m.observeRuling(verdictRelease, methodCheck)
	text := m.reg.Gather()
	for _, want := range []string{
		`aether_arbiter_check_runs_total{result="pass"} 1`,
		`aether_arbiter_check_runs_total{result="fail"} 1`,
		`aether_arbiter_check_runs_total{result="timeout"} 1`,
		"aether_arbiter_check_duration_seconds_count 3",
		`aether_arbiter_rulings_total{verdict="release",method="check"} 1`,
		"aether_arbiter_up 1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
}

func TestArbiterMetricsNilSafe(t *testing.T) {
	var m *arbiterMetrics
	m.observeCheck(jobs.CheckResult{}, nil, time.Second)
	m.observeRuling("release", "check")
}
