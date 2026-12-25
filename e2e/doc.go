// Package e2e is a local, self-contained end-to-end harness for Aether's
// off-chain stack: a one-validator aetherd localnet plus facilitator,
// paywall, x402gateway, arbiter, jobcheckd and the job board host.
//
// It uses throwaway keys, ephemeral ports and a temp directory, and
// tears every child process down on success, failure or signal.
// Heavy scenarios run only with -tags=e2e (see docs/E2E-HARNESS.md).
package e2e
