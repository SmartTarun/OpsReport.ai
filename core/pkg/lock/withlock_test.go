package lock_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock/memlock"
)

func held(t *testing.T, l lock.Locker, res string) bool {
	t.Helper()
	info, err := l.Acquire(context.Background(), res, "probe", time.Minute)
	if errors.Is(err, lock.ErrHeld) {
		return true
	}
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Release(context.Background(), info)
	return false
}

func TestWithLockReleasesOnSuccess(t *testing.T) {
	l := memlock.New()
	if err := lock.WithLock(context.Background(), l, "r", "h", time.Minute,
		func(context.Context, lock.Info) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if held(t, l, "r") {
		t.Fatal("lock leaked after success")
	}
}

func TestWithLockReleasesOnError(t *testing.T) {
	l := memlock.New()
	boom := errors.New("apply failed")
	err := lock.WithLock(context.Background(), l, "r", "h", time.Minute,
		func(context.Context, lock.Info) error { return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("want boom, got %v", err)
	}
	if held(t, l, "r") {
		t.Fatal("lock leaked after failure")
	}
}

func TestWithLockReleasesOnPanic(t *testing.T) {
	l := memlock.New()
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic must propagate")
			}
		}()
		_ = lock.WithLock(context.Background(), l, "r", "h", time.Minute,
			func(context.Context, lock.Info) error { panic("provider crashed") })
	}()
	if held(t, l, "r") {
		t.Fatal("lock leaked after panic")
	}
}

func TestWithLockReleasesWhenContextCancelled(t *testing.T) {
	l := memlock.New()
	ctx, cancel := context.WithCancel(context.Background())
	_ = lock.WithLock(ctx, l, "r", "h", time.Minute, func(ctx context.Context, _ lock.Info) error {
		cancel()
		return ctx.Err()
	})
	if held(t, l, "r") {
		t.Fatal("lock leaked after cancellation")
	}
}

func TestWithLockDoesNotRunFnWhenHeld(t *testing.T) {
	l := memlock.New()
	l.Acquire(context.Background(), "r", "other", time.Minute)
	ran := false
	err := lock.WithLock(context.Background(), l, "r", "h", time.Minute,
		func(context.Context, lock.Info) error { ran = true; return nil })
	if !errors.Is(err, lock.ErrHeld) || ran {
		t.Fatalf("err=%v ran=%v", err, ran)
	}
}
