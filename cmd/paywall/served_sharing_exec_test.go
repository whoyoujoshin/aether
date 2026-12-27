package main

import (
	"bytes"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// runPaywall runs this command (the test binary, as main) with args, the
// last of which is its --listen address, until it exits or serves there.
// It returns what it logged and whether it was serving.
func runPaywall(t *testing.T, args ...string) (output string, serving bool) {
	t.Helper()
	addr := ""
	for i, a := range args {
		if a == "--listen" {
			addr = args[i+1]
		}
	}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "PAYWALL_TEST_RUN_MAIN=1")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	require.NoError(t, cmd.Start())
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case err := <-exited:
			require.Error(t, err, "the command exited without an error: %s", out.String())
			return out.String(), false
		case <-deadline:
			_ = cmd.Process.Kill()
			<-exited
			t.Fatalf("the command neither exited nor served on %s:\n%s", addr, out.String())
		case <-time.After(50 * time.Millisecond):
		}
		if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
			c.Close()
			_ = cmd.Process.Kill()
			<-exited
			return out.String(), true
		}
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().String()
}

// A paywall offering the exact scheme, given no --settlement-claims,
// would keep the record of what it served to itself: with another paywall
// paid to the same address, one payment buys a response from each. It
// started anyway, with one log line. Now it refuses to start.
func TestServedSharing_ExactPaywallNeedsTheSharedFolder(t *testing.T) {
	payTo := sdk.AccAddress("seller______________").String()
	args := func(more ...string) []string {
		return append([]string{"--upstream", "http://127.0.0.1:1", "--pay-to", payTo, "--price", "0.01 AETH", "--grpc", "127.0.0.1:1", "--listen", freeAddr(t)}, more...)
	}

	out, running := runPaywall(t, args()...)
	require.False(t, running, "a paywall taking exact payments started without --settlement-claims:\n%s", out)
	require.Contains(t, out, "--settlement-claims is required")
	require.Contains(t, out, payTo)
	require.Contains(t, out, "--allow-unshared-served")

	// With the folder it starts, and so it does when the operator says
	// it is the only paywall paid to that address, with a warning.
	out, running = runPaywall(t, args("--settlement-claims", filepath.Join(t.TempDir(), "claims"))...)
	require.True(t, running, "refused to start with --settlement-claims:\n%s", out)
	require.NotContains(t, out, "WARNING")

	out, running = runPaywall(t, args("--allow-unshared-served")...)
	require.True(t, running, "refused to start with --allow-unshared-served:\n%s", out)
	require.Contains(t, out, "WARNING: --allow-unshared-served")

	// The memo scheme alone shares nothing between paywalls, and needs none.
	out, running = runPaywall(t, args("--exact=false")...)
	require.True(t, running, "a memo-only paywall refused to start without the folder:\n%s", out)
}
