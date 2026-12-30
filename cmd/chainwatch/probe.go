package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// HTTP probes: the public side of a network that isn't a CometBFT RPC.
// The explorer, the hosted MCP, paid services behind their paywalls, the
// job board, the notary, the opener. On 2026-12-19 every one of them was
// dark for seven hours while the chain kept making blocks and nothing
// watched them. A probe GETs its URL every poll and expects a status (200
// unless told otherwise: an unpaid paywall answers 402).

const (
	EventHTTPDown      = "http_down"
	EventHTTPRecovered = "http_recovered"
)

type probeCfg struct {
	Name   string
	URL    string
	Expect []int // statuses that count as up
}

func (p probeCfg) expects(code int) bool {
	for _, c := range p.Expect {
		if c == code {
			return true
		}
	}
	return false
}

func (p probeCfg) expectText() string {
	s := make([]string, len(p.Expect))
	for i, c := range p.Expect {
		s[i] = strconv.Itoa(c)
	}
	return strings.Join(s, " or ")
}

// probeResult is one GET: the status it got (0 when none) and how long it took.
type probeResult struct {
	cfg     probeCfg
	status  int
	elapsed time.Duration
	err     error
}

// down says why a result counts as down, or "" when it is up.
func (r probeResult) down() string {
	if r.err != nil {
		return r.err.Error()
	}
	if !r.cfg.expects(r.status) {
		return fmt.Sprintf("status %d, want %s", r.status, r.cfg.expectText())
	}
	return ""
}

type probeState struct {
	Failures int    `json:"failures"`
	Down     bool   `json:"down"`
	LastErr  string `json:"lastErr,omitempty"`
}

// prober runs one GET. A variable in the watcher for tests.
type prober func(ctx context.Context, p probeCfg) probeResult

// httpProber GETs without following redirects (a 301 is reported as a
// 301, so a probe written with http:// for an https-only site says so)
// and reads at most 64 KiB of the body.
func httpProber(timeout time.Duration) prober {
	client := &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return func(ctx context.Context, p probeCfg) probeResult {
		start := time.Now()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
		if err != nil {
			return probeResult{cfg: p, err: err}
		}
		req.Header.Set("User-Agent", "aether-chainwatch")
		resp, err := client.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err // the URL is in the event already
			}
			return probeResult{cfg: p, elapsed: time.Since(start), err: err}
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		return probeResult{cfg: p, status: resp.StatusCode, elapsed: time.Since(start)}
	}
}

// runProbes GETs every probe at once, so one that hangs to its timeout
// doesn't hold up the rest.
func runProbes(ctx context.Context, probes []probeCfg, get prober) []probeResult {
	out := make([]probeResult, len(probes))
	var wg sync.WaitGroup
	for i, p := range probes {
		wg.Add(1)
		go func(i int, p probeCfg) {
			defer wg.Done()
			out[i] = get(ctx, p)
		}(i, p)
	}
	wg.Wait()
	return out
}

// observeProbes turns one round of results into http_down and
// http_recovered, after the same number of misses in a row as an RPC.
func (w *watcher) observeProbes(results []probeResult) {
	if w.st.Probes == nil {
		w.st.Probes = map[string]*probeState{}
	}
	live := map[string]bool{}
	for _, r := range results {
		live[r.cfg.Name] = true
		st := w.st.Probes[r.cfg.Name]
		if st == nil {
			st = &probeState{}
			w.st.Probes[r.cfg.Name] = st
		}
		why := r.down()
		if why != "" {
			st.Failures++
			st.LastErr = why
			if st.Failures >= w.unreachableAfter && !st.Down {
				st.Down = true
				f := map[string]any{
					"url": r.cfg.URL, "error": why, "consecutiveFailures": st.Failures,
					"expect":  r.cfg.Expect,
					"message": fmt.Sprintf("%s (%s) is down: %s (failed %d checks in a row).", r.cfg.Name, r.cfg.URL, why, st.Failures),
				}
				if r.status != 0 {
					f["status"] = r.status
				}
				w.emit(event{Name: EventHTTPDown, Node: r.cfg.Name, Key: r.cfg.Name + "/down", Fields: f})
			}
			continue
		}
		if st.Down {
			w.emit(event{
				Name: EventHTTPRecovered, Node: r.cfg.Name, Key: r.cfg.Name + "/up",
				Fields: map[string]any{
					"url": r.cfg.URL, "status": r.status, "failedPolls": st.Failures,
					"elapsedMs": r.elapsed.Milliseconds(),
					"message":   fmt.Sprintf("%s (%s) is answering %d again.", r.cfg.Name, r.cfg.URL, r.status),
				},
			})
		}
		*st = probeState{}
	}
	// A probe no longer configured is forgotten, not reported.
	var gone []string
	for name := range w.st.Probes {
		if !live[name] {
			gone = append(gone, name)
		}
	}
	sort.Strings(gone)
	for _, name := range gone {
		delete(w.st.Probes, name)
	}
}

func (w *watcher) pollProbes(ctx context.Context) {
	if len(w.probes) == 0 {
		return
	}
	results := runProbes(ctx, w.probes, w.probe)
	if ctx.Err() != nil {
		return
	}
	for _, r := range results {
		if why := r.down(); why != "" {
			log.Printf("probe %s (%s): %s", r.cfg.Name, r.cfg.URL, why)
		}
	}
	w.observeProbes(results)
}

// probeList is the repeatable --probe flag: name=URL, or name@402=URL,
// or name@200,402=URL for a probe with more than one good answer.
type probeList []probeCfg

func (p *probeList) String() string { return fmt.Sprint(*p) }

func (p *probeList) Set(v string) error {
	head, raw, ok := strings.Cut(v, "=")
	head, raw = strings.TrimSpace(head), strings.TrimSpace(raw)
	if !ok || head == "" || raw == "" {
		return fmt.Errorf("--probe wants name=https://host/path or name@402=https://host/path, got %q", v)
	}
	name, codes, hasCodes := strings.Cut(head, "@")
	if name == "" {
		return fmt.Errorf("--probe %q has no name", v)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("--probe %s: %q is not an http(s) URL", name, raw)
	}
	cfg := probeCfg{Name: name, URL: raw, Expect: []int{http.StatusOK}}
	if hasCodes {
		cfg.Expect = nil
		for _, c := range strings.Split(codes, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(c))
			if err != nil || n < 100 || n > 599 {
				return fmt.Errorf("--probe %s: %q is not an HTTP status", name, c)
			}
			cfg.Expect = append(cfg.Expect, n)
		}
	}
	*p = append(*p, cfg)
	return nil
}
