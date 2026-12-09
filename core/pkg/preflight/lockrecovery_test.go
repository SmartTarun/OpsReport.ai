//go:build lockrecovery

package preflight_test

import (
	"context"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/preflight"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

func stores(t *testing.T) map[string]lease.Store {
	fs, err := lease.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return map[string]lease.Store{"mem": lease.NewMemStore(), "file": fs}
}

// A runner that crashed mid-apply leaves an expired lease. Preflight must call
// it recoverable (not busy), must not touch it, and the next apply must be able
// to take it over.
func TestStaleLeaseFromCrashedRunnerIsRecoverableAndUntouched(t *testing.T) {
	for name, st := range stores(t) {
		t.Run(name, func(t *testing.T) {
			sb, s, _ := sealed(t)
			ctx := context.Background()
			now := t0
			clock := func() time.Time { return now }
			m := lease.NewManager(st, lease.WithClock(clock))
			crashed, err := m.Acquire(ctx, tfapply.LeaseKey("prod-eu"), "runner-a", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			now = now.Add(2 * time.Minute) // runner-a died; lease expired

			o := opts(s)
			o.Leases, o.Now = st, clock
			rep, err := preflight.Run(ctx, sb, o)
			if err != nil {
				t.Fatal(err)
			}
			if !rep.Ready || rep.Busy || status(rep, "lock.lease", "prod-eu") != preflight.Warn {
				t.Fatalf("stale lease must be recoverable: %+v", rep)
			}
			after, _, _ := st.Get(ctx, tfapply.LeaseKey("prod-eu"))
			if after.Version != crashed.Version || after.Holder != "runner-a" {
				t.Fatalf("preflight mutated the lease: before %+v after %+v", crashed, after)
			}
			if _, ok, _ := st.Get(ctx, tfapply.LeaseKey("prod-us")); ok {
				t.Fatal("preflight created a lease record")
			}
			taken, err := m.Acquire(ctx, tfapply.LeaseKey("prod-eu"), "runner-b", time.Minute)
			if err != nil || !taken.Takeover || taken.Token <= crashed.Token {
				t.Fatalf("apply could not take over after preflight: %+v %v", taken, err)
			}
		})
	}
}

func TestLiveLeaseIsBusy(t *testing.T) {
	for name, st := range stores(t) {
		t.Run(name, func(t *testing.T) {
			sb, s, _ := sealed(t)
			ctx := context.Background()
			m := lease.NewManager(st, lease.WithClock(func() time.Time { return t0 }))
			held, err := m.Acquire(ctx, tfapply.LeaseKey("prod-us"), "runner-a", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			o := opts(s)
			o.Leases = st
			rep, _ := preflight.Run(ctx, sb, o)
			if rep.Ready || !rep.Busy || status(rep, "lock.lease", "prod-us") != preflight.Fail || status(rep, "lock.lease", "prod-eu") != preflight.Pass {
				t.Fatalf("%+v", rep.Checks)
			}
			// Holder releases (apply finished or rolled back): preflight is ready again.
			if err := m.Release(ctx, held); err != nil {
				t.Fatal(err)
			}
			rep, _ = preflight.Run(ctx, sb, o)
			if !rep.Ready || rep.Busy {
				t.Fatalf("released lease still blocks: %+v", rep.Checks)
			}
		})
	}
}

// Cancelling preflight part-way must leave no lease state behind.
func TestCancelledPreflightLeavesNoState(t *testing.T) {
	sb, s, _ := sealed(t)
	st := lease.NewMemStore()
	o := opts(s)
	o.Leases = st
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := preflight.Run(ctx, sb, o); err == nil {
		t.Fatal("expected context error")
	}
	for _, ws := range []string{"prod-eu", "prod-us"} {
		if _, ok, _ := st.Get(context.Background(), tfapply.LeaseKey(ws)); ok {
			t.Fatalf("lease record for %s after cancelled preflight", ws)
		}
	}
}
