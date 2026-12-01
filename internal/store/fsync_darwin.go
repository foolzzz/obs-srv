package store

import (
	"os"
	"syscall"
)

// syncFile flushes f to the filesystem. os.File.Sync on macOS issues
// F_FULLFSYNC, which flushes the drive cache and stalls for hundreds of
// milliseconds at the tail; a plain fsync(2) matches what Linux gives us and
// is what git's own writeout path uses.
func syncFile(f *os.File) error {
	for {
		err := syscall.Fsync(int(f.Fd()))
		if err != syscall.EINTR {
			return err
		}
	}
}
