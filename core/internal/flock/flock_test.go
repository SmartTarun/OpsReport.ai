package flock

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func openRW(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// The lock must be advisory: while held, other handles can still read and
// write the file's data. Windows byte-range locks are mandatory, so a lock
// over the file's data would block these reads.
func TestLockedFileRemainsReadableAndWritable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := openRW(t, path)
	if err := Lock(f); err != nil {
		t.Fatal(err)
	}
	defer Unlock(f) //nolint:errcheck

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read while locked: %v", err)
	}
	if string(b) != "hello\n" {
		t.Fatalf("read %q", b)
	}
	if _, err := f.WriteAt([]byte("HELLO\n"), 0); err != nil {
		t.Fatalf("write while locked: %v", err)
	}
}

// A second handle must not acquire the lock until the first releases it.
func TestLockExcludesOtherHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	a, b := openRW(t, path), openRW(t, path)
	if err := Lock(a); err != nil {
		t.Fatal(err)
	}
	acquired := make(chan error, 1)
	go func() { acquired <- Lock(b) }()

	select {
	case <-acquired:
		t.Fatal("second handle acquired a held lock")
	case <-time.After(150 * time.Millisecond):
	}
	if err := Unlock(a); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatal(err)
		}
		Unlock(b) //nolint:errcheck
	case <-time.After(5 * time.Second):
		t.Fatal("second handle never acquired the released lock")
	}
}
