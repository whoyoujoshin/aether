package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

var binaries = []struct {
	name string
	pkg  string
	dir  string // empty: repo root
}{
	{"aetherd", "./cmd/aetherd", ""},
	{"rcgenesis", "./cmd/rcgenesis", ""},
	{"facilitator", "./cmd/facilitator", ""},
	{"paywall", "./cmd/paywall", ""},
	{"x402gateway", "./cmd/x402gateway", ""},
	{"jobcheckd", "./cmd/jobcheckd", ""},
	{"jobboard", "./cmd/jobboard", ""},
	{"receiptcheck", "./cmd/receiptcheck", ""},
	{"arbiter", ".", "arbiter"},
}

func buildAll(repo, binDir string) (map[string]string, error) {
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, b := range binaries {
		dest := filepath.Join(binDir, b.name)
		cmd := exec.Command("go", "build", "-o", dest, b.pkg)
		if b.dir != "" {
			cmd.Dir = filepath.Join(repo, b.dir)
		} else {
			cmd.Dir = repo
		}
		cmd.Env = os.Environ()
		raw, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("go build %s: %w\n%s", b.name, err, raw)
		}
		out[b.name] = dest
	}
	return out, nil
}
