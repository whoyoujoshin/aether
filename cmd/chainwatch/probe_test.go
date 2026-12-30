package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestProbeFlag(t *testing.T) {
	var p probeList
	for _, v := range []string{
		"mcp=https://mcp.aethchain.org/healthz",
		"hello@402=https://explorer.aethchain.org/svc/hello/",
		"jobs@200,304=http://127.0.0.1:8404/jobs",
	} {
		if err := p.Set(v); err != nil {
			t.Fatalf("%s: %v", v, err)
		}
	}
	want := [][]int{{200}, {402}, {200, 304}}
	for i, c := range p {
		if len(c.Expect) != len(want[i]) || c.Expect[0] != want[i][0] {
			t.Fatalf("%s expects %v, want %v", c.Name, c.Expect, want[i])
		}
	}
	if p[1].Name != "hello" || p[1].URL != "https://explorer.aethchain.org/svc/hello/" {
		t.Fatalf("parsed %+v", p[1])
	}
	for _, bad := range []string{
		"", "mcp", "=https://x", "mcp=", "mcp=ftp://x/", "mcp=x.org/healthz",
		"hello@=https://x/", "hello@abc=https://x/", "hello@99=https://x/", "@402=https://x/",
	} {
		var q probeList
		if err := q.Set(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// What an outage looks like from outside: a paywall that should answer
// 402 answers 502 (its upstream is gone), then nothing, then 402 again.
func TestProbeDownAfterMissesAndRecovers(t *testing.T) {
	hello := probeCfg{Name: "hello", URL: "https://x/svc/hello/", Expect: []int{402}}
	mcp := probeCfg{Name: "mcp", URL: "https://x/healthz", Expect: []int{200}}
	w, got := newTestWatcher(t, &scriptRPC{}, nil)
	round := func(h, m probeResult) { *got = nil; w.observeProbes([]probeResult{h, m}) }
	ok := func(p probeCfg) probeResult { return probeResult{cfg: p, status: p.Expect[0]} }

	round(ok(hello), ok(mcp))
	if len(*got) != 0 {
		t.Fatalf("up probes alerted: %s", names(*got))
	}
	round(probeResult{cfg: hello, status: 502}, ok(mcp))
	if len(*got) != 0 {
		t.Fatalf("one miss alerted (unreachableAfter is 2): %s", names(*got))
	}
	round(probeResult{cfg: hello, err: errors.New("context deadline exceeded")}, ok(mcp))
	if names(*got) != EventHTTPDown || (*got)[0].Node != "hello" {
		t.Fatalf("events = %s", names(*got))
	}
	if msg := (*got)[0].Fields["error"]; msg != "context deadline exceeded" {
		t.Fatalf("error field = %v", msg)
	}
	round(probeResult{cfg: hello, status: 502}, ok(mcp))
	if len(*got) != 0 {
		t.Fatalf("a probe still down alerted again: %s", names(*got))
	}
	round(ok(hello), ok(mcp))
	if names(*got) != EventHTTPRecovered || (*got)[0].Fields["failedPolls"] != 3 {
		t.Fatalf("recovery = %s %+v", names(*got), *got)
	}
	// A 200 from a paywall is wrong too: it means it stopped asking for money.
	round(probeResult{cfg: hello, status: 200}, ok(mcp))
	round(probeResult{cfg: hello, status: 200}, ok(mcp))
	if names(*got) != EventHTTPDown || (*got)[0].Fields["status"] != 200 {
		t.Fatalf("a paywall answering 200 = %s", names(*got))
	}
}

// A restart reads the state file and doesn't announce an outage twice;
// a probe removed from the flags is forgotten.
func TestProbeStateSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	p := probeCfg{Name: "notary", URL: "https://x/svc/notary/help", Expect: []int{200}}
	down := probeResult{cfg: p, status: 503}
	w, got := newTestWatcher(t, &scriptRPC{}, nil)
	w.observeProbes([]probeResult{down})
	w.observeProbes([]probeResult{down})
	if names(*got) != EventHTTPDown {
		t.Fatalf("events = %s", names(*got))
	}
	if err := saveState(path, w.st); err != nil {
		t.Fatal(err)
	}
	st, err := loadState(path)
	if err != nil {
		t.Fatal(err)
	}
	w2, got2 := newTestWatcher(t, &scriptRPC{}, nil)
	w2.st = st
	w2.observeProbes([]probeResult{down})
	if len(*got2) != 0 {
		t.Fatalf("restart repeated the alert: %s", names(*got2))
	}
	w2.observeProbes(nil)
	if len(w2.st.Probes) != 0 {
		t.Fatalf("a removed probe stayed in the state: %v", w2.st.Probes)
	}
}

// With only probes configured there is no chain to watch, so no tip
// alert may fire however long it runs.
func TestProbesAloneNeverStallTheTip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
	}))
	defer srv.Close()
	w, got := newTestWatcher(t, &scriptRPC{}, nil)
	w.stallAfter = time.Nanosecond
	w.probes = []probeCfg{{Name: "hello", URL: srv.URL, Expect: []int{402}}}
	w.probe = httpProber(5 * time.Second)
	for i := 0; i < 3; i++ {
		w.poll(context.Background())
	}
	if len(*got) != 0 {
		t.Fatalf("events = %s", names(*got))
	}
}

// The real prober: no redirect is followed, a slow server is a timeout,
// and probes run at once rather than one after another.
func TestHTTPProber(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, "/ok", http.StatusMovedPermanently)
		case "/slow":
			time.Sleep(300 * time.Millisecond)
		case "/ua":
			if r.UserAgent() != "aether-chainwatch" {
				w.WriteHeader(http.StatusTeapot)
			}
		}
	}))
	defer srv.Close()
	get := httpProber(100 * time.Millisecond)
	ctx := context.Background()
	if r := get(ctx, probeCfg{Name: "m", URL: srv.URL + "/moved", Expect: []int{200}}); r.status != http.StatusMovedPermanently || r.down() == "" {
		t.Fatalf("redirect: %+v", r)
	}
	if r := get(ctx, probeCfg{Name: "u", URL: srv.URL + "/ua", Expect: []int{200}}); r.down() != "" {
		t.Fatalf("user agent: %+v", r)
	}
	slow := probeCfg{Name: "s", URL: srv.URL + "/slow", Expect: []int{200}}
	if r := get(ctx, slow); r.err == nil {
		t.Fatalf("a slow server wasn't a timeout: %+v", r)
	} else if r.down() == "" {
		t.Fatal("a timeout counted as up")
	}
	start := time.Now()
	runProbes(ctx, []probeCfg{slow, slow, slow, slow}, get)
	if d := time.Since(start); d > 350*time.Millisecond {
		t.Fatalf("four slow probes took %s: they ran one after another", d)
	}
}
