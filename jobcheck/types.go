package jobcheck

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/whoyoujoshin/aether/jobs"
)

const (
	// Version is the signed verdict's version string for a request that
	// carried no nonce.
	Version = "jobcheck:v1"
	// Version2 is the version of a verdict bound to its request: it names
	// the check's hash and repeats the request's nonce.
	Version2 = "jobcheck:v2"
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
	// Nonce, if set, is 32 lowercase hex digits the caller made for this
	// one request. The runner then signs a Version2 verdict that repeats
	// it and names the check's hash, so the verdict answers this request
	// and no other.
	Nonce string `json:"nonce,omitempty"`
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
	// CheckHash and Nonce are set together, on a Version2 verdict only.
	// A Version verdict omits both, so its bytes are what they always were.
	CheckHash string `json:"checkHash,omitempty"`
	Nonce     string `json:"nonce,omitempty"`
}

// NonceLength is a nonce's length in hex digits (16 random bytes).
const NonceLength = 32

// ValidNonce reports whether s is a nonce: NonceLength lowercase hex digits.
func ValidNonce(s string) bool {
	if len(s) != NonceLength {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// CheckHash is the lowercase hex sha256 of c's JSON as Go's
// encoding/json writes the struct. The exact bytes
// (docs/JOB-CHECK-RUNNER.md, "The check's hash"; fixed vectors in
// testdata/checkhash.json):
//
//   - one object, no white space, members in the order image, command,
//     script, timeoutSeconds, referenceHash;
//   - image and command are always written (a valid check has at least
//     one argument, so command is never null or empty); script and
//     referenceHash are left out when empty, timeoutSeconds when 0;
//   - strings are UTF-8 with only these escapes: \" \\ \n \r \t \b \f,
//     \u00XX (lowercase hex) for the other characters below U+0020, and
//     \u003c \u003e \u0026 \u2028 \u2029 for < > & and the two line
//     separators. "/", U+007F and everything else is written as it is.
//
// The runner and the Arbiter both compute it from the check they hold.
func CheckHash(c jobs.Check) string {
	b, err := json.Marshal(c)
	if err != nil { // strings and ints only: can't happen
		return ""
	}
	return jobs.Hash(b)
}

// MaxStoredOutput is the most of a verdict's output the Arbiter keeps.
// The runner sends at most a 4 KiB tail; the output is not under the
// verdict's signature, so what arrives is cut to this before it is kept.
const MaxStoredOutput = 4 << 10

// BoundOutput is the end of s, at most MaxStoredOutput bytes of valid
// UTF-8.
func BoundOutput(s string) string {
	if len(s) > MaxStoredOutput {
		s = s[len(s)-MaxStoredOutput:]
	}
	return strings.ToValidUTF8(s, "")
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
	case r.Nonce != "" && !ValidNonce(r.Nonce):
		return fmt.Errorf("nonce is %d lowercase hex digits", NonceLength)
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
	case v.Version != Version && v.Version != Version2:
		return fmt.Errorf("verdict version %q, want %s or %s", v.Version, Version, Version2)
	case v.Version == Version && (v.CheckHash != "" || v.Nonce != ""):
		return fmt.Errorf("a %s verdict carries no check hash or nonce", Version)
	case v.Version == Version2 && !jobs.ValidHash(v.CheckHash):
		return fmt.Errorf("verdict checkHash is malformed")
	case v.Version == Version2 && !ValidNonce(v.Nonce):
		return fmt.Errorf("verdict nonce is malformed")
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
