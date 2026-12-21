package arena

import (
	"strings"
	"testing"

	"github.com/whoyoujoshin/aether/jobs"
)

func TestCompose_Valid(t *testing.T) {
	out, err := Compose(ComposeRequest{
		Title:        "Five primes",
		Requirements: []string{"List the first five prime numbers", "In increasing order", "Comma-separated, nothing else"},
		Amount:       "0.02 AETH",
	}, DefaultMainnet.ArbiterAddr)
	if err != nil {
		t.Fatal(err)
	}
	if out.SpecSHA256 == "" || !jobs.ValidHash(out.SpecSHA256) {
		t.Fatalf("hash %q", out.SpecSHA256)
	}
	if !strings.Contains(out.Spec.Description, "1. List the first five prime numbers") {
		t.Fatalf("description: %s", out.Spec.Description)
	}
	if out.Arbiter != DefaultMainnet.ArbiterAddr {
		t.Fatalf("arbiter %s", out.Arbiter)
	}
	if len(out.MCP) != 2 || out.MCP[0].Tool != "post_job" || out.MCP[1].Tool != "hire_for_job" {
		t.Fatalf("mcp: %+v", out.MCP)
	}
	if jobs.Hash([]byte(out.SpecJSON)) != out.SpecSHA256 {
		t.Fatal("spec json hash mismatch")
	}
}

func TestCompose_Rejects(t *testing.T) {
	if _, err := Compose(ComposeRequest{Amount: "1 AETH", Requirements: []string{"x"}}, DefaultMainnet.ArbiterAddr); err == nil {
		t.Fatal("missing title")
	}
	if _, err := Compose(ComposeRequest{Title: "T", Amount: "1 AETH"}, DefaultMainnet.ArbiterAddr); err == nil {
		t.Fatal("missing requirements")
	}
	if _, err := Compose(ComposeRequest{Title: "T", Requirements: []string{"x"}, Amount: "nope"}, DefaultMainnet.ArbiterAddr); err == nil {
		t.Fatal("bad amount")
	}
	if _, err := Compose(ComposeRequest{Title: "T", Requirements: []string{"x"}, Amount: "1 AETH", Arbiter: "cosmos1abc"}, DefaultMainnet.ArbiterAddr); err == nil {
		t.Fatal("bad arbiter")
	}
}

func TestParseUaeth(t *testing.T) {
	n, ok := ParseUaeth("20000uaeth")
	if !ok || n != 20000 {
		t.Fatalf("%d %v", n, ok)
	}
	n, ok = ParseUaeth("0.02 AETH")
	if !ok || n != 20000 {
		t.Fatalf("%d %v", n, ok)
	}
	if FormatAETH(20000) != "0.02 AETH" {
		t.Fatal(FormatAETH(20000))
	}
}
