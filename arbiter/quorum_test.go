package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whoyoujoshin/aether/jobcheck"
	"github.com/whoyoujoshin/aether/jobs"
)

// The 2-of-3 check-runner quorum (quorum.go, docs/JOB-CHECK-RUNNER.md):
// real jobcheck servers and clients over HTTP, with runners that agree,
// disagree, are down, forge a signature, replay a verdict, or answer for
// another delivery, job or check.

var (
	execPass = jobcheck.Mock{Handler: func(context.Context, jobs.Check, []byte) (jobcheck.Result, error) {
		return jobcheck.Result{Passed: true, OutputHash: jobs.Hash([]byte("ok")), Output: "ok", OutputBytes: 2}, nil
	}}
	execFail = jobcheck.Mock{Handler: func(context.Context, jobs.Check, []byte) (jobcheck.Result, error) {
		return jobcheck.Result{Passed: false, ExitCode: 1, OutputHash: jobs.Hash(nil)}, nil
	}}
)

// slow is exec, answering after d.
func slow(d time.Duration, exec jobcheck.Mock) jobcheck.Mock {
	return jobcheck.Mock{Handler: func(ctx context.Context, c jobs.Check, delivery []byte) (jobcheck.Result, error) {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return jobcheck.Result{}, ctx.Err()
		}
		return exec.Handler(ctx, c, delivery)
	}}
}

// runnerN is a real runner with its own key and its own secret.
func runnerN(t *testing.T, n int, exec jobcheck.Executor) *jobcheck.Client {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte(strings.Repeat(fmt.Sprint(n), 32))
	srv := httptest.NewServer((&jobcheck.Server{Secret: secret, Key: priv, Exec: exec}).Handler())
	t.Cleanup(srv.Close)
	return &jobcheck.Client{BaseURL: srv.URL, Secret: secret, Pub: priv.Public().(ed25519.PublicKey), HTTP: srv.Client()}
}

// downN is a runner nobody answers for.
func downN(t *testing.T, n int) *jobcheck.Client {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &jobcheck.Client{BaseURL: fmt.Sprintf("http://127.0.0.1:%d", n), Secret: []byte(strings.Repeat(fmt.Sprint(n), 32)), Pub: pub}
}

// rogueN is a runner whose answers the test writes. pinned is the key the
// Arbiter pins for it; answer gets the request and returns what to send.
func rogueN(t *testing.T, n int, pinned ed25519.PublicKey, answer func(req jobcheck.Request) jobcheck.SignedVerdict) *jobcheck.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req jobcheck.Request
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(answer(req))
	}))
	t.Cleanup(srv.Close)
	return &jobcheck.Client{BaseURL: srv.URL, Secret: []byte(strings.Repeat(fmt.Sprint(n), 32)), Pub: pinned, HTTP: srv.Client()}
}

// passFor is a passing verdict for req as an honest runner would sign it,
// changed by edit before it is signed with priv.
func passFor(t *testing.T, priv ed25519.PrivateKey, req jobcheck.Request, edit func(*jobcheck.Verdict)) jobcheck.SignedVerdict {
	t.Helper()
	v := jobcheck.Verdict{
		Version: jobcheck.Version2, JobID: req.JobID, DeliveryHash: req.DeliveryHash, Image: req.Check.Image,
		Passed: true, OutputHash: jobs.Hash(nil), Runner: jobcheck.PublicKeyHex(priv),
		CheckHash: jobcheck.CheckHash(req.Check), Nonce: req.Nonce,
	}
	if edit != nil {
		edit(&v)
	}
	signed, err := jobcheck.SignVerdict(priv, v, "")
	if err != nil {
		t.Error(err)
	}
	return signed
}

func quorumWorld(t *testing.T, clients ...*jobcheck.Client) *world {
	t.Helper()
	w := newWorld(t, checkedSpec(), true)
	q, err := newCheckQuorum(clients)
	if err != nil {
		t.Fatal(err)
	}
	q.logf = t.Logf
	w.svc.quorum = q
	return w
}

