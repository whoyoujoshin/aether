package jobcheck

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
)

const testImage = "docker.io/library/alpine@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc"

func TestValidImageRejectsTags(t *testing.T) {
	if jobs.ValidImage("alpine:latest") || jobs.ValidImage("alpine:3.20") || jobs.ValidImage("alpine") {
		t.Fatal("a mutable tag was accepted")
	}
	if !jobs.ValidImage(testImage) {
		t.Fatal("a digest-pinned image was refused")
	}
}

func TestSignAndVerify(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/k"
	pubHex, err := GenerateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := LoadPrivateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ParsePublicKey(pubHex)
	if err != nil {
		t.Fatal(err)
	}
	v := Verdict{
		Version: Version, JobID: "0123456789abcdef", DeliveryHash: jobs.Hash([]byte("work")),
		Image: testImage, Passed: true, ExitCode: 0, OutputHash: jobs.Hash([]byte("ok\n")),
		OutputBytes: 3, Seconds: 0.1, Runner: pubHex,
	}
	signed, err := SignVerdict(priv, v, "ok\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(pub, signed); err != nil {
		t.Fatal(err)
	}

	tampered := signed
	tampered.Verdict.Passed = false
	if err := Verify(pub, tampered); err == nil {
		t.Fatal("a tampered verdict field verified")
	}
	tampered = signed
	tampered.Signature = strings.Repeat("00", ed25519.SignatureSize)
	if err := Verify(pub, tampered); err == nil {
		t.Fatal("a bad signature verified")
	}
	otherPub, _, _ := ed25519.GenerateKey(nil)
	if err := Verify(otherPub, signed); err == nil {
		t.Fatal("another key verified the verdict")
	}
}

func TestAuth(t *testing.T) {
	secret := []byte(strings.Repeat("s", 32))
	body := []byte(`{"ok":true}`)
	now := time.Unix(1_700_000_000, 0)
	req := httptest.NewRequest(http.MethodPost, "/v1/run", bytes.NewReader(body))
	SignRequest(secret, req, body, now)
	if err := CheckRequest(secret, req, body, now, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := CheckRequest([]byte(strings.Repeat("x", 32)), req, body, now, time.Minute); err == nil {
		t.Fatal("the wrong secret passed")
	}
	if err := CheckRequest(secret, req, []byte(`other`), now, time.Minute); err == nil {
		t.Fatal("a different body passed")
	}
	if err := CheckRequest(secret, req, body, now.Add(2*time.Minute), time.Minute); err == nil {
		t.Fatal("a stale timestamp passed")
	}
	bare := httptest.NewRequest(http.MethodPost, "/v1/run", bytes.NewReader(body))
	if err := CheckRequest(secret, bare, body, now, time.Minute); err == nil {
		t.Fatal("a request with no MAC passed")
	}
}

func TestDockerArgsLockedDown(t *testing.T) {
	c := jobs.Check{Image: testImage, Command: []string{"sh", jobs.CheckScriptPath, "-x"}, Script: "true"}
	args := strings.Join(Docker{}.Args(c, "/tmp/d", "/tmp/s", "aether-jobcheck-1"), " ")
	for _, want := range []string{
		"--network none", "--read-only", "--cap-drop ALL", "--security-opt no-new-privileges",
		"--user 65534:65534", "--pids-limit 128", "--memory 512m", "--memory-swap 512m",
		"--cpus 1", "--pull never", "--ipc none", "--ulimit nofile=256:256",
		"--ulimit nproc=128:128", "--log-driver none",
		"src=/tmp/d,dst=/aether/delivery,readonly", "src=/tmp/s,dst=/aether/check,readonly",
		"--entrypoint sh " + testImage + " /aether/check -x",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q in %s", want, args)
		}
	}
}

