package tfapply_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

// scriptedRunner fakes the terraform CLI in-process.
type scriptedRunner struct {
	mu       sync.Mutex
	calls    [][]string
	apply    func(ctx context.Context) tfapply.RunResult
	locked   *tfapply.StateLock // simulated backend lock
	unlocked []string
}

func (r *scriptedRunner) Run(ctx context.Context, dir string, args ...string) (tfapply.RunResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, args)
	r.mu.Unlock()
	switch args[0] {
	case "apply":
		if r.apply == nil {
			return tfapply.RunResult{}, nil
		}
		return r.apply(ctx), nil
	case "plan": // lock probe
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.locked != nil {
			return tfapply.RunResult{ExitCode: 1, Stderr: []byte(lockErr(*r.locked))}, nil
		}
		return tfapply.RunResult{}, nil
	case "force-unlock":
		r.mu.Lock()
		defer r.mu.Unlock()
		id := args[len(args)-1]
		if r.locked == nil || r.locked.ID != id {
			return tfapply.RunResult{ExitCode: 1, Stderr: []byte("Failed to unlock state")}, nil
		}
		r.locked = nil
		r.unlocked = append(r.unlocked, id)
		return tfapply.RunResult{}, nil
	}
	return tfapply.RunResult{ExitCode: 1}, nil
}

func (r *scriptedRunner) count(verb string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if c[0] == verb {
			n++
		}
	}
	return n
}

func lockErr(l tfapply.StateLock) string {
	return `
Error: Error acquiring the state lock

Error message: ConditionalCheckFailedException: The conditional request failed
Lock Info:
  ID:        ` + l.ID + `
  Path:      bucket/prod/terraform.tfstate
  Operation: ` + l.Operation + `
  Who:       ` + l.Who + `
  Version:   1.9.8
  Created:   2026-12-09 10:00:00.000000000 +0000 UTC
  Info:

Terraform acquires a state lock to protect the state from being written
by multiple users at the same time.`
}

