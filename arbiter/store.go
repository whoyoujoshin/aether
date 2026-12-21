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

	ruling Ruling
	tx     signedTx // the signed transaction, while pending in this process
}

type store struct {
	dir string

	mu   sync.Mutex
	jobs map[string]*record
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

// jobFileRe is a job id as a file name: 16 lower-case hex digits.
var jobFileRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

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
	s.mu.Lock()
	s.jobs[rec.ruling.JobID] = rec
	s.mu.Unlock()
	return nil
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
