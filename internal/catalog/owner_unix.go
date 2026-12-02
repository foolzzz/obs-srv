//go:build unix

package catalog

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// CheckOwner refuses to go on when a local command would leave files in the
// data directory that the server cannot use: the catalog files (when they
// exist) must belong to the current user, and root may not create a catalog
// in a directory it does not own (a new catalog file would be root's). Run
// the command as the server's user (docker compose exec, kubectl exec), not
// through sudo.
func CheckOwner(dataDir string) error { return checkOwner(dataDir, os.Geteuid()) }

func checkOwner(dataDir string, euid int) error {
	path := filepath.Join(dataDir, FileName)
	_, err := os.Lstat(path)
	exists := err == nil
	for _, p := range []string{path, path + "-wal", path + "-shm", path + ".lock"} {
		if err := ownedBy(p, euid, true); err != nil {
			return err
		}
	}
	if exists || euid != 0 {
		return nil
	}
	dir := dataDir
	for {
		err := ownedBy(dir, euid, false)
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

// ownedBy checks the owner of p; a missing p is fine when missingOK, and
// otherwise reported as fs.ErrNotExist.
func ownedBy(p string, euid int, missingOK bool) error {
	st, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		if missingOK {
			return nil
		}
		return err
	}
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || int(sys.Uid) == euid {
		return nil
	}
	return fmt.Errorf("%s is owned by uid %d but this command runs as uid %d; run it as the owner (for example with `docker compose exec` or `kubectl exec`), not through sudo", p, sys.Uid, euid)
}

// lockFile takes an exclusive advisory lock on path (created 0600 when
// missing) and returns its release.
func lockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// checkCreatable reports why dir cannot be used as a vault directory by this
// process: an existing dir must be a writable directory; for a missing one,
// its nearest existing parent must be. Nothing is created.
func checkCreatable(dir string) error {
	p := dir
	for {
		st, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			parent := filepath.Dir(p)
			if parent == p {
				return fmt.Errorf("%s: no existing parent directory", dir)
			}
			p = parent
			continue
		}
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return fmt.Errorf("%s is not a directory", p)
		}
		if err := syscall.Access(p, 0x2|0x1); err != nil { // W_OK|X_OK
			if p == dir {
				return fmt.Errorf("%s is not writable by this user: %w", dir, err)
			}
			return fmt.Errorf("%s cannot be created: %s is not writable by this user: %w", dir, p, err)
		}
		return nil
	}
}
