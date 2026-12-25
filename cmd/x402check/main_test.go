package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x402/conformance"
)

func TestCLI_HelpAndUnknown(t *testing.T) {
	var stdout, stderr bytes.Buffer
	require.Equal(t, 2, run(nil, nil, &stdout, &stderr))
	require.Contains(t, stderr.String(), "x402check probe")

	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 0, run([]string{"help"}, nil, &stdout, &stderr))

	stderr.Reset()
	require.Equal(t, 2, run([]string{"nope"}, nil, &stdout, &stderr))
}

func TestCLI_SelfTestJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run([]string{"suite", "--self-test", "--json"}, nil, &stdout, &stderr), stderr.String()+"\n"+stdout.String())
	var rep conformance.Report
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &rep))
	require.True(t, rep.OK)
	require.Equal(t, "suite", rep.Command)
}

func TestCLI_ProbeAndDiscoveryAgainstMock(t *testing.T) {
	mock, err := conformance.StartMock(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(mock.Close)

	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run([]string{"probe", mock.SellerURL}, nil, &stdout, &stderr), stderr.String()+"\n"+stdout.String())
	require.Contains(t, stdout.String(), "PASS")

	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 0, run([]string{"discovery", mock.DiscoveryURL, "--json"}, nil, &stdout, &stderr), stderr.String()+"\n"+stdout.String())
	var rep conformance.Report
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &rep))
	require.True(t, rep.OK)
}

func TestCLI_RemoteWithoutLiveFails(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"probe", "https://example.invalid/paid"}, nil, &stdout, &stderr)
	require.Equal(t, 1, code)
	require.True(t, strings.Contains(stdout.String(), "FAIL") || strings.Contains(stdout.String(), "--live"))
}

func TestCLI_BroadcastRequiresPayerFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	require.Equal(t, 2, run([]string{"suite", "--url", "http://127.0.0.1:9/", "--broadcast"}, nil, &stdout, &stderr))
	require.Contains(t, stderr.String(), "--broadcast needs")
}

func TestCLI_ReceiptStdinRejectsGarbage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, run([]string{"receipt", "-"}, strings.NewReader("not-a-receipt"), &stdout, &stderr))
}
