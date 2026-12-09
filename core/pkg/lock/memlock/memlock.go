// Package memlock is an in-process Locker for tests and single-node use.
package memlock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock"
)

type Option func(*Locker)

// WithClock injects a clock for deterministic lease tests.
func WithClock(now func() time.Time) Option { return func(l *Locker) { l.now = now } }

type Locker struct {
	mu     sync.Mutex
	now    func() time.Time
	leases map[string]lock.Info
}

var _ lock.Locker = (*Locker)(nil)

func New(opts ...Option) *Locker {
	l := &Locker{now: time.Now, leases: map[string]lock.Info{}}
	for _, o := range opts {
		o(l)
	}
	return l
}

func NewID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (l *Locker) Acquire(_ context.Context, res, holder string, ttl time.Duration) (lock.Info, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if cur, ok := l.leases[res]; ok && now.Before(cur.Expires) {
		return lock.Info{}, lock.ErrHeld
	}
	info := lock.Info{ID: NewID(), Resource: res, Holder: holder, Acquired: now, Expires: now.Add(ttl)}
	l.leases[res] = info
	return info, nil
}

func (l *Locker) Renew(_ context.Context, info lock.Info, ttl time.Duration) (lock.Info, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cur, ok := l.leases[info.Resource]
	if !ok || cur.ID != info.ID || !now.Before(cur.Expires) {
		return lock.Info{}, lock.ErrNotHeld
	}
	cur.Expires = now.Add(ttl)
	l.leases[info.Resource] = cur
	return cur, nil
}

func (l *Locker) Release(_ context.Context, info lock.Info) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if cur, ok := l.leases[info.Resource]; ok && cur.ID == info.ID {
		delete(l.leases, info.Resource)
	}
	return nil
}
