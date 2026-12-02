// Package catalog stores obs-srv's runtime configuration in a SQLite file:
// vaults and the spaces inside them, users, API keys, admin keys, admin
// accounts and the audit log.
//
// Every admin operation is one write transaction that also inserts its audit
// row, so a change and its record are committed together or not at all. The
// server serves an immutable Snapshot; a change prepares whatever can fail
// (through an Applier) before it commits and makes the new snapshot live only
// after the commit. Other processes (the local obs-srv commands) may write
// the same file at the same time: SQLite serialises the writers, and Watch
// notices their commits through PRAGMA data_version.
//
// Layout of the data directory (OBS_DATA_DIR, /data in the image):
//
//	<data>/obs-srv.db          the catalog (0600; the directory is the server's alone)
//	<data>/vaults/<name>/      one directory per vault, each its own git repository
//
// No vault directory may be the data directory or contain it: the catalog
// holds key and password hashes and must never be committed or archived with
// notes.
package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver: builds stay CGO_ENABLED=0
)

// FileName is the name of the catalog file in the data directory.
const FileName = "obs-srv.db"

// VaultsDir is the directory, inside the data directory, that holds the
// directories of vaults created without an explicit one.
const VaultsDir = "vaults"

// DefaultBusyTimeout is how long a writer waits for another one (in this or
// another process) before it fails.
const DefaultBusyTimeout = 10 * time.Second

// Options configure Open.
type Options struct {
	// DataDir is the data directory (OBS_DATA_DIR). The catalog is
	// <DataDir>/obs-srv.db; a vault added without a directory lives in
	// <DataDir>/vaults/<name>. It is created with mode 0700 when missing.
	DataDir string
	// BusyTimeout defaults to DefaultBusyTimeout.
	BusyTimeout time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
	// Logger defaults to slog.Default().
	Logger *slog.Logger
	// Hooks observe changes and refreshes (metrics). Each may be nil.
	Hooks Hooks

	// fileDir, when set, holds the catalog file instead of DataDir (seed
	// checks run on a scratch catalog but judge vaults against DataDir).
	fileDir string
}

// Hooks observe the catalog, for metrics.
type Hooks struct {
	// Change is called once per Change with its op and result ("ok", a
	// Kind, "apply_error" or "error").
	Change func(op, result string, d time.Duration)
	// Refresh is called when a refresh found a changed catalog, with the
	// result ("ok" or "error").
	Refresh func(result string)
}

// Catalog is an open catalog file.
type Catalog struct {
	db      *sql.DB
	fileDir string // holds the catalog file and backup scratch directories
	path    string // the catalog file
	dataDir string // the data directory vaults are judged against
	now     func() time.Time
	log     *slog.Logger
	hooks   Hooks

	// mu serialises changes and refreshes in this process, so a snapshot is
	// never applied out of order. Other processes are serialised by SQLite.
	mu      sync.Mutex
	wmu     sync.Mutex               // held while this process has a write transaction open; taken after mu
	applier Applier                  // guarded by mu
	cur     atomic.Pointer[Snapshot] // the applied snapshot; nil before the first Refresh
}

