package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"

	"github.com/whoyoujoshin/aether/jobcheck"
	"github.com/whoyoujoshin/aether/jobs"
)

// A check-runner quorum (docs/JOB-CHECK-RUNNER.md, "Quorum"): the Arbiter
// asks three isolated runners, each on its own server with its own HMAC
// secret and verdict key, and rules on a checked job only when two of
// them return matching signed verdicts for the same job, delivery hash
// and check. One runner that is down, wrong or taken over can neither
// decide a job nor stop the other two deciding it.

const (
	quorumRunners = 3
	quorumNeed    = 2
)

// checkRunner is one isolated runner as the quorum uses it. The quorum
// makes the nonce for each request and hands it down, so it can test the
// verdict's nonce itself. A *jobcheck.Client is one: its RunJobNonce
// returns only a verdict signed by the runner's pinned key that names the
// job, the delivery's hash, the check's hash, the check's image and that
// nonce.
type checkRunner interface {
	Health(ctx context.Context) error
	RunJobNonce(ctx context.Context, jobID string, check jobs.Check, delivery []byte, nonce string) (jobcheck.SignedVerdict, error)
}

// quorumMember is a runner and the public key its verdicts must carry.
type quorumMember struct {
	runner checkRunner
	pub    ed25519.PublicKey
}

func (m quorumMember) key() string { return hex.EncodeToString(m.pub) }

// checkQuorum asks every member and needs `need` matching verdicts.
type checkQuorum struct {
	members []quorumMember
	need    int
	logf    func(format string, args ...any)
}

// newCheckQuorum builds a 2-of-3 quorum. The three runners must be three:
// a URL, a secret or a key given twice would let one runner answer twice.
func newCheckQuorum(clients []*jobcheck.Client) (*checkQuorum, error) {
	if len(clients) != quorumRunners {
		return nil, fmt.Errorf("a check-runner quorum takes %d runners; got %d", quorumRunners, len(clients))
	}
	q := &checkQuorum{need: quorumNeed, logf: log.Printf}
	for i, c := range clients {
		if c == nil || len(c.Pub) != ed25519.PublicKeySize || len(c.Secret) == 0 || c.BaseURL == "" {
			return nil, fmt.Errorf("runner %d needs a URL, a secret and a public key", i+1)
		}
		for j, o := range clients[:i] {
			switch {
			case bytes.Equal(o.Pub, c.Pub):
				return nil, fmt.Errorf("runners %d and %d have the same public key: each runner signs with its own", j+1, i+1)
			case sameRunnerURL(o.BaseURL, c.BaseURL):
				return nil, fmt.Errorf("runners %d and %d have the same URL: each runner is its own server", j+1, i+1)
			case bytes.Equal(o.Secret, c.Secret):
				return nil, fmt.Errorf("runners %d and %d share an HMAC secret: each runner has its own", j+1, i+1)
			}
		}
		q.members = append(q.members, quorumMember{runner: c, pub: c.Pub})
	}
	return q, nil
}

// sameRunnerURL reports whether a and b name one server: the scheme and
// host compared without case, a trailing slash aside.
func sameRunnerURL(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimRight(strings.TrimSpace(s), "/")
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
			return u.String()
		}
		return s
	}
	return norm(a) == norm(b)
}

// CheckQuorum is the part of a ruling that shows a quorum's work: the
// pinned runner keys, the matching signed verdicts the ruling rests on,
// and any signed verdict that said otherwise. Anyone can check each
// verdict against its runner's key (jobcheck.Verify). A verdict's output
// isn't under its signature, so only the first matching verdict keeps its
// output (cut to jobcheck.MaxStoredOutput); the others carry none.
type CheckQuorum struct {
	Need     int                      `json:"need"`
	Runners  []string                 `json:"runners"`
	Verdicts []jobcheck.SignedVerdict `json:"verdicts"`
	Dissent  []jobcheck.SignedVerdict `json:"dissent,omitempty"`
}

// errQuorum is a quorum that wasn't reached: the runners disagreed, or
// fewer than two answered with a verdict that could be accepted.
type errQuorum struct {
	passed, failed, unanswered int
}

func (e *errQuorum) Error() string {
	return fmt.Sprintf("%d of %d runners passed the delivery, %d failed it and %d gave no verdict that could be accepted; %d must agree",
		e.passed, e.passed+e.failed+e.unanswered, e.failed, e.unanswered, quorumNeed)
}

// healthy counts the members answering their health check.
func (q *checkQuorum) healthy(ctx context.Context) int {
	var (
		wg sync.WaitGroup
		mu sync.Mutex
		n  int
	)
	for _, m := range q.members {
		wg.Add(1)
		go func(m quorumMember) {
			defer wg.Done()
			if m.runner.Health(ctx) == nil {
				mu.Lock()
				n++
				mu.Unlock()
			}
		}(m)
	}
	wg.Wait()
	return n
}

