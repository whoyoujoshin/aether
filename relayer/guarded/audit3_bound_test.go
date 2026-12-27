package guarded

import (
	"context"
	"github.com/whoyoujoshin/aether/relayer"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	cmttypes "github.com/cometbft/cometbft/types"
)

// REL-3. A node that accepts the connection and never answers must not
// hold a cycle for ever.
func TestAudit3_REL3_AHangingNodeIsAnErrorInTime(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)

	rt := boundedTransport{base: http.DefaultTransport, timeout: 300 * time.Millisecond, maxBody: 1 << 20}
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	start := time.Now()
	_, err := rt.RoundTrip(req)
	if err == nil {
		t.Fatal("a node that never answers gave no error")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("waited %s", d)
	}
}

// A node that sends headers and then stalls in the body is bounded too:
// the time limit covers the whole answer.
func TestAudit3_REL3_AStalledBodyIsAnErrorInTime(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"jsonrpc":"2.0",`))
		w.(http.Flusher).Flush()
		<-release
	}))
	defer srv.Close()
	defer close(release)

	rt := boundedTransport{base: http.DefaultTransport, timeout: 300 * time.Millisecond, maxBody: 1 << 20}
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	start := time.Now()
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("a body that never ends gave no error")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("waited %s", d)
	}
}

// A node that answers without end must not fill the process's memory.
func TestAudit3_REL3_AnEndlessAnswerIsCutOff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := []byte(strings.Repeat("a", 64<<10))
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	rt := boundedTransport{base: http.DefaultTransport, timeout: 30 * time.Second, maxBody: 1 << 20}
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	bz, err := io.ReadAll(resp.Body)
	if err == nil {
		t.Fatal("an endless answer gave no error")
	}
	if len(bz) > 1<<20 {
		t.Fatalf("read %d bytes of a 1 MiB allowance", len(bz))
	}
}

// Bound puts those limits on a chain's RPC client: a real client against
// a node that never answers returns.
func TestAudit3_REL3_BoundAppliesToTheRPCClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := []byte(strings.Repeat("a", 1<<20))
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	c := &relayer.Chain{Name: "other"}
	if err := Bound(c, srv.URL, ""); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := c.ClientCtx.Client.ABCIInfo(context.Background()); done <- err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "larger than") {
			t.Fatalf("want the size limit's error, got %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("still reading an endless answer")
	}
}

// checkedValidatorSet refuses, as an error, every list CometBFT's own
// constructor panics on.
func TestAudit3_REL3_CheckedValidatorSet(t *testing.T) {
	good := func() *cmttypes.Validator { v, _ := cmttypes.RandValidator(false, 10); return v }
	dup := good()
	cases := map[string][]*cmttypes.Validator{
		"empty":          nil,
		"nil entry":      {good(), nil},
		"duplicate":      {dup, dup},
		"zero power":     {{Address: dup.Address, PubKey: dup.PubKey, VotingPower: 0}},
		"negative power": {{Address: dup.Address, PubKey: dup.PubKey, VotingPower: -1}},
		"no key":         {{Address: dup.Address, VotingPower: 1}},
		"wrong address":  {{Address: []byte{1, 2, 3}, PubKey: dup.PubKey, VotingPower: 1}},
		"overflow": {
			{Address: dup.Address, PubKey: dup.PubKey, VotingPower: cmttypes.MaxTotalVotingPower},
			func() *cmttypes.Validator { v := good(); v.VotingPower = cmttypes.MaxTotalVotingPower; return v }(),
		},
	}
	for name, vals := range cases {
		t.Run(name, func(t *testing.T) {
			set, err := checkedValidatorSet(vals)
			if err == nil {
				t.Fatalf("accepted: %v", set)
			}
		})
	}
	if _, err := checkedValidatorSet([]*cmttypes.Validator{good(), good(), good()}); err != nil {
		t.Fatal(err)
	}
}

func TestAudit3_REL3_GuardedTurnsAPanicIntoAnError(t *testing.T) {
	err := Guarded("reading a node", func() error {
		var m map[string]int
		m["x"] = 1
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "recovered from a panic") {
		t.Fatalf("got %v", err)
	}
}
