// Package tfapply wraps `terraform apply` of a saved, digest-pinned plan in a
// fenced lease so that the Terraform state lock is always released, whether the
// apply succeeds, fails, is interrupted by a signal, loses its lease, or is
// compensated by a rollback. Applies are idempotent per (workspace, planDigest).
//
// Open-Core package: must not import anything under /enterprise.
package tfapply

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
)

var (
	ErrPlanDigestMismatch = errors.New("tfapply: saved plan digest does not match the release bundle")
	ErrBusy               = errors.New("tfapply: state is leased by another live runner")
	ErrApplyFailed        = errors.New("tfapply: terraform apply failed")
	ErrInterrupted        = errors.New("tfapply: apply interrupted")
)

// Status is the terminal outcome of Apply.
type Status string

const (
	StatusApplied        Status = "applied"
	StatusSkipped        Status = "skipped" // already applied (idempotent)
	StatusFailed         Status = "failed"
	StatusInterrupted    Status = "interrupted"
	StatusRolledBack     Status = "rolled-back"
	StatusRollbackFailed Status = "rollback-failed"
)

// RunResult is one terraform invocation's outcome.
type RunResult struct {
	ExitCode    int
	Stdout      []byte
	Stderr      []byte
	Interrupted bool // stopped because ctx was cancelled
}

// Runner executes terraform. ExecRunner is the production implementation.
type Runner interface {
	Run(ctx context.Context, dir string, args ...string) (RunResult, error)
}

// StateLock is a Terraform backend lock as reported by Terraform.
type StateLock struct{ ID, Who, Operation string }

// Request describes one apply.
type Request struct {
	Workspace  string // one lease per workspace/state
	Dir        string // terraform working directory (already `init`ed)
	PlanFile   string // saved plan produced by `terraform plan -out`
	PlanDigest string // "sha256:<hex>" from the signed release bundle
	// Rollback, if set, runs after a failed apply while the lease is still held.
	// It must be plan-aware compensation (e.g. apply the known-good bundle's
	// plan through the Runner it is given), never a blind destroy.
	Rollback func(ctx context.Context, l lease.Lease) error
	// Observe, if set, sees every journal entry of this apply as it is
	// written, plus KindLeaseAcquired (not journaled), so a UI can show the
	// state lock live. It must not block.
	Observe func(journal.Entry)
}

// KindLeaseAcquired is only sent to Request.Observe. Its Detail carries
// "ttl", "acquiredAt" and "expiresAt".
const KindLeaseAcquired journal.Kind = "lease.acquired"

// IdempotencyKey identifies a logical apply.
func (r Request) IdempotencyKey() string { return r.Workspace + "@" + r.PlanDigest }

// Result is returned by Apply.
type Result struct {
	Status     Status
	LeaseToken uint64
	ExitCode   int
	Recovered  []string // terraform lock IDs force-unlocked during this call
}

// Config wires an Executor.
type Config struct {
	Leases         *lease.Manager
	Journal        *journal.Journal
	Runner         Runner
	Holder         string        // unique runner identity, e.g. "<host>/<pid>/<uuid>"
	TTL            time.Duration // lease TTL (default 60s)
	Heartbeat      time.Duration // default TTL/3
	TakeoverGrace  time.Duration // wait after a dead holder's expiry before force-unlock (default Heartbeat + KillGrace)
	CleanupTimeout time.Duration // budget for unlock/rollback/release after cancellation (default 2m)
	Log            io.Writer
}

// Executor runs leased, idempotent applies.
type Executor struct{ c Config }

// New returns an Executor with defaults applied.
func New(c Config) *Executor {
	if c.TTL <= 0 {
		c.TTL = 60 * time.Second
	}
	if c.Heartbeat <= 0 {
		c.Heartbeat = c.TTL / 3
	}
	if c.TakeoverGrace <= 0 {
		c.TakeoverGrace = c.Heartbeat + DefaultKillGrace
	}
	if c.CleanupTimeout <= 0 {
		c.CleanupTimeout = 2 * time.Minute
	}
	if c.Log == nil {
		c.Log = io.Discard
	}
	return &Executor{c: c}
}

// LeaseKey is the lease key guarding a workspace's state.
func LeaseKey(workspace string) string { return "tfstate/" + workspace }

