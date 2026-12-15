package lease_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
)

// fakeClock is a manually advanced clock shared by manager instances.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type storeFactory func(t *testing.T) lease.Store

func stores() map[string]storeFactory {
	return map[string]storeFactory{
		"mem": func(t *testing.T) lease.Store { return lease.NewMemStore() },
		"file": func(t *testing.T) lease.Store {
			s, err := lease.NewFileStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
	}
}

// TestStoreContract runs the same lease semantics against every Store backend.
func TestStoreContract(t *testing.T) {
	for name, mk := range stores() {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			const key = "tfstate/prod-payment-gateway"
			const ttl = 30 * time.Second

			newMgr := func(s lease.Store, c *fakeClock) *lease.Manager {
				return lease.NewManager(s, lease.WithClock(c.Now))
			}

			t.Run("acquire free key issues token 1", func(t *testing.T) {
				c := newFakeClock()
				m := newMgr(mk(t), c)
				l, err := m.Acquire(ctx, key, "runner-a", ttl)
				if err != nil {
					t.Fatal(err)
				}
				if l.Token != 1 || l.Holder != "runner-a" || !l.ExpiresAt.Equal(c.Now().Add(ttl)) {
					t.Fatalf("unexpected lease %+v", l)
				}
				if l.Takeover {
					t.Fatal("fresh acquire must not be a takeover")
				}
			})

			t.Run("contention returns ErrHeld with current holder", func(t *testing.T) {
				c := newFakeClock()
				m := newMgr(mk(t), c)
				if _, err := m.Acquire(ctx, key, "runner-a", ttl); err != nil {
					t.Fatal(err)
				}
				_, err := m.Acquire(ctx, key, "runner-b", ttl)
				var held *lease.HeldError
				if !errors.As(err, &held) || !errors.Is(err, lease.ErrHeld) {
					t.Fatalf("want HeldError, got %v", err)
				}
				if held.Current.Holder != "runner-a" {
					t.Fatalf("holder = %q", held.Current.Holder)
				}
			})

			t.Run("same holder re-acquire is idempotent and keeps token", func(t *testing.T) {
				c := newFakeClock()
				m := newMgr(mk(t), c)
				a, _ := m.Acquire(ctx, key, "runner-a", ttl)
				c.Advance(5 * time.Second)
				b, err := m.Acquire(ctx, key, "runner-a", ttl)
				if err != nil {
					t.Fatal(err)
				}
				if b.Token != a.Token {
					t.Fatalf("token changed %d -> %d", a.Token, b.Token)
				}
				if !b.ExpiresAt.After(a.ExpiresAt) {
					t.Fatal("re-acquire should extend expiry")
				}
			})

			t.Run("expired lease is taken over with a higher fencing token", func(t *testing.T) {
				c := newFakeClock()
				m := newMgr(mk(t), c)
				a, _ := m.Acquire(ctx, key, "runner-a", ttl)
				c.Advance(ttl + time.Second)
				b, err := m.Acquire(ctx, key, "runner-b", ttl)
				if err != nil {
					t.Fatal(err)
				}
				if b.Token <= a.Token {
					t.Fatalf("fencing token must increase: %d -> %d", a.Token, b.Token)
				}
				if !b.Takeover || b.Previous == nil || b.Previous.Holder != "runner-a" {
					t.Fatalf("takeover must report previous holder: %+v", b)
				}
			})

			t.Run("renew extends; renew after takeover is ErrLost", func(t *testing.T) {
				c := newFakeClock()
				m := newMgr(mk(t), c)
				a, _ := m.Acquire(ctx, key, "runner-a", ttl)
				c.Advance(10 * time.Second)
				a2, err := m.Renew(ctx, a)
				if err != nil {
					t.Fatal(err)
				}
				if !a2.ExpiresAt.Equal(c.Now().Add(ttl)) {
					t.Fatal("renew did not extend")
				}
				c.Advance(ttl + time.Second)
				if _, err := m.Acquire(ctx, key, "runner-b", ttl); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Renew(ctx, a2); !errors.Is(err, lease.ErrLost) {
					t.Fatalf("want ErrLost, got %v", err)
				}
			})

			t.Run("renew of an expired but not yet taken lease is ErrLost", func(t *testing.T) {
				c := newFakeClock()
				m := newMgr(mk(t), c)
				a, _ := m.Acquire(ctx, key, "runner-a", ttl)
				c.Advance(ttl + time.Second)
				if _, err := m.Renew(ctx, a); !errors.Is(err, lease.ErrLost) {
					t.Fatalf("want ErrLost, got %v", err)
				}
			})

			t.Run("release is idempotent and never frees someone else's lease", func(t *testing.T) {
				c := newFakeClock()
				s := mk(t)
				m := newMgr(s, c)
				a, _ := m.Acquire(ctx, key, "runner-a", ttl)
				if err := m.Release(ctx, a); err != nil {
					t.Fatal(err)
				}
				if err := m.Release(ctx, a); err != nil {
					t.Fatalf("second release must be a no-op, got %v", err)
				}
				b, err := m.Acquire(ctx, key, "runner-b", ttl)
				if err != nil {
					t.Fatal(err)
				}
				if err := m.Release(ctx, a); err != nil { // stale handle
					t.Fatal(err)
				}
				cur, ok, _ := s.Get(ctx, key)
				if !ok || cur.Holder != "runner-b" || cur.Token != b.Token {
					t.Fatalf("stale release freed another holder's lease: %+v", cur)
				}
			})

			t.Run("tokens stay monotonic across release", func(t *testing.T) {
				c := newFakeClock()
				m := newMgr(mk(t), c)
				var last uint64
				for i := 0; i < 5; i++ {
					l, err := m.Acquire(ctx, key, "runner-a", ttl)
					if err != nil {
						t.Fatal(err)
					}
					if l.Token <= last {
						t.Fatalf("token went backwards: %d after %d", l.Token, last)
					}
					last = l.Token
					_ = m.Release(ctx, l)
				}
			})

			t.Run("concurrent acquirers: exactly one wins", func(t *testing.T) {
				c := newFakeClock()
				s := mk(t)
				var wins atomic.Int32
				var wg sync.WaitGroup
				for i := 0; i < 16; i++ {
					wg.Add(1)
					go func(i int) {
						defer wg.Done()
						m := newMgr(s, c)
						if _, err := m.Acquire(ctx, key, "runner-"+string(rune('a'+i)), ttl); err == nil {
							wins.Add(1)
						} else if !errors.Is(err, lease.ErrHeld) {
							t.Error(err)
						}
					}(i)
				}
				wg.Wait()
				if wins.Load() != 1 {
					t.Fatalf("winners = %d", wins.Load())
				}
			})
		})
	}
}

