//go:build integration

// End-to-end promotion: sealed bundle on disk -> verify -> lock -> apply ->
// signed execution records -> crash recovery, against the core lock.Locker
// contract (memlock backend).
package execrecord_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/internal/fixtures"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/execrecord"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock/memlock"
)

// fakeBackend pairs the core memlock Locker with an in-memory Terraform
// state (serial + checksum) per workspace.
type fakeBackend struct {
	locker   *memlock.Locker
	serial   map[string]int64
	checksum map[string]string
	acquired int
}

func newBackend(m bundle.Manifest) *fakeBackend {
	b := &fakeBackend{locker: memlock.New(), serial: map[string]int64{}, checksum: map[string]string{}}
	for _, s := range m.StateBindings {
		b.serial[s.Workspace], b.checksum[s.Workspace] = s.StateSerial, s.StateChecksum
	}
	return b
}

const ttl = time.Hour // long enough that only an explicit release frees a lock

func (b *fakeBackend) Lock(ws string) (string, error) {
	info, err := b.locker.Acquire(context.Background(), ws, "promoter", ttl)
	if err != nil {
		return "", err
	}
	b.acquired++
	return info.ID, nil
}

// Unlock is idempotent per the lock.Locker contract.
func (b *fakeBackend) Unlock(ws, id string) error {
	return b.locker.Release(context.Background(), lock.Info{ID: id, Resource: ws})
}

// held probes whether ws is locked by trying to take and drop it.
func (b *fakeBackend) held(ws string) bool {
	info, err := b.locker.Acquire(context.Background(), ws, "probe", ttl)
	if errors.Is(err, lock.ErrHeld) {
		return true
	}
	_ = b.locker.Release(context.Background(), info)
	return false
}

type outcome int

const (
	applyOK outcome = iota
	applyFails
	applyFailsThenCrash // process dies after recording the failure, before unlocking
	crashMidApply       // process dies after taking the lock
)

type executor struct {
	t       *testing.T
	m       bundle.Manifest
	backend *fakeBackend
	signer  dsse.Signer
	chain   []execrecord.Record
	signed  []dsse.Envelope
}

func (e *executor) record(ws string, ev execrecord.Event, lockID string) {
	e.t.Helper()
	st, err := execrecord.Replay(e.m, e.chain)
	if err != nil {
		e.t.Fatal(err)
	}
	r := execrecord.Next(st, execrecord.Record{
		Workspace: ws, Event: ev, LockID: lockID, StateSerial: e.backend.serial[ws],
		StateChecksum: e.backend.checksum[ws], RecordedAt: "2026-12-09T14:05:00Z",
	})
	var ok bool
	if e.chain, ok, err = execrecord.Append(e.m, e.chain, r); err != nil || !ok {
		e.t.Fatalf("append %s: %v", ev, err)
	}
	env, err := execrecord.Sign(r, e.signer)
	if err != nil {
		e.t.Fatal(err)
	}
	e.signed = append(e.signed, env)
}

var errCrash = errors.New("simulated process crash")

// apply runs one workspace. Locks are released on every non-crash path,
// including failure, via defer.
func (e *executor) apply(ws string, o outcome) (err error) {
	id, err := e.backend.Lock(ws)
	if err != nil {
		return err
	}
	e.record(ws, execrecord.LockAcquired, id)
	if o == crashMidApply {
		return errCrash
	}
	released := false
	defer func() {
		if errors.Is(err, errCrash) || released {
			return
		}
		if uerr := e.backend.Unlock(ws, id); uerr != nil {
			err = errors.Join(err, uerr)
			return
		}
		e.record(ws, execrecord.LockReleased, id)
	}()
	if o == applyOK {
		e.backend.serial[ws]++
		e.backend.checksum[ws] = fixtures.D(fmt.Sprintf("%s-%d", ws, e.backend.serial[ws]))
		e.record(ws, execrecord.ApplySucceeded, id)
		return nil
	}
	e.backend.serial[ws]++
	e.backend.checksum[ws] = fixtures.D("partial-" + ws)
	e.record(ws, execrecord.ApplyFailed, id)
	if o == applyFailsThenCrash {
		return errCrash
	}
	return errors.New("terraform apply failed")
}

// recoverLocks is what a restarted controller runs: derive the release
// records from the signed log, unlock the backend, then append them.
func (e *executor) recoverLocks() int {
	e.t.Helper()
	observe := func(ws string) execrecord.Observed {
		return execrecord.Observed{StateSerial: e.backend.serial[ws], StateChecksum: e.backend.checksum[ws]}
	}
	recs, err := execrecord.Recover(e.m, e.chain, observe, "2026-12-09T14:30:00Z")
	if err != nil {
		e.t.Fatal(err)
	}
	for _, r := range recs {
		if r.Event == execrecord.LockReleased {
			if err := e.backend.Unlock(r.Workspace, r.LockID); err != nil {
				e.t.Fatal(err)
			}
		}
		e.record(r.Workspace, r.Event, r.LockID)
	}
	return len(recs)
}

type setup struct {
	m          bundle.Manifest
	policy     *dsse.Ed25519Signer
	executor   *dsse.Ed25519Signer
	bundlePath string
}

