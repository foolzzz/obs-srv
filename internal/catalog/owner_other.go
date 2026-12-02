//go:build !unix

package catalog

// CheckOwner is a no-op where file owners are not checked.
func CheckOwner(string) error { return nil }