func TestDockerRejectsUnpinnedImage(t *testing.T) {
	_, err := Docker{Bin: "docker-not-used"}.Run(context.Background(), jobs.Check{Image: "alpine:latest", Command: []string{"true"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "pinned by digest") {
		t.Fatalf("unpinned image: %v", err)
	}
}

func TestCapWriter(t *testing.T) {
	w := &capWriter{max: 4}
	if n, err := w.Write([]byte("abcd")); n != 4 || err != nil {
		t.Fatalf("first write: %d %v", n, err)
	}
	if _, err := w.Write([]byte("e")); err == nil || !w.overflow {
		t.Fatal("overflow not recorded")
	}
}

type harness struct {
	secret []byte
	priv   ed25519.PrivateKey
	pub    ed25519.PublicKey
	srv    *httptest.Server
	client *Client
}

func newHarness(t *testing.T, exec Executor) *harness {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{secret: []byte(strings.Repeat("k", 32)), priv: priv, pub: priv.Public().(ed25519.PublicKey)}
	s := &Server{Secret: h.secret, Key: priv, Exec: exec, Now: time.Now}
	h.srv = httptest.NewServer(s.Handler())
	t.Cleanup(h.srv.Close)
	h.client = &Client{BaseURL: h.srv.URL, Secret: h.secret, Pub: h.pub, HTTP: h.srv.Client()}
	return h
}

func TestHTTPRunAndVerify(t *testing.T) {
	h := newHarness(t, Mock{})
	if err := h.client.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	check := jobs.Check{Image: testImage, Command: []string{"true"}}
	got, err := h.client.RunJob(context.Background(), "0123456789abcdef", check, []byte("PASS\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Verdict.Passed || got.Verdict.JobID != "0123456789abcdef" || got.Verdict.Image != testImage {
		t.Fatalf("%+v", got.Verdict)
	}
	if got.CheckResult().DeliveryHash != jobs.Hash([]byte("PASS\n")) {
		t.Fatal("delivery hash")
	}

	fail, err := h.client.RunJob(context.Background(), "0123456789abcdef", check, []byte("nope\n"))
	if err != nil {
		t.Fatal(err)
	}
	if fail.Verdict.Passed || fail.Verdict.ExitCode != 1 {
		t.Fatalf("failing delivery: %+v", fail.Verdict)
	}
}

func TestHTTPAuthFailure(t *testing.T) {
	h := newHarness(t, Mock{})
	h.client.Secret = []byte(strings.Repeat("z", 32))
	_, err := h.client.RunJob(context.Background(), "0123456789abcdef", jobs.Check{Image: testImage, Command: []string{"true"}}, []byte("PASS"))
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("wrong secret: %v", err)
	}

	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/run", strings.NewReader(`{}`))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no MAC: %d", res.StatusCode)
	}
}

func TestHTTPUnpinnedImage(t *testing.T) {
	h := newHarness(t, Mock{})
	_, err := h.client.RunJob(context.Background(), "0123456789abcdef", jobs.Check{Image: "python:latest", Command: []string{"true"}}, []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "pinned by digest") {
		t.Fatalf("%v", err)
	}
}

func TestHTTPTimeoutVerdict(t *testing.T) {
	h := newHarness(t, Mock{Handler: func(ctx context.Context, c jobs.Check, delivery []byte) (Result, error) {
		return Result{TimedOut: true, ExitCode: -1, OutputHash: jobs.Hash(nil), Seconds: 2}, nil
	}})
	got, err := h.client.RunJob(context.Background(), "0123456789abcdef", jobs.Check{Image: testImage, Command: []string{"sleep", "30"}, TimeoutSeconds: 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Verdict.Passed || !got.Verdict.TimedOut || got.Verdict.ExitCode != -1 {
		t.Fatalf("%+v", got.Verdict)
	}
}

func TestHTTPOversizedOutput(t *testing.T) {
	h := newHarness(t, Mock{Handler: func(ctx context.Context, c jobs.Check, delivery []byte) (Result, error) {
		return Result{}, errOutputCap
	}})
	_, err := h.client.RunJob(context.Background(), "0123456789abcdef", jobs.Check{Image: testImage, Command: []string{"true"}}, []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("oversized output should fail the run: %v", err)
	}
}

func TestHTTPBadSignatureRejected(t *testing.T) {
	h := newHarness(t, Mock{})
	// Point the client at a public key that did not sign.
	other, _, _ := ed25519.GenerateKey(nil)
	h.client.Pub = other
	_, err := h.client.RunJob(context.Background(), "0123456789abcdef", jobs.Check{Image: testImage, Command: []string{"true"}}, []byte("PASS"))
	if err == nil {
		t.Fatal("accepted a verdict signed by another key")
	}
}

func TestHTTPTamperedResponse(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	secret := []byte(strings.Repeat("k", 32))
	inner := &Server{Secret: secret, Key: priv, Exec: Mock{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/run" {
			inner.Handler().ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		inner.Handler().ServeHTTP(rec, r)
		var signed SignedVerdict
		_ = json.Unmarshal(rec.Body.Bytes(), &signed)
		signed.Verdict.Passed = !signed.Verdict.Passed
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rec.Code)
		_ = json.NewEncoder(w).Encode(signed)
	}))
	t.Cleanup(srv.Close)
	c := &Client{BaseURL: srv.URL, Secret: secret, Pub: priv.Public().(ed25519.PublicKey), HTTP: srv.Client()}
	_, err := c.RunJob(context.Background(), "0123456789abcdef", jobs.Check{Image: testImage, Command: []string{"true"}}, []byte("PASS"))
	if err == nil {
		t.Fatal("accepted a tampered verdict")
	}
}