// Separate FileStore instances over one directory model separate runner processes.
func TestFileStoreAcrossInstances(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s, err := lease.NewFileStore(dir)
			if err != nil {
				t.Error(err)
				return
			}
			m := lease.NewManager(s)
			if _, err := m.Acquire(ctx, "k", filepath.Join("r", string(rune('a'+i))), time.Minute); err == nil {
				wins.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("winners = %d", wins.Load())
	}
}

func TestKeepAliveRenewsAndSignalsLoss(t *testing.T) {
	ctx := context.Background()
	s := lease.NewMemStore()
	m := lease.NewManager(s)
	l, err := m.Acquire(ctx, "k", "runner-a", 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	ka := m.KeepAlive(ctx, l, 50*time.Millisecond)
	time.Sleep(600 * time.Millisecond) // two TTLs: would have expired without heartbeat
	if ka.Context().Err() != nil {
		t.Fatal("lease lost despite heartbeat")
	}
	if cur := ka.Current(); !cur.ExpiresAt.After(l.ExpiresAt) {
		t.Fatal("heartbeat did not extend expiry")
	}

	// Simulate an operator/other process stealing the key (fencing token changes).
	// The heartbeat can renew between our read and our CAS, so retry on a lost
	// race instead of assuming the version we read is still current.
	stole := false
	for i := 0; i < 50 && !stole; i++ {
		cur, _, err := s.Get(ctx, "k")
		if err != nil {
			t.Fatal(err)
		}
		next := cur
		next.Holder, next.Token, next.Version = "intruder", cur.Token+1, cur.Version+1
		if stole, err = s.CompareAndSwap(ctx, "k", cur.Version, next); err != nil {
			t.Fatal(err)
		}
	}
	if !stole {
		t.Fatal("steal never won the CAS race against the heartbeat")
	}
	select {
	case <-ka.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("keepalive did not report lease loss")
	}
	if !errors.Is(context.Cause(ka.Context()), lease.ErrLost) {
		t.Fatalf("cause = %v", context.Cause(ka.Context()))
	}
	ka.Stop()
}

func TestKeepAliveStopIsIdempotent(t *testing.T) {
	m := lease.NewManager(lease.NewMemStore())
	l, _ := m.Acquire(context.Background(), "k", "a", time.Second)
	ka := m.KeepAlive(context.Background(), l, 100*time.Millisecond)
	ka.Stop()
	ka.Stop()
}
