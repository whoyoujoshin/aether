// Package jobcheck is the isolated runner for checked jobs
// (docs/JOB-CHECK-RUNNER.md, docs/VERIFIED-WORK.md).
//
// A job's spec may carry a check: a container image pinned by digest, a
// command, and an optional script, fixed when the job was posted. Running
// that check runs the poster's code. The hosted Arbiter must not do that
// on its own host, and must not be given Docker (access to Docker is as
// good as root). Instead it calls jobcheckd, a separate process that can
// live on a locked-down VM, over a narrow authenticated HTTP API.
//
// Every run is sandboxed: non-root, read-only rootfs, no network, all
// capabilities dropped, CPU/memory/PID/disk/wall-clock limits, bounded
// stdout and stderr, and a digest-pinned image (a tag such as :latest is
// refused). The runner returns a signed verdict naming the job, the
// delivery hash, the image digest, the exit code, the output hash and
// pass or fail. The Arbiter verifies that verdict and fails closed if
// the runner is unreachable, times out, or returns a bad signature.
package jobcheck
