package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// record is a ruling and what happened to its settlement, one file per
// job under the state directory. Doc is the ruling's exact JSON text (the
// bytes whose sha256 is on chain), kept as a string so that nothing
// re-indents it.
type record struct {
	Doc     string `json:"ruling"`
	Hash    string `json:"hash"`
	TxHash  string `json:"txHash"`
	Timeout uint64 `json:"timeoutHeight"`
	Height  int64  `json:"height,omitempty"`
	Status  string `json:"status"`
	Note    string `json:"note,omitempty"`
	// Failures counts this ruling's settling transactions that failed in
	// their block; FailedTx is the last of them while nothing newer has
	// been signed, and RetryAt (RFC 3339) is when the next may be.
	Failures int    `json:"settlementFailures,omitempty"`
	FailedTx string `json:"failedTx,omitempty"`
	RetryAt  string `json:"retryAt,omitempty"`

	ruling Ruling
	tx     signedTx // the signed transaction, while pending in this process
}

type store struct {
	dir string

	mu   sync.Mutex
	jobs map[string]*record
	asks modelAsks
	// waits is each call whose record couldn't be ruled on yet
	// (waitsFile), so a seller's grace survives a restart.
	waits map[string]callWait
}

// modelAsks counts the times the model was asked on one UTC day, in all
// and per job: every ask, whether it ended in a ruling, a refusal by the
// model or an error. It is one file in the state directory (asksFile),
// written durably before each ask, so a restart doesn't reset the day.
type modelAsks struct {
	Day   string         `json:"day"` // 2006-01-02, UTC
	Total int            `json:"total"`
	Jobs  map[string]int `json:"jobs"`
	// How the asks ended, counted after each: Ruled with a judgment,
	// Excused when the model's API was unavailable (nothing the job's
	// parties wrote could cause that). The rest, Total - Ruled - Excused,
	// ended without a ruling: the model declined, its answer wasn't a
	// ruling, it ran out of time, or the process died during the ask.
	Ruled   int `json:"ruled,omitempty"`
	Excused int `json:"excused,omitempty"`
}

// asksFile is the counter's file name. It has no .json suffix: every
// *.json in the state directory is a ruling.
const asksFile = "model-asks"

// waitsFile holds the evidence waits; like asksFile, not a ruling.
const waitsFile = "call-evidence-waits"

// callWait is a call whose seller's record couldn't be ruled on yet:
// unreadable, or of a call still being served.
type callWait struct {
	// First is when the wait began (RFC 3339).
	First string `json:"first"`
	// URLs, Payee and ID are where and how the record is read again
	// while the wait lasts (service.probeWaits).
	URLs  []string `json:"urls,omitempty"`
	Payee string   `json:"payee,omitempty"`
	ID    uint64   `json:"id,omitempty"`
	// Failed counts the reads that failed, at most one per probe
	// interval; LastFailed is the last one counted.
	Failed     int    `json:"failed,omitempty"`
	LastFailed string `json:"lastFailed,omitempty"`
	// Serving is when this arbiter first saw the seller's record say the
	// call was being served (RFC 3339), empty if it never did. It is
	// kept while the wait lasts, whatever happens to the rest: a seller
	// that drops out and comes back doesn't get a new serving window.
	Serving string `json:"serving,omitempty"`
}

// servingSince is when the call was first seen being served, zero if it
// wasn't.
func (w callWait) servingSince() time.Time {
	t, _ := time.Parse(time.RFC3339, w.Serving)
	return t
}

func (w callWait) first() time.Time {
	t, _ := time.Parse(time.RFC3339, w.First)
	return t
}

// evidenceWait is key's wait, nil if it has none.
func (s *store) evidenceWait(key string) *callWait {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.waits[key]
	if !ok {
		return nil
	}
	return &w
}

// waiting is every call with a wait.
func (s *store) waiting() map[string]callWait {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]callWait, len(s.waits))
	for k, v := range s.waits {
		out[k] = v
	}
	return out
}

func (s *store) saveWaits(next map[string]callWait) error {
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := s.writeFile(filepath.Join(s.dir, waitsFile), b); err != nil {
		return err
	}
	s.waits = next
	return nil
}

// withWait is the waits with key's set to w. Waits older than a week
// are dropped: their escrows are long settled. The caller holds s.mu.
func (s *store) withWait(key string, w callWait, now time.Time) map[string]callWait {
	next := map[string]callWait{key: w}
	for k, v := range s.waits {
		if now.Sub(v.first()) < 7*24*time.Hour && k != key {
			next[k] = v
		}
	}
	return next
}

