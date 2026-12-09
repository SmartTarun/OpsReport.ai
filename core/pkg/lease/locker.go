package lease

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock"
)

// AsLocker exposes a Manager through the repo-wide lock.Locker contract.
// lock.Info.ID carries the fencing token ("fence-<token>"), so a stale Info can
// never renew or release a newer holder's lease.
func AsLocker(m *Manager) lock.Locker { return locker{m} }

type locker struct{ m *Manager }

func toInfo(l Lease) lock.Info {
	return lock.Info{ID: "fence-" + strconv.FormatUint(l.Token, 10), Resource: l.Key, Holder: l.Holder,
		Acquired: l.AcquiredAt, Expires: l.ExpiresAt}
}

func fromInfo(i lock.Info, ttl time.Duration) (Lease, bool) {
	tok, err := strconv.ParseUint(strings.TrimPrefix(i.ID, "fence-"), 10, 64)
	if err != nil || !strings.HasPrefix(i.ID, "fence-") {
		return Lease{}, false
	}
	return Lease{Key: i.Resource, Holder: i.Holder, Token: tok, TTL: ttl}, true
}

func (x locker) Acquire(ctx context.Context, resource, holder string, ttl time.Duration) (lock.Info, error) {
	l, err := x.m.Acquire(ctx, resource, holder, ttl)
	if errors.Is(err, ErrHeld) {
		return lock.Info{}, fmt.Errorf("%w: %w", lock.ErrHeld, err)
	}
	return toInfo(l), err
}

func (x locker) Renew(ctx context.Context, info lock.Info, ttl time.Duration) (lock.Info, error) {
	l, ok := fromInfo(info, ttl)
	if !ok {
		return lock.Info{}, lock.ErrNotHeld
	}
	next, err := x.m.Renew(ctx, l)
	if errors.Is(err, ErrLost) {
		return lock.Info{}, fmt.Errorf("%w: %w", lock.ErrNotHeld, err)
	}
	return toInfo(next), err
}

func (x locker) Release(ctx context.Context, info lock.Info) error {
	l, ok := fromInfo(info, 0)
	if !ok {
		return nil
	}
	return x.m.Release(ctx, l)
}
