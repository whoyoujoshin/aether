package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/whoyoujoshin/aether/jobcheck"
)

func TestCredentialOr(t *testing.T) {
	if got := credentialOr("/explicit", "hmac"); got != "/explicit" {
		t.Fatalf("flag path: %s", got)
	}
	dir := t.TempDir()
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	if got := credentialOr("", "hmac"); got != "" {
		t.Fatalf("missing credential: %s", got)
	}
	p := filepath.Join(dir, "hmac")
	if err := os.WriteFile(p, []byte("0123456789abcdef0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := credentialOr("", "hmac"); got != p {
		t.Fatalf("credential: %s", got)
	}
}

func TestInitKeyWritesHex(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sign.key")
	pub, err := jobcheck.GenerateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jobcheck.ParsePublicKey(pub); err != nil {
		t.Fatal(err)
	}
	if _, err := jobcheck.LoadPrivateKey(path); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}
}
