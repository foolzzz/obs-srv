package catalog

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// BackupFile is a consistent copy of the catalog in a private scratch
// directory. Read it, then Close it: Close removes the copy.
type BackupFile struct {
	*os.File
	Size int64
	dir  string
}

// Close closes and removes the copy.
func (b *BackupFile) Close() error {
	err := b.File.Close()
	if rerr := os.RemoveAll(b.dir); err == nil {
		err = rerr
	}
	return err
}

// Backup makes a consistent online copy of the catalog (VACUUM INTO, which
// does not block writers) in a new 0700 directory next to the catalog,
// records the audit row catalog.backup by a, and returns the copy open for
// reading. The copy holds key and password hashes.
func (c *Catalog) Backup(ctx context.Context, a Actor) (*BackupFile, error) {
	ctx = context.WithoutCancel(ctx)
	dir, err := os.MkdirTemp(c.fileDir, backupPrefix+"*")
	if err != nil {
		return nil, fmt.Errorf("catalog: backup: %w", err)
	}
	fail := func(err error) (*BackupFile, error) {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	dst := filepath.Join(dir, FileName)
	if _, err := c.db.ExecContext(ctx, `VACUUM INTO ?`, dst); err != nil {
		return fail(fmt.Errorf("catalog: backup: %w", err))
	}
	if err := os.Chmod(dst, 0o600); err != nil {
		return fail(fmt.Errorf("catalog: backup: %w", err))
	}
	f, err := os.Open(dst)
	if err != nil {
		return fail(fmt.Errorf("catalog: backup: %w", err))
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return fail(fmt.Errorf("catalog: backup: %w", err))
	}
	if err := c.Record(ctx, a, "catalog.backup", "", map[string]any{"bytes": st.Size()}); err != nil {
		f.Close()
		return fail(err)
	}
	return &BackupFile{File: f, Size: st.Size(), dir: dir}, nil
}