type env struct {
	dir     string
	plan    string
	digest  string
	store   lease.Store
	leases  *lease.Manager
	journal *journal.Journal
	runner  *scriptedRunner
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	plan := filepath.Join(dir, "tfplan")
	body := []byte("saved-plan-bytes")
	if err := os.WriteFile(plan, body, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	j, err := journal.Open(filepath.Join(dir, "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	s := lease.NewMemStore()
	return &env{dir: dir, plan: plan, digest: "sha256:" + hex.EncodeToString(sum[:]),
		store: s, leases: lease.NewManager(s), journal: j, runner: &scriptedRunner{}}
}

func (e *env) executor(holder string) *tfapply.Executor {
	return tfapply.New(tfapply.Config{
		Leases: e.leases, Journal: e.journal, Runner: e.runner, Holder: holder,
		TTL: 400 * time.Millisecond, Heartbeat: 50 * time.Millisecond,
		TakeoverGrace: 50 * time.Millisecond, CleanupTimeout: 2 * time.Second,
	})
}

func (e *env) req() tfapply.Request {
	return tfapply.Request{Workspace: "prod-payment-gateway", Dir: e.dir, PlanFile: e.plan, PlanDigest: e.digest}
}

func (e *env) leaseFree(t *testing.T) {
	t.Helper()
	l, ok, err := e.store.Get(context.Background(), tfapply.LeaseKey("prod-payment-gateway"))
	if err != nil {
		t.Fatal(err)
	}
	if ok && l.Holder != "" {
		t.Fatalf("lease still held: %+v", l)
	}
}

func (e *env) kinds(t *testing.T) []journal.Kind {
	t.Helper()
	all, err := journal.ReadAll(e.journal.Path())
	if err != nil {
		t.Fatal(err)
	}
	var k []journal.Kind
	for _, a := range all {
		k = append(k, a.Kind)
	}
	return k
}

func has(ks []journal.Kind, k journal.Kind) bool {
	for _, x := range ks {
		if x == k {
			return true
		}
	}
	return false
}

func TestApplySuccessReleasesLease(t *testing.T) {
	e := newEnv(t)
	res, err := e.executor("runner-a").Apply(context.Background(), e.req())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != tfapply.StatusApplied || res.LeaseToken == 0 {
		t.Fatalf("res = %+v", res)
	}
	e.leaseFree(t)
	ks := e.kinds(t)
	if !has(ks, journal.KindApplyStarted) || !has(ks, journal.KindApplySucceeded) || !has(ks, journal.KindLeaseReleased) {
		t.Fatalf("journal = %v", ks)
	}
	// The apply must use the saved plan and Terraform's own lock with no wait.
	got := strings.Join(e.runner.calls[0], " ")
	if !strings.Contains(got, "-lock=true") || !strings.HasSuffix(got, e.plan) {
		t.Fatalf("apply args = %q", got)
	}
}

func TestApplyIsIdempotent(t *testing.T) {
	e := newEnv(t)
	x := e.executor("runner-a")
	if _, err := x.Apply(context.Background(), e.req()); err != nil {
		t.Fatal(err)
	}
	res, err := e.executor("runner-b").Apply(context.Background(), e.req())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != tfapply.StatusSkipped {
		t.Fatalf("second apply status = %s", res.Status)
	}
	if n := e.runner.count("apply"); n != 1 {
		t.Fatalf("terraform apply ran %d times", n)
	}
	e.leaseFree(t)
}

func TestFailedApplyCanBeRetried(t *testing.T) {
	e := newEnv(t)
	e.runner.apply = func(context.Context) tfapply.RunResult { return tfapply.RunResult{ExitCode: 1} }
	res, err := e.executor("runner-a").Apply(context.Background(), e.req())
	if err == nil || res.Status != tfapply.StatusFailed {
		t.Fatalf("want failure, got %+v %v", res, err)
	}
	e.leaseFree(t)
	e.runner.apply = nil
	res, err = e.executor("runner-a").Apply(context.Background(), e.req())
	if err != nil || res.Status != tfapply.StatusApplied {
		t.Fatalf("retry: %+v %v", res, err)
	}
}

func TestPlanDigestMismatchRefusedBeforeLocking(t *testing.T) {
	e := newEnv(t)
	r := e.req()
	r.PlanDigest = "sha256:deadbeef"
	_, err := e.executor("runner-a").Apply(context.Background(), r)
	if !errors.Is(err, tfapply.ErrPlanDigestMismatch) {
		t.Fatalf("err = %v", err)
	}
	if len(e.runner.calls) != 0 {
		t.Fatal("terraform must not run")
	}
	if _, ok, _ := e.store.Get(context.Background(), tfapply.LeaseKey("prod-payment-gateway")); ok {
		t.Fatal("no lease should have been taken")
	}
}

func TestBusyWhenAnotherRunnerHoldsLiveLease(t *testing.T) {
	e := newEnv(t)
	if _, err := e.leases.Acquire(context.Background(), tfapply.LeaseKey("prod-payment-gateway"), "runner-x", time.Minute); err != nil {
		t.Fatal(err)
	}
	_, err := e.executor("runner-a").Apply(context.Background(), e.req())
	if !errors.Is(err, tfapply.ErrBusy) || !errors.Is(err, lease.ErrHeld) {
		t.Fatalf("err = %v", err)
	}
	if e.runner.count("force-unlock") != 0 || e.runner.count("apply") != 0 {
		t.Fatal("must not touch terraform while another runner is live")
	}
}

func TestRollbackRunsUnderLeaseThenReleases(t *testing.T) {
	e := newEnv(t)
	e.runner.apply = func(context.Context) tfapply.RunResult { return tfapply.RunResult{ExitCode: 1} }
	var heldDuringRollback bool
	r := e.req()
	r.Rollback = func(ctx context.Context, l lease.Lease) error {
		cur, _, _ := e.store.Get(ctx, l.Key)
		heldDuringRollback = cur.Holder == "runner-a" && cur.Token == l.Token
		return nil
	}
	res, err := e.executor("runner-a").Apply(context.Background(), r)
	if err == nil || res.Status != tfapply.StatusRolledBack {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if !heldDuringRollback {
		t.Fatal("rollback must run while the lease is held")
	}
	e.leaseFree(t)
	if !has(e.kinds(t), journal.KindRollbackDone) {
		t.Fatal("rollback not journaled")
	}
}

func TestFailedRollbackStillReleases(t *testing.T) {
	e := newEnv(t)
	e.runner.apply = func(context.Context) tfapply.RunResult { return tfapply.RunResult{ExitCode: 1} }
	r := e.req()
	r.Rollback = func(context.Context, lease.Lease) error { return errors.New("compensation failed") }
	res, _ := e.executor("runner-a").Apply(context.Background(), r)
	if res.Status != tfapply.StatusRollbackFailed {
		t.Fatalf("status = %s", res.Status)
	}
	e.leaseFree(t)
}

func TestRollbackPanicStillReleases(t *testing.T) {
	e := newEnv(t)
	e.runner.apply = func(context.Context) tfapply.RunResult { return tfapply.RunResult{ExitCode: 1} }
	r := e.req()
	r.Rollback = func(context.Context, lease.Lease) error { panic("boom") }
	res, _ := e.executor("runner-a").Apply(context.Background(), r)
	if res.Status != tfapply.StatusRollbackFailed {
		t.Fatalf("status = %s", res.Status)
	}
	e.leaseFree(t)
}

func TestCancellationInterruptsAndCleansTerraformLock(t *testing.T) {
	e := newEnv(t)
	started := make(chan struct{})
	e.runner.apply = func(ctx context.Context) tfapply.RunResult {
		e.runner.mu.Lock()
		e.runner.locked = &tfapply.StateLock{ID: "lock-1", Who: "ci@runner-a", Operation: "OperationTypeApply"}
		e.runner.mu.Unlock()
		close(started)
		<-ctx.Done() // a terraform that died hard and left its lock behind
		return tfapply.RunResult{ExitCode: -1, Interrupted: true}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	res, err := e.executor("runner-a").Apply(ctx, e.req())
	if err == nil || res.Status != tfapply.StatusInterrupted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if len(e.runner.unlocked) != 1 || e.runner.unlocked[0] != "lock-1" {
		t.Fatalf("stale terraform lock not released: %v", e.runner.unlocked)
	}
	e.leaseFree(t)
	if !has(e.kinds(t), journal.KindLockForceUnlock) || !has(e.kinds(t), journal.KindApplyInterrupted) {
		t.Fatalf("journal = %v", e.kinds(t))
	}
}

func TestLeaseLossAbortsApplyAndDoesNotUnlock(t *testing.T) {
	e := newEnv(t)
	var stolen atomic.Bool
	e.runner.apply = func(ctx context.Context) tfapply.RunResult {
		e.runner.mu.Lock()
		e.runner.locked = &tfapply.StateLock{ID: "lock-2", Who: "ci@runner-a", Operation: "OperationTypeApply"}
		e.runner.mu.Unlock()
		// Another party fences us out (e.g. operator break-glass).
		key := tfapply.LeaseKey("prod-payment-gateway")
		cur, _, _ := e.store.Get(ctx, key)
		next := cur
		next.Holder, next.Token, next.Version = "breakglass", cur.Token+1, cur.Version+1
		next.ExpiresAt = time.Now().Add(time.Hour)
		if ok, _ := e.store.CompareAndSwap(ctx, key, cur.Version, next); ok {
			stolen.Store(true)
		}
		select {
		case <-ctx.Done():
			return tfapply.RunResult{ExitCode: -1, Interrupted: true}
		case <-time.After(3 * time.Second):
			return tfapply.RunResult{}
		}
	}
	res, err := e.executor("runner-a").Apply(context.Background(), e.req())
	if !stolen.Load() {
		t.Fatal("setup failed")
	}
	if !errors.Is(err, lease.ErrLost) || res.Status != tfapply.StatusInterrupted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if e.runner.count("force-unlock") != 0 {
		t.Fatal("a fenced-out runner must never force-unlock")
	}
	cur, _, _ := e.store.Get(context.Background(), tfapply.LeaseKey("prod-payment-gateway"))
	if cur.Holder != "breakglass" {
		t.Fatal("fenced-out runner released someone else's lease")
	}
}

func TestTakeoverOfExpiredLeaseRecoversStaleLock(t *testing.T) {
	e := newEnv(t)
	// runner-dead took the lease and died mid-apply: lease expires, TF lock remains.
	if _, err := e.leases.Acquire(context.Background(), tfapply.LeaseKey("prod-payment-gateway"), "runner-dead", 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	e.runner.locked = &tfapply.StateLock{ID: "stale-lock", Who: "ci@runner-dead", Operation: "OperationTypeApply"}
	time.Sleep(150 * time.Millisecond)

	res, err := e.executor("runner-b").Apply(context.Background(), e.req())
	if err != nil || res.Status != tfapply.StatusApplied {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if len(res.Recovered) != 1 || res.Recovered[0] != "stale-lock" {
		t.Fatalf("recovered = %v", res.Recovered)
	}
	ks := e.kinds(t)
	if !has(ks, journal.KindLeaseTakeover) || !has(ks, journal.KindLockForceUnlock) {
		t.Fatalf("journal = %v", ks)
	}
	if err := journal.Verify(e.journal.Path()); err != nil {
		t.Fatal(err)
	}
	e.leaseFree(t)
}

func TestNoForceUnlockWithoutTakeoverWhenApplySucceeds(t *testing.T) {
	e := newEnv(t)
	if _, err := e.executor("runner-a").Apply(context.Background(), e.req()); err != nil {
		t.Fatal(err)
	}
	if e.runner.count("force-unlock") != 0 || e.runner.count("plan") != 0 {
		t.Fatal("happy path must not probe or force-unlock")
	}
}

func TestParseLockInfo(t *testing.T) {
	l, ok := tfapply.ParseLockInfo([]byte(lockErr(tfapply.StateLock{ID: "9db590f1-b6fe-c5f2-2678-8804f089deba", Who: "ci@host", Operation: "OperationTypePlan"})))
	if !ok || l.ID != "9db590f1-b6fe-c5f2-2678-8804f089deba" || l.Who != "ci@host" || l.Operation != "OperationTypePlan" {
		t.Fatalf("%+v %v", l, ok)
	}
	if _, ok := tfapply.ParseLockInfo([]byte("Error: Invalid provider configuration")); ok {
		t.Fatal("non-lock error parsed as lock")
	}
}
