//go:build unix

// Package flock provides an exclusive advisory file lock that the OS releases
// automatically when the holding process dies (no stale lock files).
package flock

import (
	"os"
	"syscall"
)

// Lock blocks until an exclusive lock on f is held.
func Lock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }

// Unlock releases the lock.
func Unlock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
