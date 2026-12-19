package tfapply_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

type seen struct {
	mu sync.Mutex
	es []journal.Entry
}

func (s *seen) add(e journal.Entry) { s.mu.Lock(); s.es = append(s.es, e); s.mu.Unlock() }
func (s *seen) kinds() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var k []string
	for _, e := range s.es {
		k = append(k, string(e.Kind))
	}
	return strings.Join(k, " ")
}

// The pipeline shows the state lock live from these events: who took the
// lease, its token and expiry, and its release on every path.
func TestObserverSeesLockAcquiredAndReleasedOnFailure(t *testing.T) {
	e := newEnv(t)
	e.runner.apply = func(context.Context) tfapply.RunResult { return tfapply.RunResult{ExitCode: 1, Stderr: []byte("boom")} }
	var s seen
	req := e.req()
	req.Observe = s.add
	res, err := e.executor("runner-a").Apply(context.Background(), req)
	if err == nil || res.Status != tfapply.StatusFailed {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := s.kinds(); got != "lease.acquired apply.started apply.failed lease.released" {
		t.Fatalf("events %q", got)
	}
	first := s.es[0]
	if first.Holder != "runner-a" || first.LeaseToken != res.LeaseToken || first.Detail["expiresAt"] == "" || first.Detail["ttl"] == "" {
		t.Fatalf("acquired %+v", first)
	}
	e.leaseFree(t)
	// The acquire event is for the UI only: the journal is unchanged.
	if has(e.kinds(t), tfapply.KindLeaseAcquired) {
		t.Fatal("lease.acquired was journaled")
	}
}

func TestObserverSeesTakeoverAndForceUnlock(t *testing.T) {
	e := newEnv(t)
	if _, err := e.leases.Acquire(context.Background(), tfapply.LeaseKey("prod-payment-gateway"), "runner-dead", 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	e.runner.locked = &tfapply.StateLock{ID: "stale-lock", Who: "ci@runner-dead", Operation: "OperationTypeApply"}
	time.Sleep(150 * time.Millisecond)
	var s seen
	req := e.req()
	req.Observe = s.add
	if res, err := e.executor("runner-b").Apply(context.Background(), req); err != nil || res.Status != tfapply.StatusApplied {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := s.kinds(); got != "lease.acquired recovery.lease_takeover recovery.force_unlock apply.started apply.succeeded lease.released" {
		t.Fatalf("events %q", got)
	}
}

func TestObserverSeesRollbackUnderTheLease(t *testing.T) {
	e := newEnv(t)
	e.runner.apply = func(context.Context) tfapply.RunResult { return tfapply.RunResult{ExitCode: 1} }
	var s seen
	req := e.req()
	req.Observe = s.add
	req.Rollback = func(context.Context, lease.Lease) error { return nil }
	if res, _ := e.executor("runner-a").Apply(context.Background(), req); res.Status != tfapply.StatusRolledBack {
		t.Fatalf("res=%+v", res)
	}
	if got := s.kinds(); got != "lease.acquired apply.started apply.failed rollback.started rollback.succeeded lease.released" {
		t.Fatalf("events %q", got)
	}
}
