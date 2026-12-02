//go:build !unix

package config

// lockFile is a no-op where advisory file locks are not available; edits in
// one process are still serialised by a mutex.
func lockFile(string) (func(), error) { return func() {}, nil }

// CheckOwner is a no-op where file owners are not checked.
func CheckOwner(string) error { return nil }

func checkOwner(string, int) error { return nil }