// noQuorumRuling asserts that the request ended check_quorum_failed and that
// nothing was stored or sent.
func noQuorumRuling(t *testing.T, w *world) {
	t.Helper()
	_, err := w.svc.rule(context.Background(), jobID)
	if code := refusalCode(t, err); code != "check_quorum_failed" {
		t.Fatalf("refused %s (%v), want check_quorum_failed", code, err)
	}
	if len(w.chain.sends) != 0 {
		t.Fatalf("a settlement was sent without a quorum: %+v", w.chain.sends)
	}
	if w.svc.store.forJob(jobID) != nil {
		t.Fatal("a ruling was stored without a quorum")
	}
	if w.judge.calls != 0 {
		t.Fatal("a checked job asked the model")
	}
}

// checkQuorumOf asserts the ruling's quorum: n matching verdicts, each
// signed by a different pinned runner for this job, delivery and check,
// each with its own nonce.
func checkQuorumOf(t *testing.T, w *world, r *Ruling, n int, passed bool) {
	t.Helper()
	q := r.CheckQuorum
	if q == nil || r.CheckAttestation != nil {
		t.Fatalf("ruling's quorum %+v, attestation %+v", q, r.CheckAttestation)
	}
	if q.Need != 2 || len(q.Runners) != 3 || len(q.Verdicts) != n {
		t.Fatalf("need %d, %d runners, %d verdicts; want 2, 3, %d", q.Need, len(q.Runners), len(q.Verdicts), n)
	}
	pinned := map[string]ed25519.PublicKey{}
	for _, m := range w.svc.quorum.members {
		pinned[m.key()] = m.pub
	}
	seenRunner, seenNonce := map[string]bool{}, map[string]bool{}
	check := *checkedSpec().Check
	for _, v := range q.Verdicts {
		pub, ok := pinned[v.Verdict.Runner]
		if !ok {
			t.Fatalf("verdict from a runner that isn't pinned: %s", v.Verdict.Runner)
		}
		if err := jobcheck.Verify(pub, v); err != nil {
			t.Fatal(err)
		}
		if seenRunner[v.Verdict.Runner] || seenNonce[v.Verdict.Nonce] {
			t.Fatal("one runner or one nonce counted twice")
		}
		seenRunner[v.Verdict.Runner], seenNonce[v.Verdict.Nonce] = true, true
		if v.Verdict.JobID != jobID || v.Verdict.DeliveryHash != r.DeliveryHash || v.Verdict.CheckHash != jobcheck.CheckHash(check) || v.Verdict.Passed != passed {
			t.Fatalf("verdict %+v", v.Verdict)
		}
	}
	if r.Check == nil || r.Check.Passed != passed || r.Method != methodCheck {
		t.Fatalf("ruling %+v", r)
	}
}

func TestQuorumThreeAgreeRelease(t *testing.T) {
	w := quorumWorld(t, runnerN(t, 1, execPass), runnerN(t, 2, execPass), runnerN(t, 3, execPass))
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ruling.Verdict != verdictRelease {
		t.Fatalf("%+v", rec.ruling)
	}
	if n := len(rec.ruling.CheckQuorum.Verdicts); n < 2 || n > 3 {
		t.Fatalf("%d verdicts", n)
	}
	checkQuorumOf(t, w, &rec.ruling, len(rec.ruling.CheckQuorum.Verdicts), true)
	if len(w.chain.sends) != 1 || !w.chain.sends[0].release || w.judge.calls != 0 {
		t.Fatalf("sent %+v", w.chain.sends)
	}
	// The stored ruling carries the quorum: it reads back the same.
	var back Ruling
	if err := json.Unmarshal([]byte(rec.Doc), &back); err != nil || back.CheckQuorum == nil || len(back.CheckQuorum.Verdicts) != len(rec.ruling.CheckQuorum.Verdicts) {
		t.Fatalf("stored ruling: %v %+v", err, back.CheckQuorum)
	}
}

func TestQuorumThreeAgreeRefund(t *testing.T) {
	w := quorumWorld(t, runnerN(t, 1, execFail), runnerN(t, 2, execFail), runnerN(t, 3, execFail))
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ruling.Verdict != verdictRefund {
		t.Fatalf("%+v", rec.ruling)
	}
	checkQuorumOf(t, w, &rec.ruling, len(rec.ruling.CheckQuorum.Verdicts), false)
	if len(w.chain.sends) != 1 || w.chain.sends[0].release {
		t.Fatalf("sent %+v", w.chain.sends)
	}
}