func TestDeliveryHashMustMatch(t *testing.T) {
	h := newHarness(t, Mock{})
	body, _ := json.Marshal(Request{
		Version: RequestVersion, JobID: "0123456789abcdef",
		DeliveryHash: jobs.Hash([]byte("other")), Delivery: []byte("PASS"),
		Check: jobs.Check{Image: testImage, Command: []string{"true"}},
	})
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/run", bytes.NewReader(body))
	SignRequest(h.secret, req, body, time.Now())
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest || !bytes.Contains(b, []byte("deliveryHash")) {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
}

func TestRefuseSharedHost(t *testing.T) {
	for _, h := range []string{"aether-tokyo", "TOKYO", "aether-tokyo.local", "london", "aether-1-validator", "sync4", "aether-sync4"} {
		if err := RefuseSharedHost(h, nil); err == nil {
			t.Errorf("%q was allowed", h)
		}
	}
	if err := RefuseSharedHost("aether-jobcheck", []string{"10.0.0.8"}); err != nil {
		t.Fatal(err)
	}
	if err := RefuseSharedHost("aether-jobcheck", []string{tokyoPublicIP}); err == nil {
		t.Fatal("Tokyo's public IP was allowed")
	}
}

func TestLoadSecretMinLength(t *testing.T) {
	p := t.TempDir() + "/s"
	if err := os.WriteFile(p, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSecret(p); err == nil {
		t.Fatal("short secret accepted")
	}
}

func TestDockerReal(t *testing.T) {
	if os.Getenv("AETHER_DOCKER_TESTS") == "" {
		t.Skip("set AETHER_DOCKER_TESTS=1 to run checks in docker")
	}
	r := Docker{}
	ctx := context.Background()
	check := func(script string, timeout int) jobs.Check {
		return jobs.Check{Image: testImage, Command: []string{"sh", jobs.CheckScriptPath}, Script: script, TimeoutSeconds: timeout}
	}
	hello := check("grep -q '^hello$' "+jobs.CheckDeliveryPath+" && echo ok", 0)
	res, err := r.Run(ctx, hello, []byte("hello\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Passed || res.Output != "ok\n" || res.OutputHash != jobs.Hash([]byte("ok\n")) {
		t.Fatalf("%+v", res)
	}
	res, err = r.Run(ctx, hello, []byte("goodbye\n"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed || res.ExitCode != 1 {
		t.Fatalf("%+v", res)
	}
	res, err = r.Run(ctx, check("wget -q -T 3 -O- http://1.1.1.1 && exit 0; echo offline; exit 3", 20), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 {
		t.Fatalf("network should be denied: %+v", res)
	}
	start := time.Now()
	res, err = r.Run(ctx, check("sleep 30", 2), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed || !res.TimedOut || time.Since(start) > 20*time.Second {
		t.Fatalf("timeout: %+v after %s", res, time.Since(start))
	}

	lim := Limits{MaxOutputBytes: 64}
	flood := Docker{Limits: lim}
	_, err = flood.Run(ctx, check("dd if=/dev/zero bs=1024 count=4 2>/dev/null | tr '\\0' 'x'", 10), nil)
	if err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("oversized output: %v", err)
	}
}

// A request with a nonce gets a Version2 verdict that repeats the nonce
// and names the check's hash; one without gets the Version verdict it
// always got, byte for byte.
func TestVerdictBoundToItsRequest(t *testing.T) {
	h := newHarness(t, Mock{})
	check := jobs.Check{Image: testImage, Command: []string{"true"}, Script: "exit 0\n", TimeoutSeconds: 30}
	a, err := h.client.RunJob(context.Background(), "0123456789abcdef", check, []byte("PASS"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := h.client.RunJob(context.Background(), "0123456789abcdef", check, []byte("PASS"))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []Verdict{a.Verdict, b.Verdict} {
		if v.Version != Version2 || !ValidNonce(v.Nonce) || v.CheckHash != CheckHash(check) {
			t.Fatalf("%+v", v)
		}
	}
	if a.Verdict.Nonce == b.Verdict.Nonce || a.VerdictJSON == b.VerdictJSON {
		t.Fatal("two requests got one nonce")
	}
	// The check's hash moves with any part of the check.
	other := check
	other.Script = "exit 1\n"
	if CheckHash(other) == CheckHash(check) || !jobs.ValidHash(CheckHash(check)) {
		t.Fatal("check hash")
	}

	// No nonce: the old verdict. Its JSON has neither new field.
	post := func(req Request) SignedVerdict {
		t.Helper()
		body, _ := json.Marshal(req)
		r, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/run", bytes.NewReader(body))
		SignRequest(h.secret, r, body, time.Now())
		res, err := h.srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var s SignedVerdict
		if res.StatusCode != http.StatusOK || json.Unmarshal(raw, &s) != nil {
			t.Fatalf("HTTP %d: %s", res.StatusCode, raw)
		}
		return s
	}
	base := Request{Version: RequestVersion, JobID: "0123456789abcdef", DeliveryHash: jobs.Hash([]byte("PASS")), Delivery: []byte("PASS"), Check: check}
	old := post(base)
	if err := Verify(h.pub, old); err != nil {
		t.Fatal(err)
	}
	if old.Verdict.Version != Version || strings.Contains(old.VerdictJSON, "nonce") || strings.Contains(old.VerdictJSON, "checkHash") {
		t.Fatalf("a request without a nonce got %s", old.VerdictJSON)
	}

	// A malformed nonce is refused; a Version verdict can't carry one, and
	// a Version2 verdict can't lack one.
	bad := base
	bad.Nonce = "NOT-A-NONCE"
	body, _ := json.Marshal(bad)
	r, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/run", bytes.NewReader(body))
	SignRequest(h.secret, r, body, time.Now())
	res, err := h.srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("a malformed nonce: HTTP %d", res.StatusCode)
	}
	v1 := old.Verdict
	v1.Nonce = strings.Repeat("a", NonceLength)
	if _, err := SignVerdict(h.priv, v1, ""); err == nil {
		t.Fatal("a v1 verdict with a nonce was signed")
	}
	v2 := a.Verdict
	v2.Nonce = ""
	if _, err := SignVerdict(h.priv, v2, ""); err == nil {
		t.Fatal("a v2 verdict without a nonce was signed")
	}
}

// The client refuses a runner that answers with the old, unbound verdict.
func TestClientRefusesUnboundVerdict(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	secret := []byte(strings.Repeat("s", 32))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req Request
		_ = json.Unmarshal(body, &req)
		s, _ := SignVerdict(priv, Verdict{Version: Version, JobID: req.JobID, DeliveryHash: req.DeliveryHash, Image: req.Check.Image,
			Passed: true, OutputHash: jobs.Hash(nil), Runner: PublicKeyHex(priv)}, "")
		_ = json.NewEncoder(w).Encode(s)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Secret: secret, Pub: priv.Public().(ed25519.PublicKey), HTTP: srv.Client()}
	_, err := c.RunJob(context.Background(), "0123456789abcdef", jobs.Check{Image: testImage, Command: []string{"true"}}, []byte("PASS"))
	if err == nil || !strings.Contains(err.Error(), "bind") {
		t.Fatalf("an unbound verdict was accepted: %v", err)
	}
}
