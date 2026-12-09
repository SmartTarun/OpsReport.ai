//go:build windows

package flock

import (
	"os"

	"golang.org/x/sys/windows"
)

// Windows byte-range locks are mandatory: a lock over the file's data would
// block reads and writes through every other handle, including this process's
// own os.ReadFile. Locking one byte at the highest offset, far beyond any real
// file size, gives advisory semantics: lockers exclude each other while data
// I/O is unaffected. Windows permits locking past end of file.
const (
	lockOffsetLow  = 0xFFFFFFFE
	lockOffsetHigh = 0x7FFFFFFF
)

func lockRange() *windows.Overlapped {
	return &windows.Overlapped{Offset: lockOffsetLow, OffsetHigh: lockOffsetHigh}
}

// Lock blocks until an exclusive lock on f is held.
func Lock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, lockRange())
}

// Unlock releases the lock.
func Unlock(f *os.File) error {
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, lockRange())
}
