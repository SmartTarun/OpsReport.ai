// Package lock defines the state-lock contract used to guard Terraform state
// during promotion. Every backend must satisfy locktest.Run.
//
// Guarantees required of all backends:
//   - Release is idempotent and never frees a lock owned by a different lease.
//   - Leases expire, so a crashed holder can never wedge a state file forever.
package lock

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	// ErrHeld means another live lease owns the resource.
	ErrHeld = errors.New("lock: resource is held by another lease")
	// ErrNotHeld means the caller's lease is no longer the current owner.
	ErrNotHeld = errors.New("lock: lease is not the current holder")
)

// Info identifies one lease on one resource.
type Info struct {
	ID       string    `json:"id"`
	Resource string    `json:"resource"`
	Holder   string    `json:"holder"`
	Acquired time.Time `json:"acquired"`
	Expires  time.Time `json:"expires"`
}

// Locker is the public contract enterprise and third-party backends implement.
type Locker interface {
	Acquire(ctx context.Context, resource, holder string, ttl time.Duration) (Info, error)
	Renew(ctx context.Context, info Info, ttl time.Duration) (Info, error)
	// Release must return nil if info's lease is already gone or superseded.
	Release(ctx context.Context, info Info) error
}

// WithLock runs fn while holding resource. The lock is released when fn
// returns, fails, panics, or its context is cancelled. Release uses a context
// detached from ctx's cancellation so a cancelled rollout still unlocks.
func WithLock(ctx context.Context, l Locker, resource, holder string, ttl time.Duration,
	fn func(context.Context, Info) error) (err error) {
	info, err := l.Acquire(ctx, resource, holder, ttl)
	if err != nil {
		return fmt.Errorf("acquire %s: %w", resource, err)
	}
	defer func() {
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if rerr := l.Release(relCtx, info); rerr != nil {
			err = errors.Join(err, fmt.Errorf("release %s: %w", resource, rerr))
		}
	}()
	return fn(ctx, info)
}
