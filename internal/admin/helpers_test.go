package admin

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/foolzzz/obs-srv/internal/catalog"
)

// testCatalog opens a catalog in a fresh data directory.
func testCatalog(t testing.TB) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Open(context.Background(), catalog.Options{
		DataDir: filepath.Join(t.TempDir(), "data"),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}
