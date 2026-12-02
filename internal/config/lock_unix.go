//go:build unix

package config

import (
	"fmt"
	"os"
	"syscall"
)

// lockFile takes an exclusive advisory lock on path (created if needed), so
// the server and the local admin-key command never edit the config at once.
func lockFile(path string) (unlock func(), err error) {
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

// CheckOwner refuses to go on when the current user is not the owner of the
// config file: an edit by another user (sudo, root) would leave root-owned
// config, lock and git files that the server can no longer write.
func CheckOwner(path string) error { return checkOwner(path, os.Geteuid()) }

func checkOwner(path string, euid int) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || int(sys.Uid) == euid {
		return nil
	}
	return fmt.Errorf("%s is owned by uid %d but this command runs as uid %d; run it as the owner of the file (for example `docker compose exec` or `kubectl exec`), not through sudo", path, sys.Uid, euid)
}
