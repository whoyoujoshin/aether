package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/notary"
)

// What the notary keeps on disk, in --dir:
//
//	pending.jsonl     hashes taken and not yet in a batch, one JSON line
//	                  each, fsynced before the request is answered
//	batches/<id>.json each batch: its entries, root, every transaction
//	                  sent for it and, once one lands, where
//
// A hash is in a batch file before it leaves pending.jsonl, so a crash at
// any point loses none: on start a pending hash already in a batch is
// dropped.

type entry struct {
	Hash  string    `json:"hash"`
	Agent string    `json:"agent,omitempty"`
	At    time.Time `json:"at"`
}

func (e entry) leaf() notary.Hash {
	h, _ := notary.ParseHash(e.Hash)
	return notary.Leaf(h, e.Agent)
}

// attempt is one transaction sent to anchor a batch.
type attempt struct {
	TxHash string    `json:"txHash"`
	Sent   time.Time `json:"sent"`
	// Timeout is the transaction's timeout height: past it, a transaction
	// that isn't in a block never will be.
	Timeout uint64 `json:"timeout"`
	// Failed is why it didn't anchor the batch, once that's certain.
	Failed string `json:"failed,omitempty"`
}

type batch struct {
	ID       int       `json:"id"`
	Root     string    `json:"root"`
	Entries  []entry   `json:"entries"`
	Created  time.Time `json:"created"`
	Attempts []attempt `json:"attempts,omitempty"`
	// TxHash, Height and Time: the transaction that anchored it.
	TxHash string `json:"txHash,omitempty"`
	Height int64  `json:"height,omitempty"`
	Time   string `json:"time,omitempty"`

	leaves []notary.Hash
}

func (b *batch) anchored() bool { return b.Height > 0 }

func (b *batch) memo() string {
	root, _ := notary.ParseHash(b.Root)
	return notary.Memo(root, len(b.Entries))
}

// live is the attempt that may still land, if any.
func (b *batch) live() *attempt {
	if n := len(b.Attempts); n > 0 && b.Attempts[n-1].Failed == "" {
		return &b.Attempts[n-1]
	}
	return nil
}

func newBatch(id int, entries []entry, now time.Time) *batch {
	b := &batch{ID: id, Entries: entries, Created: now}
	b.fill()
	root, _ := notary.Root(b.leaves)
	b.Root = fmt.Sprintf("%x", root)
	return b
}

func (b *batch) fill() {
	b.leaves = make([]notary.Hash, len(b.Entries))
	for i, e := range b.Entries {
		b.leaves[i] = e.leaf()
	}
}

type store struct{ dir string }

func (s store) batchesDir() string  { return filepath.Join(s.dir, "batches") }
func (s store) pendingPath() string { return filepath.Join(s.dir, "pending.jsonl") }

func (s store) init() error {
	return os.MkdirAll(s.batchesDir(), 0o700)
}

// load reads every batch, in order, and the pending hashes not in one.
func (s store) load() ([]*batch, []entry, error) {
	names, err := filepath.Glob(filepath.Join(s.batchesDir(), "*.json"))
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(names)
	var batches []*batch
	inBatch := map[notary.Hash]bool{}
	for _, name := range names {
		bz, err := os.ReadFile(name)
		if err != nil {
			return nil, nil, err
		}
		var b batch
		if err := json.Unmarshal(bz, &b); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		b.fill()
		root, err := notary.Root(b.leaves)
		if err != nil || fmt.Sprintf("%x", root) != b.Root {
			return nil, nil, fmt.Errorf("%s: its entries don't give its root", name)
		}
		for _, l := range b.leaves {
			inBatch[l] = true
		}
		batches = append(batches, &b)
	}
	for i, b := range batches {
		if b.ID != i+1 {
			return nil, nil, fmt.Errorf("batch %d is missing", i+1)
		}
	}
	var pending []entry
	f, err := os.Open(s.pendingPath())
	switch {
	case errors.Is(err, os.ErrNotExist):
		return batches, nil, nil
	case err != nil:
		return nil, nil, err
	}
	defer f.Close()
	seen := map[notary.Hash]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 64*1024)
	for sc.Scan() {
		var e entry
		// A line cut short by a crash mid-write was never answered:
		// skip it.
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		h, err := notary.ParseHash(e.Hash)
		if err != nil || notary.CheckAgent(e.Agent) != nil {
			continue
		}
		l := notary.Leaf(h, e.Agent)
		if inBatch[l] || seen[l] {
			continue
		}
		seen[l] = true
		pending = append(pending, e)
	}
	return batches, pending, sc.Err()
}

// appendPending adds e to pending.jsonl and syncs it to disk.
func (s store) appendPending(e entry) error {
	f, err := os.OpenFile(s.pendingPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	bz, _ := json.Marshal(e)
	if _, err := f.Write(append(bz, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// writePending replaces pending.jsonl with entries.
func (s store) writePending(entries []entry) error {
	var buf bytes.Buffer
	for _, e := range entries {
		bz, _ := json.Marshal(e)
		buf.Write(bz)
		buf.WriteByte('\n')
	}
	return writeFileSync(s.pendingPath(), buf.Bytes())
}

func (s store) saveBatch(b *batch) error {
	bz, err := json.MarshalIndent(b, "", " ")
	if err != nil {
		return err
	}
	return writeFileSync(filepath.Join(s.batchesDir(), fmt.Sprintf("%08d.json", b.ID)), bz)
}

// writeFileSync writes path whole or not at all: a temporary file, synced,
// renamed over it, and the directory synced.
func writeFileSync(path string, bz []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(bz); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil {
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
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !strings.Contains(err.Error(), "invalid argument") {
		return err
	}
	return nil
}
