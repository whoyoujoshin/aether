package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/osmo"
	"github.com/whoyoujoshin/aether/wallet"
)

// The encrypted keyring (--keyring-backend file, what the desktop app
// runs). Its password is typed into the wallet window, sent here once
// (POST /api/keyring/unlock) and kept only in this process's memory until
// it exits: never in a file, the environment or a command line. Every
// call that needs a key answers 423 Locked until then, and the window
// asks for the password.
//
// Accounts kept by an earlier version in the unencrypted test keyring in
// the same folder are offered for moving in (POST /api/keyring/migrate),
// then the unencrypted copies can be deleted
// (POST /api/keyring/remove-unencrypted). docs/MAINNET.md §6.

var (
	passMu   sync.RWMutex
	unlocked string
	// lastUse is when the wallet was last used; lockAfter (--lock-after,
	// or POST /api/keyring/lock-after) forgets the password after that
	// long unused, 0 never. A running miner counts as use.
	//
	// What counts as use (audit3 WAL-3): a request that acts (creates or
	// recovers an account, signs, sends, starts the miner, changes a
	// setting of the keyring) and the window reporting that its user
	// typed or clicked (POST /api/keyring/activity). What doesn't: a
	// request that only reads. The window reads on timers (balances, the
	// Osmosis account, the account list), and when those counted, a
	// wallet left open on Home or Buy never locked. openWallet and
	// osmoKeyring count; readWallet and readOsmoKeyring don't.
	lastUse   time.Time
	lockAfter = 15 * time.Minute
)

// errLocked answers 423 (see writeError).
var errLocked = errors.New("the wallet is locked: enter its password")

func encrypted() bool { return keyringBackend == "file" }

func currentPass() string {
	passMu.Lock()
	defer passMu.Unlock()
	if unlocked != "" && lockAfter > 0 && time.Since(lastUse) > lockAfter && !miningActive() {
		unlocked = ""
	}
	return unlocked
}

// forget locks the wallet now, stopping a miner: nothing signs until the
// password is given again.
func forget() {
	passMu.Lock()
	unlocked = ""
	passMu.Unlock()
	stopMining()
}

func miningActive() bool {
	mineMu.Lock()
	s := mineCur
	mineMu.Unlock()
	if s == nil {
		return false
	}
	select {
	case <-s.Done():
		return false
	default:
		return true
	}
}

func stopMining() {
	mineMu.Lock()
	if mineCur != nil {
		mineCur.Stop()
	}
	mineMu.Unlock()
}

// openWallet is this wallet's keyring: the encrypted one with the typed
// password, or (a service, --keyring-backend file with
// $AETHER_KEYRING_PASSPHRASE_FILE) the passphrase file, or another
// backend as before. Opening it this way counts as use for the auto-lock:
// it is for requests that act. A request that only reads uses readWallet.
func openWallet() (*wallet.Wallet, error) { return walletFor(true) }

// readWallet is openWallet for a request that only reads (the account
// list, an account's address for a balance or permissions lookup): it
// doesn't count as use, so the window's polling can't hold the wallet
// unlocked.
func readWallet() (*wallet.Wallet, error) { return walletFor(false) }

func walletFor(use bool) (*wallet.Wallet, error) {
	if encrypted() && os.Getenv(wallet.KeyringPassphraseFileEnv) == "" {
		pass := currentPass()
		if pass == "" {
			return nil, errLocked
		}
		if use {
			used()
		}
		return wallet.NewFileWallet("aetherd", keyringDir, pass, walletCodec())
	}
	return wallet.NewWallet("aetherd", keyringBackend, keyringDir, walletCodec())
}

// used notes that the wallet was used just now.
func used() {
	passMu.Lock()
	lastUse = time.Now()
	passMu.Unlock()
}

// POST /api/keyring/activity: the window's user typed or clicked. It
// counts as use while the wallet is unlocked and unlocks nothing: once
// the wallet has locked (or was never unlocked) it answers locked: true
// and the password is needed again. Only the wallet's own window can call
// it (the per-launch token); a timer in the window never does.
func handleActivity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("use POST"))
		return
	}
	if !encrypted() || os.Getenv(wallet.KeyringPassphraseFileEnv) != "" {
		writeJSON(w, http.StatusOK, map[string]any{"locked": false})
		return
	}
	// currentPass forgets the password first if it is already due.
	if currentPass() == "" {
		writeJSON(w, http.StatusOK, map[string]any{"locked": true})
		return
	}
	used()
	writeJSON(w, http.StatusOK, map[string]any{"locked": false})
}

// unencryptedAccounts are the keys an earlier version left in the test
// keyring in this wallet's own folder, while this one keeps them
// encrypted.
func unencryptedAccounts() ([]wallet.Account, error) {
	if !encrypted() {
		return nil, nil
	}
	if _, err := os.Stat(filepath.Join(keyringDir, "keyring-test")); err != nil {
		return nil, nil
	}
	old, err := wallet.NewWallet("aetherd", "test", keyringDir, walletCodec())
	if err != nil {
		return nil, err
	}
	return old.ListAccounts()
}

