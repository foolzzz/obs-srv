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

// CheckOwner refuses to go on when the current user does not own the data
// directory and the catalog files in it (or, before they exist, the nearest
// existing parent). A local command run as another user (sudo, root) would
// leave files the server cannot write, such as a root-owned WAL file.
func CheckOwner(dataDir string) error { return checkOwner(dataDir, os.Geteuid()) }

func checkOwner(dataDir string, euid int) error {
	path := filepath.Join(dataDir, FileName)
	for _, p := range []string{path, path + "-wal", path + "-shm", path + ".lock"} {
		if err := ownedBy(p, euid, true); err != nil {
			return err
		}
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
