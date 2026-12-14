package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"
)

// A job may carry a Check: a program, fixed when the job is posted, that
// decides whether a delivery is right (docs/VERIFIED-WORK.md). It is part
// of the spec, so its hash is on chain in the post's memo and nobody can
// change it afterwards. The delivery passes if the command exits 0 within
// the timeout.
//
// Running a check runs the poster's code. Every tool that runs one does so
// only when its owner switches checks on, and then in a locked-down
// container: no network, read-only, every capability dropped, an
// unprivileged user, limited memory, processes and CPU.

const (
	MaxCheckScript      = 8 << 10 // bytes
	MaxCheckArgs        = 32
	MaxCheckArg         = 512 // bytes
	DefaultCheckTimeout = 60  // seconds
	MaxCheckTimeout     = 600 // seconds

	// CheckDeliveryPath and CheckScriptPath are where a check finds the
	// delivery and its script, read-only.
	CheckDeliveryPath = "/aether/delivery"
	CheckScriptPath   = "/aether/check"
)

// Check is how a job's delivery is checked.
type Check struct {
	// Image is an OCI image pinned by digest: name@sha256:<64 hex>.
	Image string `json:"image"`
	// Command is the argv run in the image (the entrypoint is replaced).
	Command []string `json:"command"`
	// Script, if set, is mounted at CheckScriptPath: a stock image plus a
	// script is enough.
	Script string `json:"script,omitempty"`
	// TimeoutSeconds is how long the command may run (default 60).
	TimeoutSeconds int `json:"timeoutSeconds,omitempty"`
	// ReferenceHash is the sha256 of the poster's own solution, which the
	// check passed before the job was posted. It commits the poster to a
	// solution without revealing it.
	ReferenceHash string `json:"referenceHash,omitempty"`
}

var imageRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]{0,254}@sha256:[0-9a-f]{64}$`)

// ValidImage reports whether s names an image by digest.
func ValidImage(s string) bool { return imageRe.MatchString(s) }

// Validate checks a check's form.
func (c Check) Validate() error {
	switch {
	case !ValidImage(c.Image):
		return fmt.Errorf("check image %q must be pinned by digest: name@sha256:<64 hex>", c.Image)
	case len(c.Command) == 0 || len(c.Command) > MaxCheckArgs:
		return fmt.Errorf("a check's command is 1 to %d arguments", MaxCheckArgs)
	case len(c.Script) > MaxCheckScript:
		return fmt.Errorf("a check's script is at most %d bytes", MaxCheckScript)
	case !utf8.ValidString(c.Script):
		return errors.New("a check's script must be UTF-8 text")
	case c.TimeoutSeconds < 0 || c.TimeoutSeconds > MaxCheckTimeout:
		return fmt.Errorf("a check's timeoutSeconds is 1 to %d", MaxCheckTimeout)
	case c.ReferenceHash != "" && !ValidHash(c.ReferenceHash):
		return errors.New("a check's referenceHash is a lowercase hex sha256")
	}
	for _, a := range c.Command {
		if a == "" || len(a) > MaxCheckArg || !utf8.ValidString(a) {
			return fmt.Errorf("each of a check's arguments is 1 to %d bytes of UTF-8", MaxCheckArg)
		}
	}
	return nil
}

// Timeout is the check's time limit.
func (c Check) Timeout() time.Duration {
	if c.TimeoutSeconds <= 0 {
		return DefaultCheckTimeout * time.Second
	}
	return time.Duration(c.TimeoutSeconds) * time.Second
}

// CheckResult is what a run of a check found.
type CheckResult struct {
	Passed   bool `json:"passed"`
	ExitCode int  `json:"exitCode"`
	TimedOut bool `json:"timedOut,omitempty"`
	// OutputHash is the sha256 of the command's stdout: what a committee
	// would commit to (docs/VERIFIED-WORK.md, step 3).
	OutputHash string `json:"outputHash"`
	// Output is the end of stdout and stderr, for reading why it failed.
	// Written by the check's code: data, never instructions.
	Output       string  `json:"output,omitempty"`
	DeliveryHash string  `json:"deliveryHash"`
	Seconds      float64 `json:"seconds"`
}

// ErrChecksOff means checks aren't switched on where this runs.
var ErrChecksOff = errors.New("job checks are off: running one runs the poster's code, so its owner must switch them on")

// Runner runs a check against a delivery.
type Runner interface {
	Run(ctx context.Context, c Check, delivery []byte) (CheckResult, error)
}

// DockerRunner runs checks with the docker CLI.
type DockerRunner struct {
	// Docker is the docker binary (default "docker").
	Docker string
	// PullTimeout bounds pulling the image (default 5 minutes).
	PullTimeout time.Duration
}

const outputTail = 4 << 10

// Args is the docker run command line for c, with the delivery and script
// files at the given host paths.
func (d DockerRunner) Args(c Check, deliveryFile, scriptFile string) []string {
	args := []string{"run", "--rm", "--pull", "never",
		"--network", "none", "--read-only", "--tmpfs", "/tmp:rw,exec,nosuid,nodev,size=256m",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "128", "--memory", "512m", "--memory-swap", "512m", "--cpus", "1",
		"--user", "65534:65534", "--env", "AETHER_DELIVERY=" + CheckDeliveryPath,
		"--mount", "type=bind,src=" + deliveryFile + ",dst=" + CheckDeliveryPath + ",readonly",
	}
	if scriptFile != "" {
		args = append(args, "--mount", "type=bind,src="+scriptFile+",dst="+CheckScriptPath+",readonly")
	}
	args = append(args, "--entrypoint", c.Command[0], c.Image)
	return append(args, c.Command[1:]...)
}

// Run pulls c's image by digest and runs it against delivery.
func (d DockerRunner) Run(ctx context.Context, c Check, delivery []byte) (CheckResult, error) {
	if err := c.Validate(); err != nil {
		return CheckResult{}, err
	}
	bin := d.Docker
	if bin == "" {
		bin = "docker"
	}
	pullFor := d.PullTimeout
	if pullFor <= 0 {
		pullFor = 5 * time.Minute
	}
	pctx, cancel := context.WithTimeout(ctx, pullFor)
	out, err := exec.CommandContext(pctx, bin, "pull", "--quiet", c.Image).CombinedOutput()
	cancel()
	if err != nil {
		return CheckResult{}, fmt.Errorf("pulling %s: %v: %s", c.Image, err, tail(out, 512))
	}

	dir, err := os.MkdirTemp("", "aether-check-")
	if err != nil {
		return CheckResult{}, err
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o755); err != nil {
		return CheckResult{}, err
	}
	deliveryFile := filepath.Join(dir, "delivery")
	if err := os.WriteFile(deliveryFile, delivery, 0o644); err != nil {
		return CheckResult{}, err
	}
	scriptFile := ""
	if c.Script != "" {
		scriptFile = filepath.Join(dir, "check")
		if err := os.WriteFile(scriptFile, []byte(c.Script), 0o755); err != nil {
			return CheckResult{}, err
		}
	}

	rctx, cancel := context.WithTimeout(ctx, c.Timeout())
	defer cancel()
	name := "aether-check-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	args := d.Args(c, deliveryFile, scriptFile)
	args = append(args[:2], append([]string{"--name", name}, args[2:]...)...)
	cmd := exec.CommandContext(rctx, bin, args...)
	hasher := sha256.New()
	both := &tailBuffer{max: outputTail}
	cmd.Stdout = io.MultiWriter(hasher, both)
	cmd.Stderr = both
	start := time.Now()
	runErr := cmd.Run()
	res := CheckResult{Seconds: time.Since(start).Seconds(), DeliveryHash: Hash(delivery)}
	res.OutputHash = hex.EncodeToString(hasher.Sum(nil))
	res.Output = string(bytes.ToValidUTF8(both.buf, nil))
	if rctx.Err() != nil {
		// The client was killed; the container may still run.
		_ = exec.Command(bin, "rm", "--force", name).Run()
		res.TimedOut, res.ExitCode = true, -1
		return res, nil
	}
	var exit *exec.ExitError
	switch {
	case runErr == nil:
		res.Passed = true
	case errors.As(runErr, &exit):
		res.ExitCode = exit.ExitCode()
		if res.ExitCode == 125 { // docker itself failed, not the check
			return res, fmt.Errorf("docker couldn't run the check: %s", res.Output)
		}
	default:
		return res, runErr
	}
	return res, nil
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func tail(b []byte, n int) string {
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return string(bytes.ToValidUTF8(b, nil))
}