// GET /api/keyring -> {encrypted, created, locked, unencrypted: [accounts]}
func handleKeyring(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"encrypted": encrypted(), "created": false, "locked": false, "unencrypted": []accountDTO{},
		"lockAfterMinutes": int(lockAfter / time.Minute)}
	if encrypted() {
		out["created"] = wallet.FileKeyringCreated(keyringDir)
		out["locked"] = currentPass() == "" && os.Getenv(wallet.KeyringPassphraseFileEnv) == ""
		old, err := unencryptedAccounts()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		out["unencrypted"] = toAccountDTOs(old)
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/keyring/unlock {"password"}: opens the encrypted keyring, or
// creates it with this password if there is none yet.
func handleUnlock(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if !encrypted() {
		writeError(w, http.StatusBadRequest, errors.New("this wallet's keyring isn't encrypted"))
		return
	}
	created := wallet.FileKeyringCreated(keyringDir)
	// Opening it checks the password and, for a new keyring, writes its
	// password hash, so the next unlock needs the same one.
	if _, err := wallet.NewFileWallet("aetherd", keyringDir, req.Password, walletCodec()); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, wallet.ErrWrongPassphrase) {
			status = http.StatusUnauthorized
		}
		writeError(w, status, err)
		return
	}
	passMu.Lock()
	unlocked, lastUse = req.Password, time.Now()
	passMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"unlocked": true, "created": !created})
}

// POST /api/keyring/migrate: copies every key from the unencrypted test
// keyring into the encrypted one, keeping each address. The unencrypted
// copies stay until remove-unencrypted.
func handleMigrate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("use POST"))
		return
	}
	enc, err := openWallet()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	old, err := unencryptedAccounts()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	src, err := wallet.NewWallet("aetherd", "test", keyringDir, walletCodec())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	moved := []accountDTO{}
	for _, a := range old {
		if have, err := enc.GetAccount(a.Name); err == nil {
			if have.Address != a.Address {
				writeError(w, http.StatusConflict, errors.New("the encrypted keyring already has a different account called "+a.Name+": rename one first"))
				return
			}
			continue // moved before
		}
		acc, err := wallet.CopyKey(a.Name, src, enc)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		moved = append(moved, accountDTO{Name: acc.Name, Address: acc.Address})
	}
	writeJSON(w, http.StatusOK, map[string]any{"moved": moved})
}

// POST /api/keyring/remove-unencrypted: deletes the unencrypted test
// keyring once every account in it is in the encrypted one, at the same
// address. Its recovery phrases still restore each account.
func handleRemoveUnencrypted(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("use POST"))
		return
	}
	enc, err := openWallet()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	old, err := unencryptedAccounts()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	for _, a := range old {
		have, err := enc.GetAccount(a.Name)
		if err != nil || have.Address != a.Address {
			writeError(w, http.StatusConflict, errors.New(a.Name+" isn't in the encrypted keyring yet: move the accounts in first"))
			return
		}
	}
	if err := os.RemoveAll(filepath.Join(keyringDir, "keyring-test")); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": len(old)})
}

// POST /api/keyring/lock: forgets the password now (and stops a miner).
func handleLock(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("use POST"))
		return
	}
	forget()
	writeJSON(w, http.StatusOK, map[string]any{"locked": true})
}

// POST /api/keyring/lock-after {"minutes"}: lock after that long unused,
// 0 never (at most a day).
func handleLockAfter(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Minutes *int `json:"minutes"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Minutes == nil || *req.Minutes < 0 || *req.Minutes > 24*60 {
		writeError(w, http.StatusBadRequest, errors.New("minutes must be 0 (never) to 1440"))
		return
	}
	passMu.Lock()
	lockAfter = time.Duration(*req.Minutes) * time.Minute
	passMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"lockAfterMinutes": *req.Minutes})
}

// POST /api/keyring/change-password {"current", "new"}: re-encrypts every
// key under the new password (wallet.ChangeFilePassphrase), stopping a
// miner first; the wallet stays unlocked with the new one.
func handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("use POST"))
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if !encrypted() {
		writeError(w, http.StatusBadRequest, errors.New("this wallet's keyring isn't encrypted"))
		return
	}
	stopMining()
	passMu.Lock()
	defer passMu.Unlock()
	// The Osmosis key first: if the Aether keyring then refuses, put the
	// Osmosis one back under the old password.
	if err := wallet.CheckPassphrase(keyringDir, req.Current); err != nil {
		writeError(w, http.StatusUnauthorized, err)
		return
	}
	if err := osmo.ChangePassphrase(osmoDir(), req.Current, req.New); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("re-encrypting the Osmosis account: %w", err))
		return
	}
	if err := wallet.ChangeFilePassphrase("aetherd", keyringDir, req.Current, req.New, walletCodec()); err != nil {
		_ = osmo.ChangePassphrase(osmoDir(), req.New, req.Current)
		status := http.StatusBadRequest
		if errors.Is(err, wallet.ErrWrongPassphrase) {
			status = http.StatusUnauthorized
		}
		writeError(w, status, err)
		return
	}
	unlocked, lastUse = req.New, time.Now()
	writeJSON(w, http.StatusOK, map[string]any{"changed": true})
}