// Apply executes the request. See package doc for guarantees.
func (x *Executor) Apply(ctx context.Context, req Request) (res Result, err error) {
	key := req.IdempotencyKey()
	if done, err := x.alreadyApplied(req); err != nil || done {
		if done {
			return Result{Status: StatusSkipped}, nil
		}
		return Result{}, err
	}
	if err := VerifyPlanDigest(req.PlanFile, req.PlanDigest); err != nil {
		return Result{}, err
	}

	l, err := x.c.Leases.Acquire(ctx, LeaseKey(req.Workspace), x.c.Holder, x.c.TTL)
	if err != nil {
		if errors.Is(err, lease.ErrHeld) {
			return Result{}, fmt.Errorf("%w: %w", ErrBusy, err)
		}
		return Result{}, err
	}
	res.LeaseToken = l.Token
	if req.Observe != nil {
		req.Observe(journal.Entry{Time: time.Now().UTC(), Kind: KindLeaseAcquired, IdempotencyKey: key, Workspace: req.Workspace,
			Holder: x.c.Holder, LeaseToken: l.Token, Detail: map[string]string{"ttl": l.TTL.String(),
				"expiresAt": l.ExpiresAt.UTC().Format(time.RFC3339Nano), "acquiredAt": l.AcquiredAt.UTC().Format(time.RFC3339Nano)}})
	}
	ka := x.c.Leases.KeepAlive(ctx, l, x.c.Heartbeat)

	// Everything below must end with the lease released, whatever happens.
	cleanupCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), x.c.CleanupTimeout)
	}
	defer func() {
		ka.Stop()
		cctx, cancel := cleanupCtx()
		defer cancel()
		cur := ka.Current()
		if rerr := x.c.Leases.Release(cctx, cur); rerr != nil {
			err = errors.Join(err, fmt.Errorf("tfapply: release lease: %w", rerr))
			return
		}
		x.journal(req, journal.Entry{Kind: journal.KindLeaseReleased, IdempotencyKey: key, Workspace: req.Workspace,
			Holder: x.c.Holder, LeaseToken: cur.Token})
	}()

	if l.Takeover {
		x.journal(req, journal.Entry{Kind: journal.KindLeaseTakeover, IdempotencyKey: key, Workspace: req.Workspace,
			Holder: x.c.Holder, LeaseToken: l.Token, Detail: map[string]string{
				"previousHolder": l.Previous.Holder, "previousToken": fmt.Sprint(l.Previous.Token),
				"previousExpiresAt": l.Previous.ExpiresAt.Format(time.RFC3339Nano)}})
		// Give a partitioned-but-alive previous holder time to notice its lease
		// is gone and kill its terraform before we break the state lock.
		if wait := time.Until(l.Previous.ExpiresAt.Add(x.c.TakeoverGrace)); wait > 0 {
			select {
			case <-time.After(wait):
			case <-ka.Context().Done():
				return res, x.stopCause(ka)
			}
		}
		ids, err := x.clearStaleLock(ka.Context(), ka, req, "lease takeover from "+l.Previous.Holder)
		res.Recovered = append(res.Recovered, ids...)
		if err != nil {
			return res, err
		}
		// A dead runner may have finished before dying: re-check under the lease.
		if done, err := x.alreadyApplied(req); err != nil || done {
			if done {
				res.Status = StatusSkipped
			}
			return res, err
		}
	}

	x.journal(req, journal.Entry{Kind: journal.KindApplyStarted, IdempotencyKey: key, Workspace: req.Workspace,
		PlanDigest: req.PlanDigest, Holder: x.c.Holder, LeaseToken: l.Token})

	run, runErr := x.c.Runner.Run(ka.Context(), req.Dir,
		"apply", "-input=false", "-no-color", "-lock=true", "-lock-timeout=0s", req.PlanFile)
	res.ExitCode = run.ExitCode

	if runErr == nil && run.ExitCode == 0 && !run.Interrupted {
		x.journal(req, journal.Entry{Kind: journal.KindApplySucceeded, IdempotencyKey: key, Workspace: req.Workspace,
			PlanDigest: req.PlanDigest, Holder: x.c.Holder, LeaseToken: l.Token})
		res.Status = StatusApplied
		return res, nil
	}

	cctx, cancel := cleanupCtx()
	defer cancel()

	interrupted := run.Interrupted || ka.Context().Err() != nil
	if interrupted {
		res.Status = StatusInterrupted
		err = errors.Join(ErrInterrupted, x.stopCause(ka), runErr)
		x.journal(req, journal.Entry{Kind: journal.KindApplyInterrupted, IdempotencyKey: key, Workspace: req.Workspace,
			PlanDigest: req.PlanDigest, Holder: x.c.Holder, LeaseToken: l.Token,
			Detail: map[string]string{"cause": fmt.Sprint(context.Cause(ka.Context()))}})
	} else {
		res.Status = StatusFailed
		err = errors.Join(fmt.Errorf("%w (exit %d)%s", ErrApplyFailed, run.ExitCode, firstError(run.Stderr)), runErr)
		x.journal(req, journal.Entry{Kind: journal.KindApplyFailed, IdempotencyKey: key, Workspace: req.Workspace,
			PlanDigest: req.PlanDigest, Holder: x.c.Holder, LeaseToken: l.Token,
			Detail: map[string]string{"exitCode": fmt.Sprint(run.ExitCode), "stderrTail": tail(run.Stderr, 2048)}})
	}

	// Terraform normally unlocks on error, but not when it is SIGKILLed or its
	// backend call times out. We may only break the lock while provably still
	// holding the lease (fencing): renew first, under a fresh cleanup heartbeat.
	still, lerr := x.c.Leases.Renew(cctx, ka.Current())
	if lerr != nil {
		fmt.Fprintf(x.c.Log, "tfapply: lease no longer held (%v); leaving terraform lock to the next holder\n", lerr)
		return res, errors.Join(err, lerr)
	}
	ka.Stop()
	ka = x.c.Leases.KeepAlive(cctx, still, x.c.Heartbeat)

	ids, uerr := x.clearStaleLock(ka.Context(), ka, req, string(res.Status)+" apply cleanup")
	res.Recovered = append(res.Recovered, ids...)
	err = errors.Join(err, uerr)

	if res.Status == StatusFailed && req.Rollback != nil && ka.Context().Err() == nil {
		res.Status = x.rollback(ka.Context(), ka, req)
	}
	return res, err
}