// accept is the quorum's own test of one member's verdict, over and above
// the client's: whatever the runner is, the verdict counted for member m
// is signed by m's key and names this job, this delivery, this check and
// the nonce the quorum made for m's request. (A jobcheck.Client has
// already tested all of it; a verdict is never counted on the client's
// word alone.)
func (q *checkQuorum) accept(m quorumMember, v jobcheck.SignedVerdict, jobID string, c jobs.Check, deliveryHash, nonce string) error {
	if err := jobcheck.Verify(m.pub, v); err != nil {
		return err
	}
	switch {
	case v.Verdict.Version != jobcheck.Version2 || !jobcheck.ValidNonce(v.Verdict.Nonce):
		return fmt.Errorf("the verdict isn't bound to a request (no nonce)")
	case v.Verdict.Nonce != nonce:
		return fmt.Errorf("the verdict's nonce isn't the one sent to this runner: a verdict from another request")
	case v.Verdict.JobID != jobID:
		return fmt.Errorf("the verdict is for job %s", v.Verdict.JobID)
	case v.Verdict.DeliveryHash != deliveryHash:
		return fmt.Errorf("the verdict is for another delivery")
	case v.Verdict.CheckHash != jobcheck.CheckHash(c):
		return fmt.Errorf("the verdict is for another check")
	case v.Verdict.Image != c.Image:
		return fmt.Errorf("the verdict is for another image")
	}
	return nil
}

// run asks every member at once, each with a fresh nonce it makes, and
// returns as soon as `need` verdicts match (pass or fail) or can no
// longer match. Two verdicts match when both are accepted for this job,
// delivery hash and check and say the same of the delivery: passed, or
// not. A verdict that says otherwise is returned as dissent when it came
// in before the quorum was reached. Anything short of a quorum is an
// *errQuorum: the caller rules nothing.
func (q *checkQuorum) run(ctx context.Context, jobID string, c jobs.Check, delivery []byte) (*CheckQuorum, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // the runners still working are let go
	deliveryHash := jobs.Hash(delivery)

	type answer struct {
		i   int
		v   jobcheck.SignedVerdict
		err error
	}
	// One fresh nonce for each member, made here and never reused.
	sent := make([]string, len(q.members))
	for i := range sent {
		n, err := jobcheck.NewNonce()
		if err != nil {
			return nil, err
		}
		sent[i] = n
	}
	answers := make(chan answer, len(q.members))
	for i, m := range q.members {
		go func(i int, m quorumMember) {
			v, err := m.runner.RunJobNonce(ctx, jobID, c, delivery, sent[i])
			if err == nil {
				err = q.accept(m, v, jobID, c, deliveryHash, sent[i])
			}
			answers <- answer{i, v, err}
		}(i, m)
	}

	verdicts := make([]*jobcheck.SignedVerdict, len(q.members))
	nonces := map[string]bool{}
	var passed, failed, unanswered int
	for left := len(q.members); left > 0; left-- {
		a := <-answers
		switch {
		case a.err == nil && nonces[a.v.Verdict.Nonce]:
			// Each member was sent its own nonce and accept compared it,
			// so this can't happen; kept as a second line.
			a.err = fmt.Errorf("the verdict repeats another runner's nonce")
			fallthrough
		case a.err != nil:
			unanswered++
			q.logf("job %s: check runner %d (%.12s…) gave no verdict: %v", jobID, a.i+1, q.members[a.i].key(), a.err)
		default:
			nonces[a.v.Verdict.Nonce] = true
			v := a.v
			verdicts[a.i] = &v
			if v.Verdict.Passed {
				passed++
			} else {
				failed++
			}
		}
		if passed >= q.need || failed >= q.need {
			break
		}
		if most := max(passed, failed); most+left-1 < q.need {
			unanswered += left - 1
			break
		}
	}
	if passed < q.need && failed < q.need {
		return nil, &errQuorum{passed: passed, failed: failed, unanswered: unanswered}
	}
	out := &CheckQuorum{Need: q.need}
	for i, m := range q.members { // in the runners' order, so the ruling is stable
		out.Runners = append(out.Runners, m.key())
		v := verdicts[i]
		switch {
		case v == nil:
		case v.Verdict.Passed == (passed >= q.need):
			kept := *v
			if len(out.Verdicts) == 0 {
				kept.Output = jobcheck.BoundOutput(kept.Output)
			} else {
				kept.Output = ""
			}
			out.Verdicts = append(out.Verdicts, kept)
		default:
			kept := *v
			kept.Output = ""
			out.Dissent = append(out.Dissent, kept)
			q.logf("job %s: check runner %d (%.12s…) disagreed with the other two (passed=%v)", jobID, i+1, m.key(), v.Verdict.Passed)
		}
	}
	return out, nil
}