// failedRead records, durably, that key's record couldn't be read at
// now, and returns the wait as it is after. The first failed read starts
// the wait's unreachable window at now, whatever came before it (no
// wait, or a wait for a call being served): the grace is counted from
// when the seller was first found unreachable. A later one is counted,
// unless one was counted less than every ago. at says where the record
// is read again.
//
// It is one step under the store's lock, so a wait cleared meanwhile
// (a probe that reached the seller) is started again, never missing.
func (s *store) failedRead(key string, at callWait, now time.Time, every time.Duration) (*callWait, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stamp := now.UTC().Format(time.RFC3339)
	w, ok := s.waits[key]
	if !ok || w.Failed == 0 {
		at.First, at.Failed, at.LastFailed, at.Serving = stamp, 1, stamp, w.Serving
		if err := s.saveWaits(s.withWait(key, at, now)); err != nil {
			return nil, err
		}
		return &at, nil
	}
	if last, err := time.Parse(time.RFC3339, w.LastFailed); err == nil && now.Sub(last) < every {
		return &w, nil
	}
	w.Failed++
	w.LastFailed = stamp
	if err := s.saveWaits(s.withWait(key, w, now)); err != nil {
		w = s.waits[key] // not counted: the wait is as it was
	}
	return &w, nil
}

// servingSeen records, durably, that the seller's record says key's call
// is being served, and returns the wait as it is after. The first sight
// is kept: a later one doesn't move it. The seller was reached, so any
// unreachable window is over. at says where the record is read again.
func (s *store) servingSeen(key string, at callWait, now time.Time) (*callWait, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stamp := now.UTC().Format(time.RFC3339)
	w, ok := s.waits[key]
	if ok && w.Serving != "" && w.Failed == 0 {
		return &w, nil
	}
	at.First, at.Serving = stamp, stamp
	if ok && w.Serving != "" {
		at.Serving = w.Serving
	}
	if err := s.saveWaits(s.withWait(key, at, now)); err != nil {
		return nil, err
	}
	return &at, nil
}

// sellerReached records that the seller's record of key's call was read
// and doesn't say the call is being served. Any unreachable window is
// over, and the arbiter stops reading it again. A first sight of the call
// being served is kept, though, with nothing left to probe: a seller whose
// record says "not serving" to one read and "serving" to the next doesn't
// get a new serving window each time.
func (s *store) sellerReached(key string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.waits[key]
	if !ok {
		return
	}
	if w.Serving == "" {
		next := map[string]callWait{}
		for k, v := range s.waits {
			if k != key {
				next[k] = v
			}
		}
		_ = s.saveWaits(next)
		return
	}
	_ = s.saveWaits(s.withWait(key, callWait{First: w.Serving, Serving: w.Serving}, now))
}

func (s *store) clearEvidenceWait(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.waits[key]; !ok {
		return
	}
	next := map[string]callWait{}
	for k, v := range s.waits {
		if k != key {
			next[k] = v
		}
	}
	_ = s.saveWaits(next)
}