func (x *Executor) rollback(ctx context.Context, ka *lease.KeepAlive, req Request) (st Status) {
	key := req.IdempotencyKey()
	cur := ka.Current()
	x.journal(req, journal.Entry{Kind: journal.KindRollbackStarted, IdempotencyKey: key, Workspace: req.Workspace,
		Holder: x.c.Holder, LeaseToken: cur.Token})
	var rerr error
	func() {
		defer func() {
			if p := recover(); p != nil {
				rerr = fmt.Errorf("rollback panicked: %v", p)
			}
		}()
		rerr = req.Rollback(ctx, cur)
	}()
	if rerr != nil {
		x.journal(req, journal.Entry{Kind: journal.KindRollbackFailed, IdempotencyKey: key, Workspace: req.Workspace,
			Holder: x.c.Holder, LeaseToken: cur.Token, Detail: map[string]string{"error": rerr.Error()}})
		// Compensation may also have left a terraform lock.
		_, _ = x.clearStaleLock(ctx, ka, req, "rollback cleanup")
		return StatusRollbackFailed
	}
	x.journal(req, journal.Entry{Kind: journal.KindRollbackDone, IdempotencyKey: key, Workspace: req.Workspace,
		Holder: x.c.Holder, LeaseToken: cur.Token})
	return StatusRolledBack
}

// clearStaleLock probes the backend lock and force-unlocks it. Callers must hold
// the lease; the lease is re-checked right before force-unlock.
func (x *Executor) clearStaleLock(ctx context.Context, ka *lease.KeepAlive, req Request, reason string) ([]string, error) {
	lock, locked, err := x.ProbeLock(ctx, req.Dir)
	if err != nil || !locked {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, x.stopCause(ka)
	}
	cur, err := x.c.Leases.Renew(ctx, ka.Current())
	if err != nil {
		return nil, err
	}
	r, err := x.c.Runner.Run(ctx, req.Dir, "force-unlock", "-force", lock.ID)
	if err != nil || r.ExitCode != 0 {
		return nil, errors.Join(fmt.Errorf("tfapply: force-unlock %s failed: %s", lock.ID, tail(r.Stderr, 512)), err)
	}
	x.journal(req, journal.Entry{Kind: journal.KindLockForceUnlock, IdempotencyKey: req.IdempotencyKey(),
		Workspace: req.Workspace, Holder: x.c.Holder, LeaseToken: cur.Token, Detail: map[string]string{
			"lockId": lock.ID, "lockWho": lock.Who, "lockOperation": lock.Operation, "reason": reason}})
	return []string{lock.ID}, nil
}