func newSetup(t *testing.T) setup {
	m := fixtures.Manifest()
	s := setup{m: m, policy: fixtures.Signer("policy-engine"), executor: fixtures.Signer("executor"),
		bundlePath: filepath.Join(t.TempDir(), "release.bundle.json")}
	dg, _ := m.Digest()
	sb := bundle.SealedBundle{Manifest: m}
	for _, p := range m.Policies {
		env, err := bundle.AttestPolicy(dg, fixtures.AllowResult(p), s.policy)
		if err != nil {
			t.Fatal(err)
		}
		sb.PolicyAttestations = append(sb.PolicyAttestations, env)
	}
	raw, err := sb.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.bundlePath, raw, 0o444); err != nil {
		t.Fatal(err)
	}
	return s
}

// promote loads the bundle from disk, verifies it, and only then builds an
// executor. A bundle that fails verification never reaches the lock backend.
func (s setup) promote(t *testing.T, backend *fakeBackend) (*executor, error) {
	raw, err := os.ReadFile(s.bundlePath)
	if err != nil {
		return nil, err
	}
	sb, err := bundle.Decode(raw)
	if err != nil {
		return nil, err
	}
	if _, err := bundle.Verify(sb, bundle.VerifyOptions{PolicyKeys: dsse.NewKeyring(s.policy.Verifier())}); err != nil {
		return nil, err
	}
	return &executor{t: t, m: sb.Manifest, backend: backend, signer: s.executor}, nil
}

func (s setup) assertAuditClean(t *testing.T, e *executor) {
	t.Helper()
	_, st, err := execrecord.VerifySigned(s.m, e.signed, dsse.NewKeyring(s.executor.Verifier()), 1)
	if err != nil {
		t.Fatalf("signed log does not verify: %v", err)
	}
	if !st.Clean() {
		t.Fatalf("signed log shows held locks: %v", st.HeldLocks())
	}
	for _, sb := range s.m.StateBindings {
		if e.backend.held(sb.Workspace) {
			t.Fatalf("backend still locked: %s", sb.Workspace)
		}
	}
}

func TestPromote_Success(t *testing.T) {
	s := newSetup(t)
	e, err := s.promote(t, newBackend(s.m))
	if err != nil {
		t.Fatal(err)
	}
	for _, sb := range s.m.StateBindings {
		if err := e.apply(sb.Workspace, applyOK); err != nil {
			t.Fatal(err)
		}
	}
	s.assertAuditClean(t, e)
}

func TestPromote_FailedApplyReleasesLock(t *testing.T) {
	s := newSetup(t)
	e, _ := s.promote(t, newBackend(s.m))
	if err := e.apply("prod-eu-west-1", applyFails); err == nil {
		t.Fatal("expected apply failure")
	}
	s.assertAuditClean(t, e)
	if n := e.recoverLocks(); n != 0 {
		t.Fatalf("nothing to recover expected, got %d", n)
	}
}

func TestPromote_CrashAfterFailureRecovers(t *testing.T) {
	s := newSetup(t)
	backend := newBackend(s.m)
	e, _ := s.promote(t, backend)
	if err := e.apply("prod-eu-west-1", applyFailsThenCrash); !errors.Is(err, errCrash) {
		t.Fatal(err)
	}
	if !backend.held("prod-eu-west-1") {
		t.Fatal("precondition: crash should leave the lock held")
	}
	if n := e.recoverLocks(); n != 1 {
		t.Fatalf("expected 1 recovery record, got %d", n)
	}
	s.assertAuditClean(t, e)
	if n := e.recoverLocks(); n != 0 {
		t.Fatal("second recovery must be a no-op")
	}
}

func TestPromote_CrashMidApplyRecoversAndAllowsRetry(t *testing.T) {
	s := newSetup(t)
	backend := newBackend(s.m)
	e, _ := s.promote(t, backend)
	_ = e.apply("prod-us-east-1", applyOK)
	if err := e.apply("prod-eu-west-1", crashMidApply); !errors.Is(err, errCrash) {
		t.Fatal(err)
	}
	if n := e.recoverLocks(); n != 2 {
		t.Fatalf("expected apply_failed + lock_released, got %d", n)
	}
	s.assertAuditClean(t, e)
	// After recovery the workspace can be locked and applied again.
	if err := e.apply("prod-eu-west-1", applyOK); err != nil {
		t.Fatal(err)
	}
	s.assertAuditClean(t, e)
}

func TestPromote_TamperedBundleNeverTakesALock(t *testing.T) {
	s := newSetup(t)
	raw, _ := os.ReadFile(s.bundlePath)
	evil := strings.Replace(string(raw), "registry.example.com/payments/api@", "evil.example.com/api@", 1)
	_ = os.Chmod(s.bundlePath, 0o644)
	if err := os.WriteFile(s.bundlePath, []byte(evil), 0o644); err != nil {
		t.Fatal(err)
	}
	backend := newBackend(s.m)
	if _, err := s.promote(t, backend); err == nil {
		t.Fatal("tampered bundle was accepted")
	}
	if backend.acquired != 0 {
		t.Fatal("a lock was taken for an unverified bundle")
	}
}
