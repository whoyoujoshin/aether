package jobcheck

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
)

// Docker is the real sandbox: a digest-pinned image run with the docker
// CLI (rootless Docker is enough: set DOCKER_HOST). It never pulls a
// mutable tag.
type Docker struct {
	// Bin is the docker binary (default "docker").
	Bin    string
	Limits Limits
}

func (d Docker) bin() string {
	if d.Bin != "" {
		return d.Bin
	}
	return "docker"
}

func (d Docker) limits() Limits { return d.Limits.withDefaults() }

// Args is the docker run command line. Tests hold it to the sandbox
// flags in docs/VERIFIED-WORK.md plus the extra limits this runner adds.
func (d Docker) Args(c jobs.Check, deliveryFile, scriptFile, name string) []string {
	lim := d.limits()
	tmp := fmt.Sprintf("/tmp:rw,exec,nosuid,nodev,size=%d", lim.TmpBytes)
	args := []string{"run", "--rm", "--pull", "never",
		"--name", name,
		"--network", "none",
		"--read-only",
		"--tmpfs", tmp,
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--pids-limit", strconv.Itoa(lim.Pids),
		"--memory", lim.Memory, "--memory-swap", lim.Memory,
		"--cpus", lim.CPUs,
		"--user", "65534:65534",
		"--ipc", "none",
		"--ulimit", "nofile=256:256",
		"--ulimit", "nproc=" + strconv.Itoa(lim.Pids) + ":" + strconv.Itoa(lim.Pids),
		"--ulimit", "fsize=268435456",
		"--stop-timeout", "2",
		"--log-driver", "none",
		"--workdir", "/tmp",
		"--env", "AETHER_DELIVERY=" + jobs.CheckDeliveryPath,
		"--mount", "type=bind,src=" + deliveryFile + ",dst=" + jobs.CheckDeliveryPath + ",readonly",
	}
	if scriptFile != "" {
		args = append(args, "--mount", "type=bind,src="+scriptFile+",dst="+jobs.CheckScriptPath+",readonly")
	}
	args = append(args, "--entrypoint", c.Command[0], c.Image)
	return append(args, c.Command[1:]...)
}

// Run pulls c's image by digest, checks the digest is what landed, and
// runs the command in the sandbox.
func (d Docker) Run(ctx context.Context, c jobs.Check, delivery []byte) (Result, error) {
	if err := c.Validate(); err != nil {
		return Result{}, err
	}
	if !jobs.ValidImage(c.Image) {
		return Result{}, fmt.Errorf("check image %q must be pinned by digest: name@sha256:<64 hex>", c.Image)
	}
	lim := d.limits()
	bin := d.bin()

	pctx, cancel := context.WithTimeout(ctx, lim.PullTimeout)
	out, err := exec.CommandContext(pctx, bin, "pull", "--quiet", c.Image).CombinedOutput()
	cancel()
	if err != nil {
		return Result{}, fmt.Errorf("pulling %s: %v: %s", c.Image, err, tailBytes(out, 512))
	}
	if err := d.verifyDigest(ctx, c.Image); err != nil {
		return Result{}, err
	}

	dir, err := os.MkdirTemp("", "aether-jobcheck-")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o755); err != nil {
		return Result{}, err
	}
	deliveryFile := filepath.Join(dir, "delivery")
	if err := os.WriteFile(deliveryFile, delivery, 0o644); err != nil {
		return Result{}, err
	}
	scriptFile := ""
	if c.Script != "" {
		scriptFile = filepath.Join(dir, "check")
		if err := os.WriteFile(scriptFile, []byte(c.Script), 0o755); err != nil {
			return Result{}, err
		}
	}

	rctx, cancel := context.WithTimeout(ctx, c.Timeout())
	defer cancel()
	name := "aether-jobcheck-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	args := d.Args(c, deliveryFile, scriptFile, name)
	cmd := exec.CommandContext(rctx, bin, args...)
	hasher := sha256.New()
	capw := &capWriter{max: lim.MaxOutputBytes}
	both := &tailBuffer{max: outputTail}
	// Stdout is hashed in full up to the cap; stderr is not hashed
	// (docs/VERIFIED-WORK.md: outputHash is the sha256 of stdout).
	cmd.Stdout = io.MultiWriter(hasher, capw, both)
	cmd.Stderr = io.MultiWriter(capw, both)
	start := time.Now()
	runErr := cmd.Run()
	res := Result{Seconds: time.Since(start).Seconds()}
	res.OutputHash = hex.EncodeToString(hasher.Sum(nil))
	res.Output = string(bytes.ToValidUTF8(both.buf, nil))
	res.OutputBytes = capw.n

	kill := func() {
		_ = exec.Command(bin, "rm", "--force", name).Run()
	}

	if capw.overflow {
		kill()
		return res, fmt.Errorf("check output exceeded %d bytes", lim.MaxOutputBytes)
	}
	if rctx.Err() != nil {
		kill()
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
			kill()
			return res, fmt.Errorf("docker couldn't run the check: %s", res.Output)
		}
	default:
		kill()
		return res, runErr
	}
	return res, nil
}

// verifyDigest refuses a pull that did not land the requested digest.
func (d Docker) verifyDigest(ctx context.Context, image string) error {
	_, digest, ok := strings.Cut(image, "@")
	if !ok || !strings.HasPrefix(digest, "sha256:") {
		return fmt.Errorf("image %q is not pinned by digest", image)
	}
	out, err := exec.CommandContext(ctx, d.bin(), "image", "inspect", "--format", "{{json .RepoDigests}}", image).CombinedOutput()
	if err != nil {
		return fmt.Errorf("inspecting %s: %v: %s", image, err, tailBytes(out, 512))
	}
	var digests []string
	if err := json.Unmarshal(bytes.TrimSpace(out), &digests); err != nil {
		return fmt.Errorf("inspecting %s: %w", image, err)
	}
	for _, got := range digests {
		if strings.HasSuffix(got, "@"+digest) || got == digest {
			return nil
		}
	}
	return fmt.Errorf("pulled image %s does not carry digest %s (got %v)", image, digest, digests)
}

// capWriter counts bytes and fails the write once past max, so a flood
// of output stops the copy and the caller kills the container.
type capWriter struct {
	max      int
	n        int
	overflow bool
}

func (c *capWriter) Write(p []byte) (int, error) {
	if c.overflow {
		return 0, errOutputCap
	}
	if c.n+len(p) > c.max {
		remain := c.max - c.n
		c.n = c.max
		c.overflow = true
		if remain > 0 {
			return remain, errOutputCap
		}
		return 0, errOutputCap
	}
	c.n += len(p)
	return len(p), nil
}

var errOutputCap = errors.New("output cap")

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

func tailBytes(b []byte, n int) string {
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return string(bytes.ToValidUTF8(b, nil))
}