// Open opens (creating when needed) the catalog in o.DataDir, makes the data
// directory and the catalog files private, and brings the schema up to date.
func Open(ctx context.Context, o Options) (*Catalog, error) {
	if o.DataDir == "" {
		return nil, fmt.Errorf("catalog: no data directory")
	}
	dataDir, err := filepath.Abs(o.DataDir)
	if err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	fileDir := dataDir
	if o.fileDir != "" {
		fileDir = o.fileDir
	}
	if strings.ContainsAny(fileDir, "?#\x00") {
		return nil, fmt.Errorf("catalog: data directory %q must not contain '?', '#' or NUL", fileDir)
	}
	warn, err := ensurePrivateDir(fileDir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(fileDir, FileName)
	// Opening is serialised across processes: converting a new file to WAL
	// and migrating it can otherwise fail with SQLITE_BUSY at once (SQLite
	// does not wait when the lock request would deadlock).
	unlock, err := lockFile(path + ".lock")
	if err != nil {
		return nil, fmt.Errorf("catalog: lock %s: %w", path+".lock", err)
	}
	defer unlock()
	if err := ensurePrivateFiles(path); err != nil {
		return nil, err
	}
	busy := o.BusyTimeout
	if busy <= 0 {
		busy = DefaultBusyTimeout
	}
	// Writes begin IMMEDIATE (take the write lock up front: no deadlock when
	// two readers try to upgrade); read-only transactions stay deferred.
	// synchronous=FULL: a change that returned is on disk. The journal mode
	// is set once below; WAL is a property of the file.
	dsn := path + fmt.Sprintf("?_txlock=immediate&_busy_timeout=%d&_foreign_keys=1&_synchronous=FULL", busy.Milliseconds())
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("catalog: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(8)
	c := &Catalog{db: db, fileDir: fileDir, path: path, dataDir: dataDir, now: o.Now, log: o.Logger, hooks: o.Hooks}
	if c.now == nil {
		c.now = time.Now
	}
	if c.log == nil {
		c.log = slog.Default()
	}
	if warn != "" {
		c.log.Warn(warn, "dir", fileDir)
	}
	var mode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode = WAL`).Scan(&mode); err != nil || !strings.EqualFold(mode, "wal") {
		db.Close()
		return nil, fmt.Errorf("catalog: %s: cannot use WAL journal mode (got %q, %v); the data directory must be on a local filesystem", path, mode, err)
	}
	if err := c.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	// SQLite created the WAL files with the mode of the database file; make
	// sure no earlier run left them wider.
	if err := ensurePrivateFiles(path); err != nil {
		db.Close()
		return nil, err
	}
	c.removeStaleBackups()
	return c, nil
}

// Close closes the database.
func (c *Catalog) Close() error { return c.db.Close() }

// Path is the catalog file.
func (c *Catalog) Path() string { return c.path }

// DataDir is the data directory.
func (c *Catalog) DataDir() string { return c.dataDir }

// ensurePrivateDir creates dir (0700), or takes write access to an existing
// one away from group and others: only the server may create files next to
// the catalog. A directory this process does not own (the root of some
// volumes) cannot be changed; that is a warning, returned for the log: the
// catalog files themselves are private either way.
func ensurePrivateDir(dir string) (warning string, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("catalog: create %s: %w", dir, err)
	}
	st, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("catalog: %w", err)
	}
	if !st.IsDir() {
		return "", fmt.Errorf("catalog: %s is not a directory", dir)
	}
	if perm := st.Mode().Perm(); perm&0o022 != 0 {
		if err := os.Chmod(dir, perm&^0o022); err != nil {
			return "the data directory is writable by other users and cannot be changed by this process; make it writable by the server's user only", nil
		}
	}
	return "", nil
}

// ensurePrivateFiles creates the catalog file with mode 0600 when missing (so
// SQLite, which gives its WAL files the mode of the database file, never
// creates anything wider) and tightens the file and its WAL files to 0600.
func ensurePrivateFiles(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	f.Close()
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		st, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("catalog: %w", err)
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("catalog: %s is not a regular file", p)
		}
		if st.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(p, 0o600); err != nil {
				return fmt.Errorf("catalog: %s is readable by others and cannot be made private: %w", p, err)
			}
		}
	}
	return nil
}

// backupPrefix names the scratch directories of Backup.
const backupPrefix = ".backup-"

// staleBackupAge is how old a backup scratch directory must be before Open
// removes it: younger ones may belong to a backup running in another process
// (the server, while a local command opens the catalog).
const staleBackupAge = time.Hour

// removeStaleBackups removes scratch directories a crashed Backup left.
func (c *Catalog) removeStaleBackups() {
	entries, err := os.ReadDir(c.fileDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), backupPrefix) {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > staleBackupAge {
			_ = os.RemoveAll(filepath.Join(c.fileDir, e.Name()))
		}
	}
}

// fmtTime is the stored form of a time: RFC 3339 in UTC with nanoseconds, so
// that the text sorts like the time.
func fmtTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z07:00") }

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("catalog: bad time %q: %w", s, err)
	}
	return t.UTC(), nil
}
