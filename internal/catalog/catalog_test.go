package catalog

import (
	"context"
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func perm(t *testing.T, p string) fs.FileMode {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestOpenCreatesPrivateFiles(t *testing.T) {
	c, _ := newCatalog(t)
	fixture(t, c) // writes: the WAL files exist now
	if got := perm(t, c.DataDir()); got != 0o700 {
		t.Errorf("data dir mode = %o, want 700", got)
	}
	for _, p := range []string{c.Path(), c.Path() + "-wal", c.Path() + "-shm", c.Path() + ".lock"} {
		if got := perm(t, p); got != 0o600 {
			t.Errorf("%s mode = %o, want 600", filepath.Base(p), got)
		}
	}
	if filepath.Dir(c.Path()) != c.DataDir() || filepath.Base(c.Path()) != FileName {
		t.Errorf("catalog at %s, want %s/%s", c.Path(), c.DataDir(), FileName)
	}
}

func TestOpenTightensExistingPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, FileName)
	if err := os.WriteFile(db, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(db, 0o644); err != nil {
		t.Fatal(err)
	}
	openAt(t, dir, newClock().Now)
	if got := perm(t, dir); got&0o022 != 0 {
		t.Errorf("data dir mode = %o, still writable by others", got)
	}
	if got := perm(t, db); got != 0o600 {
		t.Errorf("catalog mode = %o, want 600", got)
	}
}

func TestOpenRejects(t *testing.T) {
	tests := []struct {
		name, dir, want string
	}{
		{"empty", "", "no data directory"},
		{"question mark", filepath.Join(t.TempDir(), "a?b"), "must not contain"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Open(context.Background(), Options{DataDir: tt.dir, Logger: quiet})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
	t.Run("catalog path is a directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, FileName), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(context.Background(), Options{DataDir: dir, Logger: quiet}); err == nil {
			t.Fatal("opened a directory as the catalog")
		}
	})
}

func TestMigrations(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	c := openAt(t, dir, newClock().Now)
	var v int
	if err := c.db.QueryRow(`SELECT version FROM schema_version`).Scan(&v); err != nil || v != SchemaVersion() {
		t.Fatalf("version = %d, %v; want %d", v, err, SchemaVersion())
	}
	c.Close()

	// Reopening is a no-op.
	c = openAt(t, dir, newClock().Now)
	var rows int
	if err := c.db.QueryRow(`SELECT count(*) FROM schema_version`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("schema_version rows = %d, %v", rows, err)
	}
	// A catalog from a newer version is refused.
	if _, err := c.db.Exec(`UPDATE schema_version SET version = ?`, SchemaVersion()+1); err != nil {
		t.Fatal(err)
	}
	c.Close()
	_, err := Open(context.Background(), Options{DataDir: dir, Logger: quiet})
	if err == nil || !strings.Contains(err.Error(), "newer obs-srv") {
		t.Fatalf("err = %v, want a refusal of the newer schema", err)
	}
}

// Several openers of one new file (separate pools, as separate processes
// would have) migrate it exactly once.
func TestConcurrentOpenMigratesOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := Open(context.Background(), Options{DataDir: dir, Logger: quiet})
			if err != nil {
				errs <- err
				return
			}
			c.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n, v int
	if err := db.QueryRow(`SELECT count(*), max(version) FROM schema_version`).Scan(&n, &v); err != nil {
		t.Fatal(err)
	}
	if n != 1 || v != SchemaVersion() {
		t.Fatalf("schema_version: %d rows, version %d", n, v)
	}
}

func TestPragmas(t *testing.T) {
	c, _ := newCatalog(t)
	conn, err := c.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, p := range []struct{ pragma, want string }{
		{"journal_mode", "wal"},
		{"foreign_keys", "1"},
		{"synchronous", "2"},
		{"busy_timeout", "10000"},
	} {
		var got string
		if err := conn.QueryRowContext(context.Background(), "PRAGMA "+p.pragma).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != p.want {
			t.Errorf("%s = %s, want %s", p.pragma, got, p.want)
		}
	}
}
