package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/catalog"
)

// external opens the catalog of the data directory root on a connection of
// its own, as a local obs-srv command would: the running server sees its
// commits through its watcher (or Control.Reload). now, if set, is its clock.
func external(t testing.TB, root string, now func() time.Time) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Open(context.Background(), catalog.Options{DataDir: root, Now: now, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// catalogState fingerprints the whole catalog of root: content and audit.
func catalogState(t testing.TB, root string) string {
	t.Helper()
	c := external(t, root, nil)
	s, err := c.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.ListAudit(context.Background(), catalog.MaxAuditPage, 0)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%s/%d", s.Hash, len(a))
}

// vaultDir is where a vault created without a directory lives.
func vaultDir(root, name string) string { return filepath.Join(root, catalog.VaultsDir, name) }

// catalogLocal is the actor of local commands.
var catalogLocal = catalog.Local
