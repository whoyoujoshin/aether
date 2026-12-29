package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Job statuses in the state file.
const (
	jobSkipped   = "skipped"   // filtered out, or the model said no
	jobOffered   = "offered"   // an offer is on chain
	jobWritten   = "written"   // hired: the work is written and kept here, not yet delivered
	jobDelivered = "delivered" // the delivery is on chain
	jobDeclined  = "declined"  // hired, but not delivered (unprotected, or the work couldn't be done)
	jobLost      = "lost"      // offered, but the job closed, expired or hired someone else
)

// jobRecord is what the worker remembers about one job, so a restart
// neither offers twice nor pays the model twice for the same work.
type jobRecord struct {
	Status   string    `json:"status"`
	Reason   string    `json:"reason,omitempty"`
	Price    string    `json:"price,omitempty"`
	Note     string    `json:"note,omitempty"`
	Work     string    `json:"work,omitempty"` // the written work, until it is delivered
	WorkHash string    `json:"workSha256,omitempty"`
	TxHash   string    `json:"txHash,omitempty"`
	CostUSD  float64   `json:"costUsd,omitempty"` // model cost spent on this job
	At       time.Time `json:"at"`
}

// state is the worker's state file: every job it has looked at and the
// model cost spent per UTC day. Written whole to a temporary file and
// renamed, so a crash leaves the old or the new file, never half of one.
type state struct {
	mu    sync.Mutex
	path  string
	Jobs  map[string]*jobRecord `json:"jobs"`
	Spent map[string]float64    `json:"spentUsdByDay"` // UTC day "2006-01-02" -> dollars
}

func openState(path string) (*state, error) {
	s := &state{path: path, Jobs: map[string]*jobRecord{}, Spent: map[string]float64{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("state file %s: %w", path, err)
	}
	if s.Jobs == nil {
		s.Jobs = map[string]*jobRecord{}
	}
	if s.Spent == nil {
		s.Spent = map[string]float64{}
	}
	return s, nil
}

func (s *state) job(id string) (jobRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.Jobs[id]
	if !ok {
		return jobRecord{}, false
	}
	return *r, true
}

// put records a job and writes the file before returning.
func (s *state) put(id string, r jobRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := r
	s.Jobs[id] = &cp
	return s.saveLocked()
}

// spend adds model cost to a job and to its UTC day, and writes the file.
func (s *state) spend(id string, usd float64, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Spent[now.UTC().Format(time.DateOnly)] += usd
	if r, ok := s.Jobs[id]; ok {
		r.CostUSD += usd
	} else {
		s.Jobs[id] = &jobRecord{CostUSD: usd, At: now}
	}
	return s.saveLocked()
}

func (s *state) spentOn(now time.Time) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Spent[now.UTC().Format(time.DateOnly)]
}

func (s *state) count(status string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.Jobs {
		if r.Status == status {
			n++
		}
	}
	return n
}

// countSince is count for records made or last changed at or after t.
func (s *state) countSince(status string, t time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.Jobs {
		if r.Status == status && !r.At.Before(t) {
			n++
		}
	}
	return n
}

func (s *state) saveLocked() error {
	b, err := json.MarshalIndent(s, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".jobworker-state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}
