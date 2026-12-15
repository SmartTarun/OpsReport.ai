// Package pipeline is Oprelease's commit-to-infrastructure flow (FDE steps
// 1-5). For every push to a release branch it:
//
//  1. checks out exactly the pushed commit (GitHub App token, never in argv);
//  2. runs terraform init/plan per workspace and builds a sealed Release
//     Bundle whose OPA verdicts are signed attestations (policy deny = blocked,
//     nothing is applied);
//  3. runs the read-only preflight (signatures, drift, lease, promotion gates);
//  4. applies each workspace through tfapply under a fenced lease, so the
//     Terraform state lock is always released on success, failure, crash or
//     rollback;
//  5. verifies the released services with health probes and either records
//     the release as known-good or autonomously rolls back to the last
//     known-good bundle (re-planned from its commit, config proven identical
//     by its config root hash, re-signed, re-verified).
//
// Outcomes are reported as GitHub commit statuses, Prometheus metrics, the
// hash-chained apply journal, and Run records for the canvas UI.
package pipeline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/monitor"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/policy"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

const (
	SpecFile   = "oprelease.json"
	HealthFile = "oprelease.health.json"
)

// Backend is the Terraform S3 backend shared by every release.
type Backend struct {
	Bucket    string
	LockTable string
	Region    string
}

// Config wires the engine to its environment.
type Config struct {
	DataDir string // runs, leases, journal, bundles, work dirs

	Signer dsse.Signer  // signs policy attestations
	Trust  dsse.Keyring // verifies them in preflight

	AWS                *awsapi.Client // backend bootstrap, health probes (Endpoint set = LocalStack)
	LocalStackEndpoint string         // for "localstack" probes; default AWS.Endpoint
	Backend            Backend

	TerraformBin string
	OPABin       string
	GitBin       string
	TerraformEnv []string // extra env for terraform/opa (credentials, TF_CLI_CONFIG_FILE, ...)

	Branches []string           // release branches; empty = the repository's default branch
	Tokens   github.TokenSource // checkout + statuses; nil = anonymous checkout
	Statuses *github.Statuses   // nil = do not report commit statuses
	BaseURL  string             // public URL of this server, for status links

	Gates   policy.Chain // promotion gates (enterprise RBAC plugs in here)
	Metrics *monitor.Registry
	Monitor *monitor.Monitor

	LeaseTTL      time.Duration // default 60s
	TakeoverGrace time.Duration // wait after a dead runner's lease expiry before breaking its lock; default tfapply's
	BusyWait      time.Duration // how long to wait for a busy workspace; default 2m
	KeepWorkdirs  bool
	Log           io.Writer
	Holder        string // runner identity; default host/pid/random
}

// Engine runs releases one at a time per server.
type Engine struct {
	c      Config
	store  *Store
	leases *lease.Manager
	lstore lease.Store
	exec   *tfapply.Executor
	queue  chan string
}

// New prepares the data directory and opens the store, lease store and journal.
func New(c Config) (*Engine, error) {
	if c.DataDir == "" || c.Signer == nil || c.Trust == nil || c.AWS == nil {
		return nil, errors.New("pipeline: DataDir, Signer, Trust and AWS are required")
	}
	if c.Backend.Bucket == "" || c.Backend.LockTable == "" {
		return nil, errors.New("pipeline: backend bucket and lock table are required")
	}
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	def(&c.TerraformBin, "terraform")
	def(&c.OPABin, "opa")
	def(&c.GitBin, "git")
	def(&c.Backend.Region, "us-east-1")
	if c.LeaseTTL <= 0 {
		c.LeaseTTL = 60 * time.Second
	}
	if c.BusyWait <= 0 {
		c.BusyWait = 2 * time.Minute
	}
	if c.Log == nil {
		c.Log = io.Discard
	}
	if c.Metrics == nil {
		c.Metrics = monitor.NewRegistry()
	}
	if c.Holder == "" {
		host, _ := os.Hostname()
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		c.Holder = fmt.Sprintf("%s/%d/%s", host, os.Getpid(), hex.EncodeToString(b))
	}
	for _, d := range []string{"work", "bundles", "leases", "plugin-cache"} {
		if err := os.MkdirAll(filepath.Join(c.DataDir, d), 0o755); err != nil {
			return nil, err
		}
	}
	st, err := OpenStore(filepath.Join(c.DataDir, "state.json"))
	if err != nil {
		return nil, err
	}
	ls, err := lease.NewFileStore(filepath.Join(c.DataDir, "leases"))
	if err != nil {
		return nil, err
	}
	j, err := journal.Open(filepath.Join(c.DataDir, "journal.jsonl"))
	if err != nil {
		return nil, err
	}
	e := &Engine{c: c, store: st, lstore: ls, leases: lease.NewManager(ls), queue: make(chan string, 1024)}
	e.exec = tfapply.New(tfapply.Config{Leases: e.leases, Journal: j, Runner: e.tfRunner(), Holder: c.Holder,
		TTL: c.LeaseTTL, TakeoverGrace: c.TakeoverGrace, Log: c.Log})
	return e, nil
}

