// Package lease implements a fenced, TTL-based distributed lease with heartbeat.
//
// A lease guards one Terraform state (one key). Every successful acquisition by a
// new holder increments a monotonic fencing Token, so any action taken under an
// old lease can be detected as stale. Releases leave a tombstone (empty Holder)
// rather than deleting the record so the token never goes backwards.
//
// This package is Open-Core: it must not import anything under /enterprise.
package lease

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	// ErrHeld means another live holder owns the key.
	ErrHeld = errors.New("lease: held by another runner")
	// ErrLost means the caller no longer owns the lease (expired or taken over).
	ErrLost = errors.New("lease: lost")
)

// Lease is the persisted lease record.
type Lease struct {
	Key        string            `json:"key"`
	Holder     string            `json:"holder"`  // empty = free (tombstone)
	Token      uint64            `json:"token"`   // fencing token, monotonic per key
	Version    uint64            `json:"version"` // CAS version, bumped on every write
	TTL        time.Duration     `json:"ttl"`
	AcquiredAt time.Time         `json:"acquiredAt"`
	RenewedAt  time.Time         `json:"renewedAt"`
	ExpiresAt  time.Time         `json:"expiresAt"`
	Meta       map[string]string `json:"meta,omitempty"`

	// Takeover is set (not persisted) when Acquire displaced an expired holder.
	// Callers must then run recovery (e.g. clear a stale Terraform lock).
	Takeover bool   `json:"-"`
	Previous *Lease `json:"-"`
}

// Free reports whether nobody holds the lease at time now.
func (l Lease) Free(now time.Time) bool { return l.Holder == "" || !now.Before(l.ExpiresAt) }

// HeldError carries the current holder for diagnostics.
type HeldError struct{ Current Lease }

func (e *HeldError) Error() string {
	return fmt.Sprintf("%v: key=%s holder=%s token=%d expires=%s",
		ErrHeld, e.Current.Key, e.Current.Holder, e.Current.Token, e.Current.ExpiresAt.Format(time.RFC3339Nano))
}
func (e *HeldError) Unwrap() error { return ErrHeld }

// Store is a linearizable key/value store with compare-and-swap on Version.
// expectVersion 0 means "key must not exist".
type Store interface {
	Get(ctx context.Context, key string) (Lease, bool, error)
	CompareAndSwap(ctx context.Context, key string, expectVersion uint64, next Lease) (bool, error)
}

// Manager implements lease semantics on top of a Store.
type Manager struct {
	store Store
	now   func() time.Time
}

// Option configures a Manager.
type Option func(*Manager)

// WithClock injects a clock (tests).
func WithClock(now func() time.Time) Option { return func(m *Manager) { m.now = now } }

// NewManager returns a Manager.
func NewManager(s Store, opts ...Option) *Manager {
	m := &Manager{store: s, now: time.Now}
	for _, o := range opts {
		o(m)
	}
	return m
}

// Now exposes the manager's clock.
func (m *Manager) Now() time.Time { return m.now() }

const maxCASRetries = 64

// Acquire takes the lease for holder. Re-acquiring a lease you already hold is
// idempotent (same token, extended expiry). An expired lease is taken over with a
// new token and Takeover=true.
func (m *Manager) Acquire(ctx context.Context, key, holder string, ttl time.Duration) (Lease, error) {
	if holder == "" || ttl <= 0 {
		return Lease{}, errors.New("lease: holder and positive ttl required")
	}
	for i := 0; i < maxCASRetries; i++ {
		if err := ctx.Err(); err != nil {
			return Lease{}, err
		}
		cur, exists, err := m.store.Get(ctx, key)
		if err != nil {
			return Lease{}, err
		}
		now := m.now()
		var next Lease
		var takeover bool
		var prev *Lease
		switch {
		case exists && cur.Holder == holder && !cur.Free(now):
			next = cur
			next.RenewedAt, next.ExpiresAt, next.TTL = now, now.Add(ttl), ttl
		case exists && !cur.Free(now):
			return Lease{}, &HeldError{Current: cur}
		default:
			next = Lease{Key: key, Holder: holder, Token: cur.Token + 1, TTL: ttl,
				AcquiredAt: now, RenewedAt: now, ExpiresAt: now.Add(ttl)}
			if exists && cur.Holder != "" { // expired, never released
				takeover = true
				c := cur
				prev = &c
			}
		}
		next.Version = cur.Version + 1
		ok, err := m.store.CompareAndSwap(ctx, key, cur.Version, next)
		if err != nil {
			return Lease{}, err
		}
		if ok {
			next.Takeover, next.Previous = takeover, prev
			return next, nil
		}
	}
	return Lease{}, errors.New("lease: too much contention")
}

// Renew extends a lease the caller still owns.
func (m *Manager) Renew(ctx context.Context, l Lease) (Lease, error) {
	for i := 0; i < maxCASRetries; i++ {
		cur, exists, err := m.store.Get(ctx, l.Key)
		if err != nil {
			return Lease{}, err
		}
		now := m.now()
		if !exists || cur.Holder != l.Holder || cur.Token != l.Token || !now.Before(cur.ExpiresAt) {
			return Lease{}, ErrLost
		}
		next := cur
		next.RenewedAt, next.ExpiresAt, next.Version = now, now.Add(l.TTL), cur.Version+1
		ok, err := m.store.CompareAndSwap(ctx, l.Key, cur.Version, next)
		if err != nil {
			return Lease{}, err
		}
		if ok {
			return next, nil
		}
	}
	return Lease{}, errors.New("lease: too much contention")
}

// Release frees the lease if (and only if) the caller still holds this token.
// It is idempotent: releasing an already released or taken-over lease is a no-op.
func (m *Manager) Release(ctx context.Context, l Lease) error {
	for i := 0; i < maxCASRetries; i++ {
		cur, exists, err := m.store.Get(ctx, l.Key)
		if err != nil {
			return err
		}
		if !exists || cur.Holder != l.Holder || cur.Token != l.Token {
			return nil
		}
		next := Lease{Key: l.Key, Token: cur.Token, Version: cur.Version + 1, RenewedAt: m.now()}
		ok, err := m.store.CompareAndSwap(ctx, l.Key, cur.Version, next)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	return errors.New("lease: too much contention")
}
