package jobcheck

import (
	"encoding/json"
	"fmt"

	"github.com/whoyoujoshin/aether/jobs"
)

const (
	// Version is the signed verdict's version string.
	Version = "jobcheck:v1"
	// RequestVersion is the run request's version string.
	RequestVersion = "jobcheck-run:v1"

	headerTime = "X-Aether-Jobcheck-Time"
	headerMAC  = "X-Aether-Jobcheck-Mac"
)

// Request is what the Arbiter (or any caller holding the shared secret)
// sends to POST /v1/run. Delivery is the raw bytes, base64 in JSON.
type Request struct {
	Version      string     `json:"version"`
	JobID        string     `json:"jobId"`
	DeliveryHash string     `json:"deliveryHash"`
	Delivery     []byte     `json:"delivery"`
	Check        jobs.Check `json:"check"`
}

// Verdict is the structured result the runner signs. Field order is the
// encoding order: encoding/json writes struct fields in declaration
// order, so two encodings of the same values are identical.
type Verdict struct {
	Version      string  `json:"version"`
	JobID        string  `json:"jobId"`
	DeliveryHash string  `json:"deliveryHash"`
	Image        string  `json:"image"`
	Passed       bool    `json:"passed"`
	ExitCode     int     `json:"exitCode"`
	TimedOut     bool    `json:"timedOut"`
	OutputHash   string  `json:"outputHash"`
	OutputBytes  int     `json:"outputBytes"`
	Seconds      float64 `json:"seconds"`
	Runner       string  `json:"runner"`
}

// SignedVerdict is a verdict, the exact bytes that were signed, and the
// Ed25519 signature. Output is the bounded tail of stdout and stderr for
// the Arbiter's ruling; it is not part of the signed bytes (the hash is).
type SignedVerdict struct {
	Verdict     Verdict `json:"verdict"`
	VerdictJSON string  `json:"verdictJson"`
	Signature   string  `json:"signature"`
	Output      string  `json:"output,omitempty"`
}

// Result is what an executor found. It is turned into a Verdict by the server.
type Result struct {
	Passed      bool
	ExitCode    int
	TimedOut    bool
	OutputHash  string
	Output      string
	OutputBytes int
	Seconds     float64
}

func (r Request) validate(maxDelivery int) error {
	switch {
	case r.Version != "" && r.Version != RequestVersion:
		return fmt.Errorf("request version %q, want %s", r.Version, RequestVersion)
	case !jobs.ValidID(r.JobID):
		return fmt.Errorf("jobId is the job's %d hex digits", jobs.IDLength)
	case !jobs.ValidHash(r.DeliveryHash):
		return fmt.Errorf("deliveryHash is a lowercase hex sha256")
	case jobs.Hash(r.Delivery) != r.DeliveryHash:
		return fmt.Errorf("delivery does not hash to deliveryHash")
	case len(r.Delivery) > maxDelivery:
		return fmt.Errorf("delivery is %d bytes; at most %d", len(r.Delivery), maxDelivery)
	}
	if err := r.Check.Validate(); err != nil {
		return err
	}
	if !jobs.ValidImage(r.Check.Image) {
		return fmt.Errorf("check image %q must be pinned by digest: name@sha256:<64 hex>", r.Check.Image)
	}
	return nil
}

func (v Verdict) validate() error {
	switch {
	case v.Version != Version:
		return fmt.Errorf("verdict version %q, want %s", v.Version, Version)
	case !jobs.ValidID(v.JobID):
		return fmt.Errorf("verdict jobId is malformed")
	case !jobs.ValidHash(v.DeliveryHash):
		return fmt.Errorf("verdict deliveryHash is malformed")
	case !jobs.ValidImage(v.Image):
		return fmt.Errorf("verdict image %q is not pinned by digest", v.Image)
	case !jobs.ValidHash(v.OutputHash):
		return fmt.Errorf("verdict outputHash is malformed")
	case v.Runner == "":
		return fmt.Errorf("verdict names no runner")
	case v.Passed && (v.ExitCode != 0 || v.TimedOut):
		return fmt.Errorf("a passing verdict must have exit code 0 and not have timed out")
	case !v.Passed && v.ExitCode == 0 && !v.TimedOut:
		return fmt.Errorf("a failing verdict needs a non-zero exit code or a timeout")
	}
	return nil
}

// EncodeVerdict is the canonical JSON of v: the bytes that are signed.
func EncodeVerdict(v Verdict) ([]byte, error) {
	return json.Marshal(v)
}

// CheckResult is the jobs.CheckResult the Arbiter already stores in a ruling.
func (s SignedVerdict) CheckResult() jobs.CheckResult {
	return jobs.CheckResult{
		Passed:       s.Verdict.Passed,
		ExitCode:     s.Verdict.ExitCode,
		TimedOut:     s.Verdict.TimedOut,
		OutputHash:   s.Verdict.OutputHash,
		Output:       s.Output,
		DeliveryHash: s.Verdict.DeliveryHash,
		Seconds:      s.Verdict.Seconds,
	}
}
