package jobcheck

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/whoyoujoshin/aether/jobs"
)

// testdata/checkhash.json fixes the bytes CheckHash hashes, so that a
// verifier in another language can be held to them
// (docs/JOB-CHECK-RUNNER.md, "The check's hash"). Set
// AETHER_WRITE_VECTORS=1 to rewrite the file from the cases below.
func TestCheckHashVectors(t *testing.T) {
	type vector struct {
		Name  string     `json:"name"`
		Check jobs.Check `json:"check"`
		// Encoding is the exact text that is hashed.
		Encoding string `json:"encoding"`
		Hash     string `json:"checkHash"`
	}
	const image = "docker.io/library/alpine@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cases := []vector{
		{Name: "command only", Check: jobs.Check{Image: image, Command: []string{"true"}}},
		{Name: "every field", Check: jobs.Check{Image: image, Command: []string{"sh", "/check/check.sh"}, Script: "#!/bin/sh\ngrep -q PASS /work/delivery\n", TimeoutSeconds: 30,
			ReferenceHash: strings.Repeat("ab", 32)}},
		{Name: "html characters are escaped", Check: jobs.Check{Image: image, Command: []string{"sh", "-c", "test -s /work/delivery && wc -c < /work/delivery > /dev/null"}}},
		{Name: "quotes, backslash, slash and control characters", Check: jobs.Check{Image: image, Command: []string{"printf", "a\"b\\c/d\te\x01f\x7fg\bh\fi\r"}}},
		{Name: "non-ASCII and the line separators", Check: jobs.Check{Image: image, Command: []string{"echo", "h\u00e9llo \u4e16\u754c \U0001F600 \u2028\u2029"}}},
	}
	for i := range cases {
		b, err := json.Marshal(cases[i].Check)
		if err != nil {
			t.Fatal(err)
		}
		cases[i].Encoding, cases[i].Hash = string(b), jobs.Hash(b)
		if got := CheckHash(cases[i].Check); got != cases[i].Hash {
			t.Fatalf("%s: CheckHash %s, want %s", cases[i].Name, got, cases[i].Hash)
		}
		if err := cases[i].Check.Validate(); err != nil {
			t.Fatalf("%s: %v", cases[i].Name, err)
		}
	}
	const file = "testdata/checkhash.json"
	if os.Getenv("AETHER_WRITE_VECTORS") != "" {
		out, err := json.MarshalIndent(cases, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var fixed []vector
	if err := json.Unmarshal(raw, &fixed); err != nil {
		t.Fatal(err)
	}
	if len(fixed) != len(cases) {
		t.Fatalf("%s has %d vectors, the test %d", file, len(fixed), len(cases))
	}
	for i, f := range fixed {
		if f.Name != cases[i].Name || f.Encoding != cases[i].Encoding || f.Hash != cases[i].Hash {
			t.Fatalf("%s: the encoding changed:\n got %s %s\nwant %s %s", f.Name, cases[i].Encoding, cases[i].Hash, f.Encoding, f.Hash)
		}
		if jobs.Hash([]byte(f.Encoding)) != f.Hash || CheckHash(f.Check) != f.Hash {
			t.Fatalf("%s: the file's hash isn't its encoding's", f.Name)
		}
	}
}

// A verdict's output isn't under its signature. The client keeps no more
// of it than a runner sends, and takes a nonce the caller made.
func TestClientBoundsOutputAndTakesANonce(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	secret := []byte(strings.Repeat("s", 32))
	answerWith := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req Request
		_ = json.Unmarshal(body, &req)
		nonce := req.Nonce
		if answerWith != "" {
			nonce = answerWith
		}
		s, _ := SignVerdict(priv, Verdict{Version: Version2, JobID: req.JobID, DeliveryHash: req.DeliveryHash, Image: req.Check.Image,
			Passed: true, OutputHash: jobs.Hash(nil), Runner: PublicKeyHex(priv), CheckHash: CheckHash(req.Check), Nonce: nonce}, "")
		s.Output = strings.Repeat("y", 100<<10) // swapped in after signing
		_ = json.NewEncoder(w).Encode(s)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Secret: secret, Pub: priv.Public().(ed25519.PublicKey), HTTP: srv.Client()}
	check := jobs.Check{Image: testImage, Command: []string{"true"}}
	mine := strings.Repeat("7", NonceLength)
	v, err := c.RunJobNonce(context.Background(), "0123456789abcdef", check, []byte("PASS"), mine)
	if err != nil {
		t.Fatal(err)
	}
	if v.Verdict.Nonce != mine {
		t.Fatalf("nonce %q, want the caller's", v.Verdict.Nonce)
	}
	if len(v.Output) != MaxStoredOutput {
		t.Fatalf("output kept: %d bytes, want %d", len(v.Output), MaxStoredOutput)
	}
	if err := Verify(c.Pub, v); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RunJobNonce(context.Background(), "0123456789abcdef", check, []byte("PASS"), "short"); err == nil {
		t.Fatal("a malformed nonce was sent")
	}
	answerWith = strings.Repeat("8", NonceLength)
	if _, err := c.RunJobNonce(context.Background(), "0123456789abcdef", check, []byte("PASS"), mine); err == nil || !strings.Contains(err.Error(), "nonce") {
		t.Fatalf("a verdict with another nonce was accepted: %v", err)
	}
	if got := BoundOutput("ok\xff"); got != "ok" {
		t.Fatalf("BoundOutput keeps valid UTF-8 only: %q", got)
	}
}
