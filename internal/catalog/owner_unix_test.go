//go:build unix

package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckOwner(t *testing.T) {
	c, _ := newCatalog(t)
	if err := checkOwner(c.DataDir(), os.Geteuid()); err != nil {
		t.Fatalf("owner: %v", err)
	}
	// Existing catalog files must belong to the caller.
	err := checkOwner(c.DataDir(), os.Geteuid()+1)
	if err == nil || !strings.Contains(err.Error(), "not through sudo") {
		t.Fatalf("other uid: %v", err)
	}
	// No catalog yet: a non-root caller may create one (the directory may
	// belong to someone else, like the root of a volume) ...
	missing := filepath.Join(t.TempDir(), "x", "y")
	if err := checkOwner(missing, os.Geteuid()+1); err != nil {
		t.Fatalf("missing catalog, non-root caller: %v", err)
	}
	// ... but root may not create one in a directory it does not own.
	if os.Geteuid() != 0 {
		if err := checkOwner(missing, 0); err == nil {
			t.Fatal("root may create a catalog in someone else's directory")
		}
	}
}