func TestQuorumOneRunnerDown(t *testing.T) {
	for _, down := range []int{0, 1, 2} {
		clients := []*jobcheck.Client{runnerN(t, 1, execPass), runnerN(t, 2, execPass), runnerN(t, 3, execPass)}
		clients[down] = downN(t, down+1)
		w := quorumWorld(t, clients...)
		rec, err := w.svc.rule(context.Background(), jobID)
		if err != nil {
			t.Fatalf("runner %d down: %v", down+1, err)
		}
		if rec.ruling.Verdict != verdictRelease {
			t.Fatalf("%+v", rec.ruling)
		}
		checkQuorumOf(t, w, &rec.ruling, 2, true)
	}
}

// Two agree and the third says otherwise: the two decide, and the ruling
// keeps the third's signed verdict as dissent.
func TestQuorumTwoAgreeOneDissents(t *testing.T) {
	w := quorumWorld(t, runnerN(t, 1, slow(150*time.Millisecond, execPass)), runnerN(t, 2, execFail), runnerN(t, 3, slow(150*time.Millisecond, execPass)))
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ruling.Verdict != verdictRelease {
		t.Fatalf("%+v", rec.ruling)
	}
	checkQuorumOf(t, w, &rec.ruling, 2, true)
	d := rec.ruling.CheckQuorum.Dissent
	if len(d) != 1 || d[0].Verdict.Passed || d[0].Verdict.Runner != w.svc.quorum.members[1].key() {
		t.Fatalf("dissent %+v", d)
	}
	if err := jobcheck.Verify(w.svc.quorum.members[1].pub, d[0]); err != nil {
		t.Fatal(err)
	}

	// And the other way: one passing runner can't release against two.
	w = quorumWorld(t, runnerN(t, 1, execFail), runnerN(t, 2, execPass), runnerN(t, 3, execFail))
	rec, err = w.svc.rule(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ruling.Verdict != verdictRefund || len(w.chain.sends) != 1 || w.chain.sends[0].release {
		t.Fatalf("%+v, sent %+v", rec.ruling, w.chain.sends)
	}
}

func TestQuorumDisagreementRulesNothing(t *testing.T) {
	// One says pass, one says fail, one is down: no two match.
	noQuorumRuling(t, quorumWorld(t, runnerN(t, 1, execPass), runnerN(t, 2, execFail), downN(t, 3)))
}

func TestQuorumFewerThanTwoAnswers(t *testing.T) {
	t.Run("two down", func(t *testing.T) {
		noQuorumRuling(t, quorumWorld(t, runnerN(t, 1, execPass), downN(t, 2), downN(t, 3)))
	})
	t.Run("all down", func(t *testing.T) {
		noQuorumRuling(t, quorumWorld(t, downN(t, 1), downN(t, 2), downN(t, 3)))
	})
	t.Run("one runs, two can't finish the check", func(t *testing.T) {
		broken := jobcheck.Mock{Handler: func(context.Context, jobs.Check, []byte) (jobcheck.Result, error) {
			return jobcheck.Result{}, fmt.Errorf("pull failed")
		}}
		noQuorumRuling(t, quorumWorld(t, runnerN(t, 1, execPass), runnerN(t, 2, broken), runnerN(t, 3, broken)))
	})
}

// A verdict signed by a key other than the one pinned for its runner
// doesn't count, however right it looks.
func TestQuorumForgedSignature(t *testing.T) {
	pinned, _, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	forger := func(req jobcheck.Request) jobcheck.SignedVerdict {
		return passFor(t, other, req, func(v *jobcheck.Verdict) { v.Runner = jobcheck.PublicKeyHex(other) })
	}
	t.Run("forger and one honest runner", func(t *testing.T) {
		noQuorumRuling(t, quorumWorld(t, runnerN(t, 1, execPass), rogueN(t, 2, pinned, forger), downN(t, 3)))
	})
	t.Run("the forger claims the pinned key", func(t *testing.T) {
		claims := func(req jobcheck.Request) jobcheck.SignedVerdict {
			s := passFor(t, other, req, nil)
			s.Verdict.Runner = jobcheck.PublicKeyHex(ed25519.PrivateKey(append(make([]byte, 32), pinned...)))
			b, _ := jobcheck.EncodeVerdict(s.Verdict)
			s.VerdictJSON = string(b) // the signature no longer covers these bytes
			return s
		}
		noQuorumRuling(t, quorumWorld(t, runnerN(t, 1, execPass), rogueN(t, 2, pinned, claims), downN(t, 3)))
	})
	t.Run("a signed verdict with its pass flipped", func(t *testing.T) {
		_, priv, _ := ed25519.GenerateKey(nil)
		flipped := func(req jobcheck.Request) jobcheck.SignedVerdict {
			s := passFor(t, priv, req, func(v *jobcheck.Verdict) { v.Passed, v.ExitCode = false, 1 })
			s.Verdict.Passed, s.Verdict.ExitCode = true, 0 // the fields say pass, the signed bytes say fail
			return s
		}
		noQuorumRuling(t, quorumWorld(t, runnerN(t, 1, execPass), rogueN(t, 2, priv.Public().(ed25519.PublicKey), flipped), downN(t, 3)))
	})
	t.Run("forger beside two honest runners", func(t *testing.T) {
		w := quorumWorld(t, runnerN(t, 1, execFail), rogueN(t, 2, pinned, forger), runnerN(t, 3, execFail))
		rec, err := w.svc.rule(context.Background(), jobID)
		if err != nil {
			t.Fatal(err)
		}
		if rec.ruling.Verdict != verdictRefund {
			t.Fatalf("%+v", rec.ruling)
		}
		checkQuorumOf(t, w, &rec.ruling, 2, false)
		if len(rec.ruling.CheckQuorum.Dissent) != 0 {
			t.Fatal("a forged verdict was kept as dissent")
		}
	})
}

// A runner that answers with a verdict it signed for an earlier request
// (same job, same delivery, same check, its own key) is refused: the
// nonce isn't this request's.
func TestQuorumReplayedVerdict(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	var (
		mu    sync.Mutex
		first *jobcheck.SignedVerdict
		asked int
	)
	replayer := rogueN(t, 2, priv.Public().(ed25519.PublicKey), func(req jobcheck.Request) jobcheck.SignedVerdict {
		mu.Lock()
		defer mu.Unlock()
		asked++
		if first == nil {
			s := passFor(t, priv, req, nil)
			first = &s
		}
		return *first
	})
	check, delivery := *checkedSpec().Check, []byte("the work")

	// The first request's verdict is good: it answers that request.
	if _, err := replayer.RunJob(context.Background(), jobID, check, delivery); err != nil {
		t.Fatal(err)
	}
	// The same bytes again answer no later request.
	if _, err := replayer.RunJob(context.Background(), jobID, check, delivery); err == nil || !strings.Contains(err.Error(), "nonce") {
		t.Fatalf("a replayed verdict was accepted: %v", err)
	}

	w := quorumWorld(t, runnerN(t, 1, execPass), replayer, downN(t, 3))
	noQuorumRuling(t, w)
	if asked != 3 {
		t.Fatalf("the replaying runner was asked %d times", asked)
	}
	// With two honest runners the replay changes nothing.
	w = quorumWorld(t, runnerN(t, 1, execFail), replayer, runnerN(t, 3, execFail))
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil || rec.ruling.Verdict != verdictRefund {
		t.Fatalf("%v %+v", err, rec)
	}
	checkQuorumOf(t, w, &rec.ruling, 2, false)
}

// A verdict the runner really signed, with this request's nonce, but for
// another delivery, another job, another check or another image, is
// refused.
func TestQuorumVerdictForSomethingElse(t *testing.T) {
	cases := map[string]func(*jobcheck.Verdict){
		"another delivery": func(v *jobcheck.Verdict) { v.DeliveryHash = jobs.Hash([]byte("some other work")) },
		"another job":      func(v *jobcheck.Verdict) { v.JobID = "fedcba9876543210" },
		"another check":    func(v *jobcheck.Verdict) { v.CheckHash = jobs.Hash([]byte("some other check")) },
		"another image":    func(v *jobcheck.Verdict) { v.Image = "docker.io/library/alpine@sha256:" + strings.Repeat("b", 64) },
		"no nonce": func(v *jobcheck.Verdict) {
			v.Version, v.CheckHash, v.Nonce = jobcheck.Version, "", ""
		},
		"another nonce": func(v *jobcheck.Verdict) { v.Nonce = strings.Repeat("0", jobcheck.NonceLength) },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			_, priv, _ := ed25519.GenerateKey(nil)
			rogue := rogueN(t, 2, priv.Public().(ed25519.PublicKey), func(req jobcheck.Request) jobcheck.SignedVerdict {
				return passFor(t, priv, req, edit)
			})
			noQuorumRuling(t, quorumWorld(t, runnerN(t, 1, execPass), rogue, downN(t, 3)))
		})
	}
}

