//go:build !unix && !windows

package refunds

import "os"

// lockFile has no cross-process lock here: one process per ledger on this
// platform (the ledger's own mutex still orders it).
func lockFile(*os.File) error { return nil }

func unlockFile(*os.File) error { return nil }
