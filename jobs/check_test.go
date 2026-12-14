package jobs

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const testImage = "docker.io/library/alpine@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc"

func TestCheck_Validate(t *testing.T) {
	ok := Check{Image: testImage, Command: []string{"sh", CheckScriptPath}, Script: "grep -q x " + CheckDeliveryPath}
	require.NoError(t, ok.Validate())
	for name, c := range map[string]Check{
		"a tag, not a digest":   {Image: "alpine:3.20", Command: []string{"true"}},
		"a short digest":        {Image: "alpine@sha256:abc", Command: []string{"true"}},
		"no command":            {Image: testImage},
		"an empty argument":     {Image: testImage, Command: []string{"sh", ""}},
		"too many arguments":    {Image: testImage, Command: make([]string, MaxCheckArgs+1)},
		"a long script":         {Image: testImage, Command: []string{"true"}, Script: strings.Repeat("x", MaxCheckScript+1)},
		"a long timeout":        {Image: testImage, Command: []string{"true"}, TimeoutSeconds: MaxCheckTimeout + 1},
		"a malformed reference": {Image: testImage, Command: []string{"true"}, ReferenceHash: "ABC"},
	} {
		require.Error(t, c.Validate(), name)
	}
	// A spec with a bad check is refused, and one too big to host is too.
	_, _, err := Spec{Title: "t", Description: "d", Check: &Check{Image: "alpine", Command: []string{"true"}}}.Encode()
	require.Error(t, err)
	big := Spec{Title: "t", Description: strings.Repeat("é", MaxDescription), Check: &Check{Image: testImage, Command: []string{"true"}, Script: strings.Repeat("y", MaxCheckScript)}}
	_, _, err = big.Encode()
	require.ErrorContains(t, err, "at most")
	// A checked spec round-trips.
	b, h, err := Spec{Title: "t", Description: "d", Check: &ok}.Encode()
	require.NoError(t, err)
	got, err := DecodeSpec(b)
	require.NoError(t, err)
	require.Equal(t, ok, *got.Check)
	require.Equal(t, Hash(b), h)
}

// The container is locked down: no network, read-only, no capabilities,
// an unprivileged user, limits; the delivery and script read-only.
func TestDockerRunner_Args(t *testing.T) {
	c := Check{Image: testImage, Command: []string{"sh", CheckScriptPath, "-x"}, Script: "true"}
	args := strings.Join(DockerRunner{}.Args(c, "/tmp/d", "/tmp/s"), " ")
	for _, want := range []string{"--network none", "--read-only", "--cap-drop ALL", "--security-opt no-new-privileges", "--user 65534:65534",
		"--pids-limit 128", "--memory 512m", "--pull never",
		"src=/tmp/d,dst=/aether/delivery,readonly", "src=/tmp/s,dst=/aether/check,readonly",
		"--entrypoint sh " + testImage + " /aether/check -x"} {
		require.Contains(t, args, want)
	}
}

// Real runs, where a docker daemon is at hand: AETHER_DOCKER_TESTS=1.
func TestDockerRunner_Real(t *testing.T) {
	if os.Getenv("AETHER_DOCKER_TESTS") == "" {
		t.Skip("set AETHER_DOCKER_TESTS=1 to run checks in docker")
	}
	r := DockerRunner{}
	ctx := context.Background()
	check := func(script string, timeout int) Check {
		return Check{Image: testImage, Command: []string{"sh", CheckScriptPath}, Script: script, TimeoutSeconds: timeout}
	}
	// The delivery passes if it says hello.
	hello := check("grep -q '^hello$' "+CheckDeliveryPath+" && echo ok", 0)
	res, err := r.Run(ctx, hello, []byte("hello\n"))
	require.NoError(t, err)
	require.True(t, res.Passed, res.Output)
	require.Equal(t, "ok\n", res.Output)
	require.Equal(t, Hash([]byte("ok\n")), res.OutputHash)
	require.Equal(t, Hash([]byte("hello\n")), res.DeliveryHash)

	res, err = r.Run(ctx, hello, []byte("goodbye\n"))
	require.NoError(t, err)
	require.False(t, res.Passed)
	require.Equal(t, 1, res.ExitCode)

	// No network, no writes outside /tmp, nobody's privileges.
	res, err = r.Run(ctx, check("wget -q -T 3 -O- http://1.1.1.1 && exit 0; echo offline; exit 3", 20), nil)
	require.NoError(t, err)
	require.Equal(t, 3, res.ExitCode, res.Output)
	res, err = r.Run(ctx, check("touch /etc/x 2>/dev/null && exit 0; echo "+CheckDeliveryPath+" > "+CheckDeliveryPath+" 2>/dev/null && exit 0; touch /tmp/ok && id -u", 0), []byte("x"))
	require.NoError(t, err)
	require.True(t, res.Passed, res.Output)
	require.True(t, strings.HasSuffix(res.Output, "65534\n"), res.Output)
	require.Contains(t, res.Output, "Read-only file system", "the delivery can't be written")

	// Out of time is a failure, and the container is gone.
	start := time.Now()
	res, err = r.Run(ctx, check("sleep 30", 2), nil)
	require.NoError(t, err)
	require.False(t, res.Passed)
	require.True(t, res.TimedOut)
	require.Less(t, time.Since(start), 20*time.Second)
}