// stubRunner is a checkRunner that isn't a jobcheck.Client: it returns
// whatever it was given, checked by nobody.
type stubRunner struct {
	answer func(jobID string, c jobs.Check, delivery []byte, nonce string) (jobcheck.SignedVerdict, error)
	health error
}

func (f stubRunner) Health(context.Context) error { return f.health }
func (f stubRunner) RunJobNonce(_ context.Context, jobID string, c jobs.Check, delivery []byte, nonce string) (jobcheck.SignedVerdict, error) {
	return f.answer(jobID, c, delivery, nonce)
}

// The quorum tests every verdict itself, the nonce included: it makes
// each request's nonce and takes nothing on a runner client's word.
func TestQuorumChecksVerdictsItself(t *testing.T) {
	check, delivery := *checkedSpec().Check, []byte("the work")
	var keys [3]ed25519.PrivateKey
	for i := range keys {
		_, keys[i], _ = ed25519.GenerateKey(nil)
	}
	// honest signs with key i for the nonce it was sent; edit changes the
	// verdict, nonce (if set) answers with that nonce instead.
	honest := func(i int, nonce string, edit func(*jobcheck.Verdict)) stubRunner {
		return stubRunner{answer: func(id string, c jobs.Check, d []byte, sent string) (jobcheck.SignedVerdict, error) {
			if nonce != "" {
				sent = nonce
			}
			req := jobcheck.Request{JobID: id, DeliveryHash: jobs.Hash(d), Check: c, Nonce: sent}
			return passFor(t, keys[i], req, edit), nil
		}}
	}
	down := stubRunner{answer: func(string, jobs.Check, []byte, string) (jobcheck.SignedVerdict, error) {
		return jobcheck.SignedVerdict{}, fmt.Errorf("down")
	}}
	build := func(rs ...checkRunner) *checkQuorum {
		q := &checkQuorum{need: quorumNeed, logf: t.Logf}
		for i, r := range rs {
			q.members = append(q.members, quorumMember{runner: r, pub: keys[i].Public().(ed25519.PublicKey)})
		}
		return q
	}
	old := strings.Repeat("1", jobcheck.NonceLength)

	got, err := build(honest(0, "", nil), honest(1, "", nil), down).run(context.Background(), jobID, check, delivery)
	if err != nil || len(got.Verdicts) != 2 {
		t.Fatalf("two good verdicts: %v %+v", err, got)
	}
	if a, b := got.Verdicts[0].Verdict.Nonce, got.Verdicts[1].Verdict.Nonce; a == b || !jobcheck.ValidNonce(a) || !jobcheck.ValidNonce(b) {
		t.Fatalf("each runner is sent its own fresh nonce: %q %q", a, b)
	}
	for name, q := range map[string]*checkQuorum{
		// A well-formed nonce that isn't the one the quorum sent: a
		// verdict kept from another request.
		"a nonce that wasn't sent": build(honest(0, "", nil), honest(1, old, nil), down),
		"another delivery":         build(honest(0, "", nil), honest(1, "", func(v *jobcheck.Verdict) { v.DeliveryHash = jobs.Hash([]byte("x")) }), down),
		"another check":            build(honest(0, "", nil), honest(1, "", func(v *jobcheck.Verdict) { v.CheckHash = jobs.Hash([]byte("x")) }), down),
		"another job":              build(honest(0, "", nil), honest(1, "", func(v *jobcheck.Verdict) { v.JobID = "fedcba9876543210" }), down),
		// Runner 2's slot answers with a verdict signed by runner 1's key.
		"another runner's verdict": build(honest(0, "", nil), honest(0, "", nil), down),
	} {
		got, err := q.run(context.Background(), jobID, check, delivery)
		var short *errQuorum
		if got != nil || !asErrQuorum(err, &short) || short.passed > 1 || short.failed != 0 || short.unanswered < 2 {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
	}
}

// A verdict's output isn't signed: the ruling keeps it from the first
// matching verdict only, cut to size, and from no dissenting one.
func TestQuorumKeepsOneBoundedOutput(t *testing.T) {
	check, delivery := *checkedSpec().Check, []byte("the work")
	var keys [3]ed25519.PrivateKey
	for i := range keys {
		_, keys[i], _ = ed25519.GenerateKey(nil)
	}
	huge := strings.Repeat("x", 3*jobcheck.MaxStoredOutput)
	member := func(i int, pass bool) stubRunner {
		return stubRunner{answer: func(id string, c jobs.Check, d []byte, sent string) (jobcheck.SignedVerdict, error) {
			if i == 2 {
				time.Sleep(30 * time.Millisecond) // so the dissent is in before the quorum
			}
			req := jobcheck.Request{JobID: id, DeliveryHash: jobs.Hash(d), Check: c, Nonce: sent}
			v := passFor(t, keys[i], req, func(v *jobcheck.Verdict) {
				if !pass {
					v.Passed, v.ExitCode = false, 1
				}
			})
			v.Output = huge // swapped in after signing: Verify still passes
			return v, nil
		}}
	}
	q := &checkQuorum{need: quorumNeed, logf: t.Logf}
	for i, r := range []checkRunner{member(0, true), member(1, false), member(2, true)} {
		q.members = append(q.members, quorumMember{runner: r, pub: keys[i].Public().(ed25519.PublicKey)})
	}
	// Collect all three answers: the dissent is recorded only if it came
	// in before the quorum, so run until it did.
	var got *CheckQuorum
	for try := 0; try < 200 && (got == nil || len(got.Dissent) == 0); try++ {
		var err error
		if got, err = q.run(context.Background(), jobID, check, delivery); err != nil {
			t.Fatal(err)
		}
	}
	if len(got.Verdicts) != 2 || len(got.Dissent) != 1 {
		t.Fatalf("want two matching and one dissent: %+v", got)
	}
	if n := len(got.Verdicts[0].Output); n == 0 || n > jobcheck.MaxStoredOutput {
		t.Fatalf("the first matching verdict keeps a bounded output, got %d bytes", n)
	}
	if got.Verdicts[1].Output != "" || got.Dissent[0].Output != "" {
		t.Fatal("only the first matching verdict keeps its output")
	}
	for _, v := range append(got.Verdicts, got.Dissent...) {
		if err := jobcheck.Verify(ed25519.PublicKey(mustHex(t, v.Verdict.Runner)), v); err != nil {
			t.Fatalf("a stored verdict still verifies: %v", err)
		}
	}
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func asErrQuorum(err error, target **errQuorum) bool {
	e, ok := err.(*errQuorum)
	*target = e
	return ok
}

// /check (the dry run) says before a payment whether a quorum could form.
func TestQuorumPrecheck(t *testing.T) {
	w := quorumWorld(t, runnerN(t, 1, execPass), downN(t, 2), runnerN(t, 3, execPass))
	r, err := w.svc.precheck(context.Background(), jobID)
	if err != nil || r != methodCheck {
		t.Fatalf("two of three up: %v %+v", err, r)
	}
	w = quorumWorld(t, runnerN(t, 1, execPass), downN(t, 2), downN(t, 3))
	if _, err := w.svc.precheck(context.Background(), jobID); refusalCode(t, err) != "check_quorum_failed" {
		t.Fatal(err)
	}
	if len(w.chain.sends) != 0 || w.svc.store.forJob(jobID) != nil {
		t.Fatal("a dry run ruled")
	}
}

// Three runners are three: one URL, key or secret given twice is refused
// at start, since it would let one runner answer twice.
func TestQuorumNeedsThreeDifferentRunners(t *testing.T) {
	a, b, c := runnerN(t, 1, execPass), runnerN(t, 2, execPass), runnerN(t, 3, execPass)
	if _, err := newCheckQuorum([]*jobcheck.Client{a, b, c}); err != nil {
		t.Fatal(err)
	}
	if _, err := newCheckQuorum([]*jobcheck.Client{a, b}); err == nil {
		t.Fatal("two runners made a quorum")
	}
	sameKey := *c
	sameKey.Pub = a.Pub
	sameURL := *c
	sameURL.BaseURL = a.BaseURL + "/"
	sameSecret := *c
	sameSecret.Secret = b.Secret
	sameHost := *c
	sameHost.BaseURL = strings.Replace(a.BaseURL, "http://", "HTTP://", 1)
	if !sameRunnerURL("https://host.example:8503", "https://HOST.example:8503/") || sameRunnerURL("https://a.example:8503", "https://a.example:8504") {
		t.Fatal("sameRunnerURL")
	}
	for name, third := range map[string]*jobcheck.Client{"key": &sameKey, "URL": &sameURL, "URL in another case": &sameHost, "secret": &sameSecret} {
		if _, err := newCheckQuorum([]*jobcheck.Client{a, b, third}); err == nil {
			t.Fatalf("a quorum with one %s twice was accepted", name)
		}
	}
}

func TestCheckRunnerFlags(t *testing.T) {
	dir := t.TempDir()
	var files, pubs []string
	for i := 1; i <= 3; i++ {
		f := filepath.Join(dir, fmt.Sprintf("jobcheck-hmac-%d", i))
		if err := os.WriteFile(f, []byte(strings.Repeat(fmt.Sprint(i), 40)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		pub, _, _ := ed25519.GenerateKey(nil)
		files, pubs = append(files, f), append(pubs, jobcheck.PublicKeyHex(ed25519.PrivateKey(append(make([]byte, 32), pub...))))
	}
	if err := os.WriteFile(filepath.Join(dir, "jobcheck-hmac"), []byte(strings.Repeat("s", 40)), 0o600); err != nil {
		t.Fatal(err)
	}
	urls := "https://r1.example:8503, https://r2.example:8503,https://r3.example:8503"

	// One runner, as before this change: flags, or the credential.
	one, err := checkRunnerClients("https://r1.example:8503", files[0], pubs[0], "")
	if err != nil || len(one) != 1 || one[0].BaseURL != "https://r1.example:8503" {
		t.Fatalf("%v %+v", err, one)
	}
	if one, err = checkRunnerClients("https://r1.example:8503", "", pubs[0], dir); err != nil || len(one) != 1 || string(one[0].Secret) != strings.Repeat("s", 40) {
		t.Fatalf("one runner by credential: %v", err)
	}
	// Three, by flags and by credentials jobcheck-hmac-1..3.
	for _, secrets := range []string{strings.Join(files, ","), ""} {
		three, err := checkRunnerClients(urls, secrets, strings.Join(pubs, ","), dir)
		if err != nil || len(three) != 3 {
			t.Fatalf("%v %+v", err, three)
		}
		for i, c := range three {
			if c.BaseURL != fmt.Sprintf("https://r%d.example:8503", i+1) || string(c.Secret) != strings.Repeat(fmt.Sprint(i+1), 40) || jobcheck.PublicKeyHex(ed25519.PrivateKey(append(make([]byte, 32), c.Pub...))) != pubs[i] {
				t.Fatalf("runner %d: %+v", i+1, c.BaseURL)
			}
		}
		if _, err := newCheckQuorum(three); err != nil {
			t.Fatal(err)
		}
	}
	for name, args := range map[string][3]string{
		"no runner":            {"", files[0], pubs[0]},
		"two runners":          {"https://a,https://b", files[0] + "," + files[1], pubs[0] + "," + pubs[1]},
		"four runners":         {urls + ",https://r4", strings.Join(files, ","), strings.Join(pubs, ",")},
		"three URLs, one key":  {urls, strings.Join(files, ","), pubs[0]},
		"three URLs, two keys": {urls, strings.Join(files, ","), pubs[0] + "," + pubs[1]},
		"a secret missing":     {urls, files[0] + "," + files[1], strings.Join(pubs, ",")},
		"a bad key":            {urls, strings.Join(files, ","), pubs[0] + "," + pubs[1] + ",zz"},
		// An empty field would shift the values after it onto the wrong
		// runner: refused, not dropped.
		"an empty key":     {urls, strings.Join(files, ","), pubs[0] + ",," + pubs[1] + "," + pubs[2]},
		"an empty URL":     {"https://r1.example:8503,,https://r2.example:8503,https://r3.example:8503", strings.Join(files, ","), strings.Join(pubs, ",")},
		"an empty secret":  {urls, files[0] + ",," + files[1] + "," + files[2], strings.Join(pubs, ",")},
		"a trailing comma": {urls + ",", strings.Join(files, ","), strings.Join(pubs, ",")},
	} {
		if _, err := checkRunnerClients(args[0], args[1], args[2], ""); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}
