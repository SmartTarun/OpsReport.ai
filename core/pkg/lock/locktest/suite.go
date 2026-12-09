// Package locktest is a reusable conformance suite. Every lock.Locker
// backend (open-core or enterprise) must pass it before it can be merged.
package locktest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock"
)

// Factory returns a fresh Locker and a function that advances its clock.
type Factory func(t *testing.T) (l lock.Locker, advance func(time.Duration))

// Run executes the conformance suite against the backend built by f.
func Run(t *testing.T, f Factory) {
	ctx := context.Background()
	const res = "tfstate/prod/network"

	t.Run("acquire then second holder is rejected", func(t *testing.T) {
		l, _ := f(t)
		if _, err := l.Acquire(ctx, res, "a", time.Minute); err != nil {
			t.Fatalf("acquire: %v", err)
		}
		if _, err := l.Acquire(ctx, res, "b", time.Minute); !errors.Is(err, lock.ErrHeld) {
			t.Fatalf("want ErrHeld, got %v", err)
		}
	})

	t.Run("release is idempotent", func(t *testing.T) {
		l, _ := f(t)
		info, err := l.Acquire(ctx, res, "a", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 3; i++ {
			if err := l.Release(ctx, info); err != nil {
				t.Fatalf("release #%d: %v", i, err)
			}
		}
		if _, err := l.Acquire(ctx, res, "b", time.Minute); err != nil {
			t.Fatalf("reacquire after release: %v", err)
		}
	})

	t.Run("stale release never frees another holder's lock", func(t *testing.T) {
		l, advance := f(t)
		old, _ := l.Acquire(ctx, res, "a", time.Second)
		advance(2 * time.Second)
		if _, err := l.Acquire(ctx, res, "b", time.Minute); err != nil {
			t.Fatalf("reclaim expired: %v", err)
		}
		if err := l.Release(ctx, old); err != nil {
			t.Fatalf("stale release must be a no-op, got %v", err)
		}
		if _, err := l.Acquire(ctx, res, "c", time.Minute); !errors.Is(err, lock.ErrHeld) {
			t.Fatalf("b's lock was released by a stale holder: %v", err)
		}
	})

	t.Run("expired lease is reclaimable", func(t *testing.T) {
		l, advance := f(t)
		l.Acquire(ctx, res, "crashed", time.Second)
		advance(time.Second + time.Millisecond)
		if _, err := l.Acquire(ctx, res, "b", time.Minute); err != nil {
			t.Fatalf("want reclaim, got %v", err)
		}
	})

	t.Run("renew extends lease and rejects non-holder", func(t *testing.T) {
		l, advance := f(t)
		info, _ := l.Acquire(ctx, res, "a", 2*time.Second)
		advance(time.Second)
		info, err := l.Renew(ctx, info, 2*time.Second)
		if err != nil {
			t.Fatalf("renew: %v", err)
		}
		advance(1500 * time.Millisecond)
		if _, err := l.Acquire(ctx, res, "b", time.Minute); !errors.Is(err, lock.ErrHeld) {
			t.Fatalf("renewed lease should still be held: %v", err)
		}
		bogus := info
		bogus.ID = "not-the-holder"
		if _, err := l.Renew(ctx, bogus, time.Minute); !errors.Is(err, lock.ErrNotHeld) {
			t.Fatalf("want ErrNotHeld, got %v", err)
		}
	})

	t.Run("independent resources do not contend", func(t *testing.T) {
		l, _ := f(t)
		if _, err := l.Acquire(ctx, "x", "a", time.Minute); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Acquire(ctx, "y", "b", time.Minute); err != nil {
			t.Fatal(err)
		}
	})
}

// FakeClock is a manually advanced clock for deterministic lease tests.
type FakeClock struct{ now time.Time }

func NewFakeClock() *FakeClock               { return &FakeClock{now: time.Unix(1_700_000_000, 0)} }
func (c *FakeClock) Now() time.Time          { return c.now }
func (c *FakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }
