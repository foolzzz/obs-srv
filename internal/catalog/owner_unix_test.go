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
	err := checkOwner(c.DataDir(), os.Geteuid()+1)
	if err == nil || !strings.Contains(err.Error(), "not through sudo") {
		t.Fatalf("other uid: %v", err)
	}
	// Before the data directory exists, its nearest existing parent counts.
	missing := filepath.Join(t.TempDir(), "x", "y")
	if err := checkOwner(missing, os.Geteuid()); err != nil {
		t.Fatalf("missing dir: %v", err)
	}
	if err := checkOwner(missing, os.Geteuid()+1); err == nil {
		t.Fatal("missing dir, other uid: no error")
	}
}