// ProbeLock asks Terraform whether the state is locked, using the cheapest
// lock-taking read-only command. It returns the lock holder if locked.
func (x *Executor) ProbeLock(ctx context.Context, dir string) (StateLock, bool, error) {
	r, err := x.c.Runner.Run(ctx, dir, "plan", "-input=false", "-no-color", "-refresh=false",
		"-lock=true", "-lock-timeout=0s", "-detailed-exitcode")
	if err != nil {
		return StateLock{}, false, err
	}
	if l, ok := ParseLockInfo(append(r.Stderr, r.Stdout...)); ok {
		return l, true, nil
	}
	return StateLock{}, false, nil
}

var (
	reLockHdr = regexp.MustCompile(`(?i)Error acquiring the state lock`)
	reLockID  = regexp.MustCompile(`(?m)^\s*ID:\s+(\S+)\s*$`)
	reLockWho = regexp.MustCompile(`(?m)^\s*Who:\s+(.+?)\s*$`)
	reLockOp  = regexp.MustCompile(`(?m)^\s*Operation:\s+(\S+)\s*$`)
)

// ParseLockInfo extracts Lock Info from Terraform's lock-conflict error.
func ParseLockInfo(out []byte) (StateLock, bool) {
	if !reLockHdr.Match(out) {
		return StateLock{}, false
	}
	m := reLockID.FindSubmatch(out)
	if m == nil {
		return StateLock{}, false
	}
	l := StateLock{ID: string(m[1])}
	if w := reLockWho.FindSubmatch(out); w != nil {
		l.Who = string(w[1])
	}
	if o := reLockOp.FindSubmatch(out); o != nil {
		l.Operation = string(o[1])
	}
	return l, true
}

// VerifyPlanDigest checks the saved plan against the bundle's digest.
func VerifyPlanDigest(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := "sha256:" + hex.EncodeToString(h.Sum(nil))
	if got != want {
		return fmt.Errorf("%w: got %s want %s", ErrPlanDigestMismatch, got, want)
	}
	return nil
}

func (x *Executor) alreadyApplied(req Request) (bool, error) {
	if x.c.Journal == nil {
		return false, nil
	}
	_, ok, err := x.c.Journal.Last(req.IdempotencyKey(), journal.KindApplySucceeded)
	if ok {
		x.journal(req, journal.Entry{Kind: journal.KindApplySkipped, IdempotencyKey: req.IdempotencyKey(),
			Workspace: req.Workspace, PlanDigest: req.PlanDigest, Holder: x.c.Holder})
	}
	return ok, err
}

func (x *Executor) stopCause(ka *lease.KeepAlive) error {
	if c := context.Cause(ka.Context()); c != nil && !errors.Is(c, context.Canceled) {
		return c
	}
	return ka.Context().Err()
}

func (x *Executor) journal(req Request, e journal.Entry) {
	if req.Observe != nil {
		if e.Time.IsZero() {
			e.Time = time.Now().UTC()
		}
		req.Observe(e)
	}
	if x.c.Journal == nil {
		return
	}
	if _, err := x.c.Journal.Append(e); err != nil {
		fmt.Fprintf(x.c.Log, "tfapply: journal append failed: %v\n", err)
	}
}

func tail(b []byte, n int) string {
	b = bytes.TrimSpace(b)
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return string(b)
}

// firstError is Terraform's own reason for a failed apply ("Error: creating
// SQS Queue ...: Service 'sqs' is not enabled"), so the person reading the
// run sees why, not only the exit code. The full tail stays in the journal.
func firstError(stderr []byte) string {
	t := string(stderr)
	i := strings.Index(t, "Error: ")
	if i < 0 {
		return ""
	}
	t = t[i:]
	if j := strings.Index(t, "\n\n"); j > 0 {
		t = t[:j]
	}
	t = strings.Join(strings.Fields(t), " ")
	if len(t) > 400 {
		t = t[:400] + "..."
	}
	return ": " + t
}
