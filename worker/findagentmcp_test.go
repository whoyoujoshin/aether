package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindAgentmcp(t *testing.T) {
	dir := t.TempDir()
	self := func() (string, error) { return filepath.Join(dir, "jobworker"), nil }
	noPath := func(string) (string, error) { return "", errors.New("not found") }
	onPath := func(string) (string, error) { return "/usr/local/bin/agentmcp", nil }

	// A path given with --agentmcp is used as it is.
	if got, err := findAgentmcp("./mine", self, "linux", onPath); err != nil || got != "./mine" {
		t.Fatalf("given path: %q %v", got, err)
	}
	// Nothing beside it: PATH.
	if got, err := findAgentmcp("", self, "linux", onPath); err != nil || got != "/usr/local/bin/agentmcp" {
		t.Fatalf("PATH: %q %v", got, err)
	}
	// Neither: an error naming where to put it.
	if _, err := findAgentmcp("", self, "linux", noPath); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "agentmcp")) {
		t.Fatalf("missing: %v", err)
	}
	// One beside it wins over PATH.
	if err := os.WriteFile(filepath.Join(dir, "agentmcp"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := findAgentmcp("", self, "linux", onPath); err != nil || got != filepath.Join(dir, "agentmcp") {
		t.Fatalf("beside: %q %v", got, err)
	}
	// On Windows it looks for agentmcp.exe beside it.
	if got, _ := findAgentmcp("", self, "windows", onPath); got != "/usr/local/bin/agentmcp" {
		t.Fatalf("windows without .exe beside: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "agentmcp.exe"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, _ := findAgentmcp("", self, "windows", noPath); got != filepath.Join(dir, "agentmcp.exe") {
		t.Fatalf("windows beside: %q", got)
	}
	// A folder named agentmcp isn't a program.
	d2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(d2, "agentmcp"), 0o755); err != nil {
		t.Fatal(err)
	}
	self2 := func() (string, error) { return filepath.Join(d2, "jobworker"), nil }
	if got, _ := findAgentmcp("", self2, "linux", onPath); got != "/usr/local/bin/agentmcp" {
		t.Fatalf("folder beside: %q", got)
	}
	// os.Executable failing falls back to PATH.
	bad := func() (string, error) { return "", errors.New("no") }
	if got, _ := findAgentmcp("", bad, "linux", onPath); got != "/usr/local/bin/agentmcp" {
		t.Fatalf("no self: %q", got)
	}
}
