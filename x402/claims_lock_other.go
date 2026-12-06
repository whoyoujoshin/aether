//go:build !unix

package x402

// lockDir has no cross-process lock here: one process per claims
// directory on this platform (its own mutex still orders it).
func lockDir(string) (func(), error) { return func() {}, nil }
