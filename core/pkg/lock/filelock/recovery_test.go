//go:build unix && lockrecovery

package filelock_test

// State-lock recovery suite. These tests use real processes and real time to
// prove a Terraform state lock never stays wedged after a crash.

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock/filelock"
)

const res = "tfstate/prod/network"

// TestHelperCrashWhileHolding is re-executed as a child process: it acquires
// the lock and dies with os.Exit, skipping every deferred release.
func TestHelperCrashWhileHolding(t *testing.T) {
	dir := os.Getenv("OPREL_CRASH_DIR")
	if dir == "" {
		t.Skip("helper process only")
	}
	l, err := filelock.New(dir)
	if err != nil {
		os.Exit(2)
	}
	if _, err := l.Acquire(context.Background(), res, "doomed-runner", 2*time.Second); err != nil {
		os.Exit(3)
	}
	os.Exit(0) // simulated SIGKILL mid-apply: no release
}

func TestRecoveryAfterHolderProcessCrash(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperCrashWhileHolding$")
	cmd.Env = append(os.Environ(), "OPREL_CRASH_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}

	l, err := filelock.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Acquire(context.Background(), res, "next", time.Minute); !errors.Is(err, lock.ErrHeld) {
		t.Fatalf("lease should still be live right after crash, got %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		_, err := l.Acquire(context.Background(), res, "next", time.Minute)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("lock never recovered after holder crash: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestExactlyOneWinnerUnderContention(t *testing.T) {
	dir := t.TempDir()
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, _ := filelock.New(dir) // separate instance per goroutine, shared dir
			if _, err := l.Acquire(context.Background(), res, "racer", time.Minute); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("want exactly 1 winner, got %d", wins.Load())
	}
}

func TestWithLockReleasesOnFailedApply(t *testing.T) {
	l, _ := filelock.New(t.TempDir())
	_ = lock.WithLock(context.Background(), l, res, "runner", time.Hour,
		func(context.Context, lock.Info) error { return errors.New("terraform apply: exit 1") })
	if _, err := l.Acquire(context.Background(), res, "next", time.Minute); err != nil {
		t.Fatalf("lock leaked after failed apply: %v", err)
	}
}
