//go:build unix

package refunds

import (
	"os"

	"golang.org/x/sys/unix"
)

// lockFile takes an exclusive lock on f shared by every process using the
// ledger, so two paywalls can't both refund one payment.
func lockFile(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX) }

func unlockFile(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_UN) }
