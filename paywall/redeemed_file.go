package paywall

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"
)

// FileRedeemed is a RedeemedStore in a directory, one empty file per
// redeemed key, created exclusively and synced: it survives a restart and
// is shared by every process using the directory. A paywall whose exact
// settlements are durable (FileClaims) needs it, or a buyer's retry after
// a restart would find its payment settled and be served again.
//
// A key is never forgotten: a redeemed payment stays redeemed (Redeem's
// until is not used). Any error reads as "already redeemed", so a broken
// disk refuses a response rather than serving one twice.
type FileRedeemed struct{ dir string }

// OpenFileRedeemed opens (creating if needed) a redeemed-key directory.
func OpenFileRedeemed(dir string) (*FileRedeemed, error) {
	if dir == "" {
		return nil, errors.New("paywall: empty redeemed directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &FileRedeemed{dir: dir}, nil
}

func (f *FileRedeemed) path(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(f.dir, hex.EncodeToString(sum[:]))
}

func (f *FileRedeemed) Redeem(key string, _ time.Time) bool {
	fh, err := os.OpenFile(f.path(key), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if !errors.Is(err, os.ErrExist) {
			log.Printf("paywall: redeeming %s: %v", key, err)
		}
		return false
	}
	err = fh.Sync()
	if cerr := fh.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = syncDir(f.dir)
	}
	if err != nil {
		log.Printf("paywall: redeeming %s: %v", key, err)
		os.Remove(f.path(key))
		return false
	}
	return true
}

// RedeemAs is Redeem for owner, who may redeem its own key again: the
// key's file holds the owner's name. The file appears whole or not at all
// (written beside it, synced, then hard-linked into place, which fails if
// the key is taken), so a crash never leaves a key that is taken by
// nobody. A key taken with Redeem has an empty file and no owner.
func (f *FileRedeemed) RedeemAs(key, owner string, _ time.Time) bool {
	if owner == "" {
		return f.Redeem(key, time.Time{})
	}
	path := f.path(key)
	tmp, err := os.CreateTemp(f.dir, ".owned-*")
	if err != nil {
		log.Printf("paywall: redeeming %s: %v", key, err)
		return false
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(owner)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		log.Printf("paywall: redeeming %s: %v", key, err)
		return false
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if !errors.Is(err, os.ErrExist) {
			log.Printf("paywall: redeeming %s: %v", key, err)
			return false
		}
		held, err := os.ReadFile(path)
		return err == nil && string(held) == owner
	}
	if err := syncDir(f.dir); err != nil {
		log.Printf("paywall: redeeming %s: %v", key, err)
		os.Remove(path)
		return false
	}
	return true
}

func (f *FileRedeemed) Release(key string) {
	if err := os.Remove(f.path(key)); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("paywall: releasing %s: %v", key, err)
		return
	}
	if err := syncDir(f.dir); err != nil {
		log.Printf("paywall: releasing %s: %v", key, err)
	}
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