func openStore(dir string) (*store, error) {
	s := &store{dir: dir, jobs: map[string]*record{}}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if b, err := os.ReadFile(filepath.Join(dir, asksFile)); err == nil {
		if err := json.Unmarshal(b, &s.asks); err != nil {
			return nil, fmt.Errorf("%s: %w (it counts today's model asks; fix or delete it)", asksFile, err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if b, err := os.ReadFile(filepath.Join(dir, waitsFile)); err == nil {
		_ = json.Unmarshal(b, &s.waits)
	}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		var rec record
		if err := json.Unmarshal(b, &rec); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if err := json.Unmarshal([]byte(rec.Doc), &rec.ruling); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		s.jobs[id] = &rec
	}
	return s, nil
}

// jobFileRe is a ruling's key as a file name: a job id (16 lower-case hex
// digits) or a call's key (callKey: "call-" and its escrow id).
var jobFileRe = regexp.MustCompile(`^([0-9a-f]{16}|call-[1-9][0-9]{0,19})$`)

// path is the file for job id, refusing anything but a job id (callers
// check already; the store doesn't rely on it) and anything that would
// land outside the store's directory.
func (s *store) path(id string) (string, error) {
	if !jobFileRe.MatchString(id) {
		return "", fmt.Errorf("not a job id: %q", id)
	}
	dir := filepath.Clean(s.dir)
	p := filepath.Clean(filepath.Join(dir, id+".json"))
	if !strings.HasPrefix(p, dir+string(filepath.Separator)) {
		return "", fmt.Errorf("job %s: path outside the store", id)
	}
	return p, nil
}

// put writes rec durably (a temporary file, fsynced, renamed over).
func (s *store) put(rec *record) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	path, err := s.path(rec.ruling.JobID)
	if err != nil {
		return err
	}
	if err := s.writeFile(path, b); err != nil {
		return err
	}
	s.mu.Lock()
	s.jobs[rec.ruling.JobID] = rec
	s.mu.Unlock()
	return nil
}

// writeFile writes b at path durably: a temporary file, fsynced, renamed
// over, and the directory fsynced.
func (s *store) writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(s.dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

func utcDay(t time.Time) string { return t.UTC().Format("2006-01-02") }

// modelAsksOn is how often the model was asked on day's UTC date, in all
// and for job.
func (s *store) modelAsksOn(day time.Time, job string) (total, forJob int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asks.Day != utcDay(day) {
		return 0, 0
	}
	return s.asks.Total, s.asks.Jobs[job]
}

// countModelAsk records one ask of the model about job on day's UTC
// date, durably, before the model is called. On an error nothing is
// counted and the caller must not ask.
func (s *store) countModelAsk(day time.Time, job string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := modelAsks{Day: utcDay(day), Jobs: map[string]int{}}
	if s.asks.Day == next.Day {
		next.Total, next.Ruled, next.Excused = s.asks.Total, s.asks.Ruled, s.asks.Excused
		for k, v := range s.asks.Jobs {
			next.Jobs[k] = v
		}
	}
	next.Total++
	next.Jobs[job]++
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := s.writeFile(filepath.Join(s.dir, asksFile), b); err != nil {
		return err
	}
	s.asks = next
	return nil
}

// How an ask of the model ended, for countModelOutcome.
const (
	askRuled   = "ruled"
	askExcused = "excused"
)

// countModelOutcome records how an ask counted on day ended. An ask whose
// outcome isn't recorded (it ended without a ruling, or the write failed)
// stays counted as one that ended without a ruling.
func (s *store) countModelOutcome(day time.Time, outcome string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asks.Day != utcDay(day) {
		return nil // the day turned during the ask: yesterday's counts are gone
	}
	next := s.asks
	next.Jobs = map[string]int{}
	for k, v := range s.asks.Jobs {
		next.Jobs[k] = v
	}
	switch outcome {
	case askRuled:
		next.Ruled++
	case askExcused:
		next.Excused++
	default:
		return nil
	}
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := s.writeFile(filepath.Join(s.dir, asksFile), b); err != nil {
		return err
	}
	s.asks = next
	return nil
}

// unruledAsksOn is how many of day's asks ended without a ruling, not
// counting those the model's API was unavailable for. rulings is how many
// model rulings are stored for the day: it stands in for the count of
// ruled asks where that is lower (a counter file written before outcomes
// were counted).
func (s *store) unruledAsksOn(day time.Time, rulings int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asks.Day != utcDay(day) {
		return 0
	}
	ruled := s.asks.Ruled
	if rulings > ruled {
		ruled = rulings
	}
	if n := s.asks.Total - ruled - s.asks.Excused; n > 0 {
		return n
	}
	return 0
}

func (s *store) remove(rec *record) error {
	s.mu.Lock()
	delete(s.jobs, rec.ruling.JobID)
	s.mu.Unlock()
	path, err := s.path(rec.ruling.JobID)
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (s *store) forJob(id string) *record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jobs[id]
}

func (s *store) pending() []*record {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*record
	for _, r := range s.jobs {
		if r.Status == statusPending {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ruling.DecidedAt < out[j].ruling.DecidedAt })
	return out
}

// unsettled counts the pending records whose settlement has failed in a
// block at least once.
func (s *store) unsettled() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.jobs {
		if r.Status == statusPending && r.Failures > 0 {
			n++
		}
	}
	return n
}

// all is every record, newest first.
func (s *store) all() []*record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*record, 0, len(s.jobs))
	for _, r := range s.jobs {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ruling.DecidedAt > out[j].ruling.DecidedAt })
	return out
}

// modelRulingsOn counts the model rulings decided on day's UTC date.
func (s *store) modelRulingsOn(day time.Time) int {
	prefix := day.UTC().Format("2006-01-02")
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.jobs {
		if r.ruling.Method == methodModel && strings.HasPrefix(r.ruling.DecidedAt, prefix) {
			n++
		}
	}
	return n
}