// Store exposes run records.
func (e *Engine) Store() *Store { return e.store }

// Metrics exposes the metrics registry.
func (e *Engine) Metrics() *monitor.Registry { return e.c.Metrics }

// BundlePath is where the sealed bundle with digest is stored.
func (e *Engine) BundlePath(digest string) string {
	return filepath.Join(e.c.DataDir, "bundles", strings.TrimPrefix(digest, "sha256:")+".json")
}

// Leases exposes the lease store (preflight, tests, operators).
func (e *Engine) Leases() lease.Store { return e.lstore }

// EnsureBackend creates the state bucket and lock table if missing (idempotent).
func (e *Engine) EnsureBackend(ctx context.Context) error {
	if err := e.c.AWS.CreateBucket(ctx, e.c.Backend.Bucket); err != nil {
		return fmt.Errorf("pipeline: state bucket: %w", err)
	}
	if err := e.c.AWS.EnsureLockTable(ctx, e.c.Backend.LockTable); err != nil {
		return fmt.Errorf("pipeline: lock table: %w", err)
	}
	return nil
}

// Submit records a push and queues it. A redelivered webhook (same delivery
// id) returns the original run with created=false and is not queued again.
func (e *Engine) Submit(deliveryID string, ev github.PushEvent) (Run, bool, error) {
	r := Run{DeliveryID: deliveryID, Repo: ev.Repo.FullName, CloneURL: ev.Repo.CloneURL, Branch: ev.Branch(),
		Commit: ev.After, Pusher: ev.Pusher.Name, Status: StatusQueued}
	if ev.Installation != nil {
		r.Installation = ev.Installation.ID
	}
	switch {
	case ev.Deleted:
		r.Status, r.Reason = StatusIgnored, "branch deleted"
	case r.Branch == "":
		r.Status, r.Reason = StatusIgnored, "not a branch push"
	case !e.releaseBranch(r.Branch, ev.Repo.DefaultBranch):
		r.Status, r.Reason = StatusIgnored, "branch "+r.Branch+" is not a release branch"
	}
	run, created, err := e.store.create(r)
	if err != nil || !created {
		return run, created, err
	}
	if run.Status == StatusQueued {
		e.queue <- run.ID
	} else {
		e.count(run.Status)
	}
	return run, true, nil
}

func (e *Engine) releaseBranch(b, def string) bool {
	if len(e.c.Branches) == 0 {
		return b == def || (def == "" && b == "main")
	}
	return slices.Contains(e.c.Branches, b)
}

// Start processes queued runs until ctx is done. Runs left queued or running
// by a previous process are picked up again: every step is idempotent (the
// apply journal skips plans that already applied; stale leases and Terraform
// locks are recovered by tfapply).
func (e *Engine) Start(ctx context.Context) {
	for _, id := range e.store.unfinished() {
		_, _ = e.store.Update(id, func(r *Run) {
			r.Status = StatusQueued
			r.Steps = append(r.Steps, Step{Name: "resume", Status: "info", At: time.Now().UTC(), Detail: "re-queued after restart"})
		})
		e.queue <- id
	}
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-e.queue:
			e.process(ctx, id)
		}
	}
}

// Wait blocks until run id is terminal or ctx is done.
func (e *Engine) Wait(ctx context.Context, id string) (Run, error) {
	for {
		r, ok := e.store.Get(id)
		if !ok {
			return r, fmt.Errorf("pipeline: unknown run %s", id)
		}
		if r.Status.Terminal() {
			return r, nil
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (e *Engine) logf(f string, a ...any) { fmt.Fprintf(e.c.Log, "pipeline: "+f+"\n", a...) }

func (e *Engine) step(id, name, status, detail string) {
	_, _ = e.store.Update(id, func(r *Run) {
		r.Steps = append(r.Steps, Step{Name: name, Status: status, At: time.Now().UTC(), Detail: detail})
	})
	e.logf("run %s: %s [%s] %s", id, name, status, detail)
}

func (e *Engine) count(s Status) {
	e.c.Metrics.Add("oprelease_runs_total", "release runs by final status", 1, "status", string(s))
}

func (e *Engine) setStatus(ctx context.Context, r Run, st github.Status, desc string) {
	if e.c.Statuses == nil {
		return
	}
	target := ""
	if e.c.BaseURL != "" {
		target = strings.TrimRight(e.c.BaseURL, "/") + "/api/runs/" + r.ID
	}
	if err := e.c.Statuses.Set(ctx, r.Repo, r.Commit, st, desc, target); err != nil {
		e.logf("run %s: commit status: %v", r.ID, err)
	}
}

func (e *Engine) token(ctx context.Context) (string, error) {
	if e.c.Tokens == nil {
		return "", nil
	}
	return e.c.Tokens.Token(ctx)
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func policySummaries(rs []bundle.PolicyResult) []PolicySummary {
	out := make([]PolicySummary, 0, len(rs))
	for _, p := range rs {
		out = append(out, PolicySummary{ID: p.PolicyID, Category: p.Category, Decision: string(p.Decision), Violations: p.Violations})
	}
	return out
}
