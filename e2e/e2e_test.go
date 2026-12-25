//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

var shared *Stack

func TestMain(m *testing.M) {
	want := selectedScenarios()
	needStack := false
	for _, s := range want {
		if s != "5" {
			needStack = true
			break
		}
	}
	if needStack {
		s, err := Start(Options{KeepWork: os.Getenv("E2E_KEEP") == "1"})
		if err != nil {
			fmt.Fprintf(os.Stderr, "e2e start: %v\n", err)
			os.Exit(1)
		}
		shared = s
	}
	code := m.Run()
	if shared != nil {
		shared.Stop()
	}
	os.Exit(code)
}

func selectedScenarios() []string {
	raw := strings.TrimSpace(os.Getenv("E2E_SCENARIO"))
	if raw == "" {
		return append([]string{}, Scenarios...)
	}
	var out []string
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func runNamed(t *testing.T, name string) {
	t.Helper()
	want := selectedScenarios()
	ok := false
	for _, s := range want {
		if s == name {
			ok = true
			break
		}
	}
	if !ok {
		t.Skip("scenario not selected")
	}
	if name != "5" && shared == nil {
		t.Fatal("stack not started")
	}
	if err := RunScenario(shared, name); err != nil {
		if shared != nil {
			t.Logf("work dir %s", shared.Work)
			dumpLogs(t, shared)
		}
		t.Fatal(err)
	}
}

func dumpLogs(t *testing.T, s *Stack) {
	t.Helper()
	dir := s.Work + "/logs"
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		b, err := os.ReadFile(dir + "/" + e.Name())
		if err != nil {
			continue
		}
		if len(b) > 4000 {
			b = b[len(b)-4000:]
		}
		t.Logf("--- %s ---\n%s", e.Name(), b)
	}
}

func TestScenario1ExactReceipts(t *testing.T) { runNamed(t, "1") }
func TestScenario2CrashRecovery(t *testing.T) { runNamed(t, "2") }
func TestScenario3Gateway(t *testing.T)       { runNamed(t, "3") }
func TestScenario4CheckedJobs(t *testing.T)   { runNamed(t, "4") }
func TestScenario5Teardown(t *testing.T)      { runNamed(t, "5") }
