//go:build !unix

package catalog

// CheckOwner is a no-op where file owners are not checked.
func CheckOwner(string) error { return nil }

// lockFile is a no-op where advisory file locks are not available.
func lockFile(string) (func(), error) { return func() {}, nil }

// checkCreatable is a no-op where it is not checked.
func checkCreatable(string) error { return nil }
