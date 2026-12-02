//go:build !unix

package config

// lockFile is a no-op where advisory file locks are not available; edits in
// one process are still serialised by a mutex.
func lockFile(string) (func(), error) { return func() {}, nil }
