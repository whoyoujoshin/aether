package jobcheck

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
)

// Client calls a jobcheckd over HTTP. It implements the Arbiter's
// checked-job runner: every successful call returns a verified verdict.
type Client struct {
	BaseURL string
	Secret  []byte
	Pub     ed25519.PublicKey
	HTTP    *http.Client
	Now     func() time.Time
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 12 * time.Minute} // pull + max check timeout
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) url(path string) string {
	return strings.TrimRight(c.BaseURL, "/") + path
}

// Health reports whether the runner answers GET /healthz.
func (c *Client) Health(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/healthz"), nil)
	if err != nil {
		return err
	}
	res, err := c.http().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("runner healthz: HTTP %d", res.StatusCode)
	}
	return nil
}

// NewNonce is a fresh random nonce for one request.
func NewNonce() (string, error) {
	var b [NonceLength / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// RunJob asks the runner to execute check on delivery for jobID and
// returns the verified signed verdict. Any failure is an error: the
// caller must not invent a pass or a fail.
//
// Every call makes a fresh nonce, and the verdict is accepted only if it
// is signed by the pinned key and names this job, this delivery's hash,
// this check's hash, the check's image and that nonce. So a verdict the
// runner (or anyone on the path) kept from an earlier request, or one
// made for another job, delivery or check, is refused.
func (c *Client) RunJob(ctx context.Context, jobID string, check jobs.Check, delivery []byte) (SignedVerdict, error) {
	nonce, err := NewNonce()
	if err != nil {
		return SignedVerdict{}, err
	}
	return c.RunJobNonce(ctx, jobID, check, delivery, nonce)
}

// RunJobNonce is RunJob with a nonce the caller made, so that the caller
// can test the verdict's nonce itself. The nonce must be fresh: one
// request, one nonce.
func (c *Client) RunJobNonce(ctx context.Context, jobID string, check jobs.Check, delivery []byte, nonce string) (SignedVerdict, error) {
	if err := check.Validate(); err != nil {
		return SignedVerdict{}, err
	}
	if !ValidNonce(nonce) {
		return SignedVerdict{}, fmt.Errorf("a nonce is %d lowercase hex digits", NonceLength)
	}
	body, err := json.Marshal(Request{
		Version:      RequestVersion,
		JobID:        jobID,
		DeliveryHash: jobs.Hash(delivery),
		Delivery:     delivery,
		Check:        check,
		Nonce:        nonce,
	})
	if err != nil {
		return SignedVerdict{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/v1/run"), bytes.NewReader(body))
	if err != nil {
		return SignedVerdict{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	SignRequest(c.Secret, req, body, c.now())
	res, err := c.http().Do(req)
	if err != nil {
		return SignedVerdict{}, fmt.Errorf("runner unreachable: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxRequestBytes+1))
	if err != nil {
		return SignedVerdict{}, err
	}
	if res.StatusCode != http.StatusOK {
		return SignedVerdict{}, fmt.Errorf("runner answered HTTP %d: %s", res.StatusCode, tailBytes(raw, 512))
	}
	var signed SignedVerdict
	if err := json.Unmarshal(raw, &signed); err != nil {
		return SignedVerdict{}, fmt.Errorf("runner returned malformed JSON: %w", err)
	}
	if err := Verify(c.Pub, signed); err != nil {
		return SignedVerdict{}, err
	}
	if signed.Verdict.JobID != jobID {
		return SignedVerdict{}, fmt.Errorf("verdict jobId %s, want %s", signed.Verdict.JobID, jobID)
	}
	if signed.Verdict.DeliveryHash != jobs.Hash(delivery) {
		return SignedVerdict{}, fmt.Errorf("verdict deliveryHash does not match the delivery")
	}
	if signed.Verdict.Image != check.Image {
		return SignedVerdict{}, fmt.Errorf("verdict image %s, want %s", signed.Verdict.Image, check.Image)
	}
	if signed.Verdict.Version != Version2 {
		return SignedVerdict{}, fmt.Errorf("verdict version %s, want %s: the runner didn't bind its verdict to this request (an older jobcheckd?)", signed.Verdict.Version, Version2)
	}
	if signed.Verdict.CheckHash != CheckHash(check) {
		return SignedVerdict{}, fmt.Errorf("verdict checkHash does not match the job's check")
	}
	if signed.Verdict.Nonce != nonce {
		return SignedVerdict{}, fmt.Errorf("verdict nonce is not this request's: a verdict from another request")
	}
	// The output isn't under the signature: keep no more of it than a
	// runner sends.
	signed.Output = BoundOutput(signed.Output)
	return signed, nil
}
