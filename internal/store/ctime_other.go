//go:build !darwin && !linux

package store

import "syscall"

// ctimeNano is unavailable here; mtime and size still identify a file version.
func ctimeNano(*syscall.Stat_t) int64 { return 0 }
