package lease

import (
	"context"
	"errors"
	"sync"
	"time"
)

// KeepAlive heartbeats a lease in the background. Its Context is cancelled with
// cause ErrLost as soon as the lease can no longer be proven owned, so work bound
// to it (a terraform apply) is stopped before anyone else can take over.
type KeepAlive struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{}
	once   sync.Once

	mu  sync.Mutex
	cur Lease
}

// KeepAlive starts heartbeating l every interval (default TTL/3).
func (m *Manager) KeepAlive(parent context.Context, l Lease, interval time.Duration) *KeepAlive {
	if interval <= 0 {
		interval = l.TTL / 3
	}
	ctx, cancel := context.WithCancelCause(parent)
	k := &KeepAlive{ctx: ctx, cancel: cancel, done: make(chan struct{}), cur: l}
	go k.loop(m, interval)
	return k
}

func (k *KeepAlive) loop(m *Manager, interval time.Duration) {
	defer close(k.done)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-k.ctx.Done():
			return
		case <-t.C:
			cur := k.Current()
			// Use a context detached from cancellation of the work itself but
			// bounded so a hung store cannot outlive the lease.
			rctx, rcancel := context.WithDeadline(context.WithoutCancel(k.ctx), cur.ExpiresAt)
			next, err := m.Renew(rctx, cur)
			rcancel()
			if err != nil {
				if errors.Is(err, ErrLost) || !m.Now().Before(cur.ExpiresAt) {
					k.cancel(ErrLost)
					return
				}
				continue // transient store error; retry while still within TTL
			}
			k.mu.Lock()
			k.cur = next
			k.mu.Unlock()
		}
	}
}

// Context is cancelled when the lease is lost or Stop is called.
func (k *KeepAlive) Context() context.Context { return k.ctx }

// Current returns the latest renewed lease.
func (k *KeepAlive) Current() Lease {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.cur
}

// Stop halts heartbeating and waits for the loop to exit. Idempotent.
func (k *KeepAlive) Stop() {
	k.once.Do(func() { k.cancel(context.Canceled) })
	<-k.done
}
