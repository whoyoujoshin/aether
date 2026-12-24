package main

import (
	"fmt"
	"os"

	"github.com/whoyoujoshin/aether/x402"
)

// prepareClaims opens the settlement claim store. A public deployment
// passes require, which refuses to start without a writable --claims-dir:
// in-memory claims forget every settlement on restart, so a retry could
// broadcast a payment that already landed. An empty dir without require
// keeps claims in memory, for a local process that accepts that.
func prepareClaims(dir string, require bool) (x402.ClaimStore, string, error) {
	if dir == "" {
		if require {
			return nil, "", fmt.Errorf("--require-claims needs --claims-dir: a public facilitator must keep settlement claims on disk")
		}
		return x402.NewMemoryClaims(), "memory", nil
	}
	claims, err := x402.OpenFileClaims(dir)
	if err != nil {
		return nil, "", err
	}
	if err := probeClaimsDir(dir); err != nil {
		return nil, "", fmt.Errorf("claims directory %s is not writable: %w", dir, err)
	}
	return claims, "durable", nil
}

// probeClaimsDir writes, syncs and removes a file in dir, so a missing or
// unwritable claims directory fails at start and at /healthz rather than
// on the first settlement.
func probeClaimsDir(dir string) error {
	f, err := os.CreateTemp(dir, ".probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err := f.Write([]byte("ok")); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
