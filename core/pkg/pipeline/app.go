package pipeline

// Application pipelines (kind: app in .oprelease.yml): build and test the
// code, seal the package fingerprint in a signed build attestation, pass the
// same approvals as infrastructure, deploy under the environment's deploy
// lock, verify, and roll back to the last known-good package. The package is
// built once: promotions deploy the package that was tested upstream.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/monitor"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

// BuildPayloadType is the DSSE payload type of a build attestation.
const BuildPayloadType = "application/vnd.oprelease.build+json"

// BuildPredicate is what a build attestation states.
const BuildPredicate = "https://oprelease.ai/attestations/build/v1"

// Lock event kinds of application deploys (infrastructure applies report
// the journal kinds of package tfapply).
const (
	lockDeployStarted   = "deploy.started"
	lockDeploySucceeded = "deploy.succeeded"
	lockDeployFailed    = "deploy.failed"
)

// LockEvent is one state or deploy lock event of a run, for the pipeline view.
type LockEvent struct {
	Time      time.Time         `json:"time"`
	Kind      string            `json:"kind"`     // lease.acquired | recovery.lease_takeover | recovery.force_unlock | apply.* | deploy.* | rollback.* | lease.released
	Resource  string            `json:"resource"` // tfstate/<workspace> or deploy/<repo>/<env>
	Holder    string            `json:"holder,omitempty"`
	Token     uint64            `json:"token,omitempty"` // fencing token
	ExpiresAt time.Time         `json:"expiresAt,omitempty"`
	Detail    map[string]string `json:"detail,omitempty"`
}

// PackageSummary is the build output of an application run.
type PackageSummary struct {
	Digest string        `json:"digest"` // sha256:<hex> over the sorted file list and contents
	Files  int           `json:"files"`
	Bytes  int64         `json:"bytes"`
	Reused bool          `json:"reused,omitempty"` // promoted: the package built and tested upstream
	Steps  []BuildResult `json:"steps,omitempty"`
	// Results are the business figures from the package's results file.
	Results []ResultItem `json:"results,omitempty"`
}

// ResultItem is one business figure a release produced.
type ResultItem struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// readResults reads a flat JSON object of figures, in the file's order.
// Anything that is not a short scalar is skipped; at most 30 figures.
func readResults(path string) []ResultItem {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 64<<10 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	var out []ResultItem
	for dec.More() && len(out) < 30 {
		kt, err := dec.Token()
		if err != nil {
			return out
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return out
		}
		k, _ := kt.(string)
		var s string
		switch x := v.(type) {
		case json.Number:
			s = x.String()
		case string:
			s = x
		case bool:
			s = fmt.Sprint(x)
		default:
			continue
		}
		if k != "" && len(k) <= 80 && len(s) <= 200 {
			out = append(out, ResultItem{Key: k, Value: s})
		}
	}
	return out
}

// BuildResult is one build or test step.
type BuildResult struct {
	Name    string  `json:"name"`
	Status  string  `json:"status"` // ok | fail
	Seconds float64 `json:"seconds"`
	Output  string  `json:"output,omitempty"` // tail
}

type packageFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func lifecycleDigest(m map[string]string) string { return lifecycle.ConfigDigest(m) }

// deployLockKey is the lease guarding deploys of a repository into an
// environment.
func deployLockKey(repo, env string) string {
	return "deploy/" + source{Repo: repo, Environment: env}.namespace()
}

// recordLock appends a lock event to a run.
func (e *Engine) recordLock(id string, ev LockEvent) {
	if ev.Time.IsZero() {
		ev.Time = time.Now().UTC()
	}
	_, _ = e.store.Update(id, func(r *Run) { r.Locks = append(r.Locks, ev) })
}

// lockObserver turns tfapply journal entries into lock events of a run.
func (e *Engine) lockObserver(id string) func(journal.Entry) { return e.lockObserverIn(id, "") }

// lockObserverIn marks every event with phase (e.g. "rollback") when set.
func (e *Engine) lockObserverIn(id, phase string) func(journal.Entry) {
	return func(j journal.Entry) {
		ev := LockEvent{Time: j.Time, Kind: string(j.Kind), Resource: tfapply.LeaseKey(j.Workspace), Holder: j.Holder, Token: j.LeaseToken}
		if t, err := time.Parse(time.RFC3339Nano, j.Detail["expiresAt"]); err == nil {
			ev.ExpiresAt = t
		}
		if len(j.Detail) > 0 {
			ev.Detail = map[string]string{}
			for k, v := range j.Detail {
				if k != "expiresAt" && k != "stderrTail" {
					ev.Detail[k] = v
				}
			}
		}
		if phase != "" {
			if ev.Detail == nil {
				ev.Detail = map[string]string{}
			}
			ev.Detail["phase"] = phase
		}
		e.recordLock(id, ev)
	}
}

// releaseApp runs an application pipeline; src is the checked-out commit.
func (e *Engine) releaseApp(ctx context.Context, r Run, work, src, file string, f pipelinefile.File) (Status, string) {
	_, _ = e.store.Update(r.ID, func(x *Run) { x.Kind, x.Pipeline = pipelinefile.KindApp, filepath.Base(file) })
	e.step(r.ID, "pipeline.loaded", "ok", filepath.Base(file)+" (application pipeline)")
	if !e.c.RunScripts {
		return StatusBlocked, "an application pipeline runs build and deploy commands, and this server does not run scripts (set OPRELEASE_RUN_SCRIPTS=true to allow it)"
	}
	res, err := f.For(r.Environment)
	if err != nil {
		return StatusFailed, err.Error()
	}

	pkg, files, pkgDir, err := e.buildOrReuse(ctx, r, src, f, res)
	if err != nil {
		return StatusFailed, err.Error()
	}
	roots := map[string]string{"package": pkg.Digest}

	// The signed build attestation is this run's sealed bundle.
	digest, err := e.attestBuild(r, pkg, files)
	if err != nil {
		return StatusFailed, "attest build: " + err.Error()
	}
	_, _ = e.store.Update(r.ID, func(x *Run) { x.BundleDigest, x.ConfigRoots = digest, roots })
	e.step(r.ID, "build.attested", "ok", digest)

	if st, why := e.checkDeployment(r, roots); st != "" {
		return st, why
	}

	kg, haveKG := e.store.KnownGood(r.Repo, r.Environment)
	key := deployLockKey(r.Repo, r.Environment)
	var rollback func(ctx context.Context) error
	if haveKG {
		rollback = func(ctx context.Context) error { return e.redeployKnownGood(ctx, r, f, res, kg) }
	}
	derr, rbDone, rbErr0 := e.deployLocked(ctx, r.ID, key, func(ctx context.Context) error {
		return e.runDeploy(ctx, r, f, res, pkg.Digest, pkgDir, false)
	}, rollback)
	if derr != nil {
		e.c.Metrics.Add("oprelease_deploy_failures_total", "failed application deploys", 1, "repo", r.Repo)
		if !haveKG {
			return StatusFailed, "deploy failed and there is no known-good release to roll back to: " + derr.Error()
		}
		rb := &RollbackSummary{ToCommit: kg.Commit, Trigger: "deploy_failed", BundleDigest: kg.BundleDigest}
		why := "deploy failed (" + derr.Error() + ")"
		if !rbDone || rbErr0 != nil {
			if rbErr0 != nil {
				rb.Error = rbErr0.Error()
			}
			_, _ = e.store.Update(r.ID, func(x *Run) { x.Rollback = rb })
			return StatusRollbackFailed, why + "; rollback to " + shortSHA(kg.Commit) + " failed: " + rb.Error
		}
		return e.verifyRollback(ctx, r, f, res, kg, rb, why)
	}

	health := res.Health
	e.step(r.ID, "verify.started", "info", fmt.Sprintf("%d probes, %d consecutive green rounds within %s",
		len(health.Probes), health.Consecutive, time.Duration(health.Window)))
	v := monitor.Verify(ctx, health, health.Build(e.probeEnv()), e.c.Metrics.ObserveProbes)
	_, _ = e.store.Update(r.ID, func(x *Run) { x.Verification = &v })
	if v.Healthy {
		e.step(r.ID, "verify.healthy", "ok", fmt.Sprintf("%d rounds", v.Rounds))
		if err := e.store.SetKnownGood(KnownGood{Repo: r.Repo, Environment: r.Environment, Source: r.Source, CloneURL: r.CloneURL,
			Commit: r.Commit, BundleDigest: digest, ConfigRootHashs: roots, RunID: r.ID, VerifiedAt: time.Now().UTC()}); err != nil {
			return StatusFailed, "record known-good: " + err.Error()
		}
		e.watch(health)
		return StatusSucceeded, ""
	}
	e.step(r.ID, "verify.unhealthy", "fail", v.Reason)
	if !haveKG {
		return StatusFailed, "verification failed and there is no known-good release to roll back to: " + v.Reason
	}
	why := "verification failed: " + v.Reason
	rb := &RollbackSummary{ToCommit: kg.Commit, Trigger: "verification_failed", BundleDigest: kg.BundleDigest}
	// The deploy lock was released after the deploy: take it again.
	lockErr, _, rbErr := e.deployLocked(ctx, r.ID, key, nil, func(ctx context.Context) error { return e.redeployKnownGood(ctx, r, f, res, kg) })
	if rbErr == nil {
		rbErr = lockErr // could not take the deploy lock
	}
	if rbErr != nil {
		rb.Error = rbErr.Error()
		_, _ = e.store.Update(r.ID, func(x *Run) { x.Rollback = rb })
		e.step(r.ID, "rollback.failed", "fail", rbErr.Error())
		return StatusRollbackFailed, why + "; rollback to " + shortSHA(kg.Commit) + " failed: " + rbErr.Error()
	}
	return e.verifyRollback(ctx, r, f, res, kg, rb, why)
}

// checkDeployment applies the lifecycle gates of a deployment run: the
// configuration must be the one verified upstream, and the environment's
// signed approvals must verify. It returns "" when the run may proceed.
func (e *Engine) checkDeployment(r Run, roots map[string]string) (Status, string) {
	if r.DeploymentID == "" {
		return "", ""
	}
	if want := e.c.Lifecycle.ExpectedConfig(r.ReleaseID); want != nil {
		if lifecycleDigest(want) != lifecycleDigest(roots) {
			e.step(r.ID, "release.config", "fail", "configuration differs from the release verified upstream")
			return StatusBlocked, fmt.Sprintf("configuration of %s differs from release %s (config root hashes %v, release pinned %v)",
				r.Environment, r.ReleaseID, roots, want)
		}
		e.step(r.ID, "release.config", "ok", "identical to the configuration verified upstream")
	}
	res, err := e.c.Lifecycle.CheckApprovals(r.DeploymentID)
	if err != nil {
		e.step(r.ID, "approvals", "fail", err.Error())
		return StatusBlocked, "approvals: " + err.Error()
	}
	e.step(r.ID, "approvals", "ok", fmt.Sprintf("%d signed approval(s) verified: %v", len(res.Approvers), res.Approvers))
	return "", ""
}

// buildOrReuse runs the build steps and packages the outputs, or, when the
// release already pinned a package upstream, reuses that exact package.
func (e *Engine) buildOrReuse(ctx context.Context, r Run, src string, f pipelinefile.File, res pipelinefile.Resolved) (PackageSummary, []packageFile, string, error) {
	if r.DeploymentID != "" {
		if want := e.c.Lifecycle.ExpectedConfig(r.ReleaseID)["package"]; want != "" {
			dir := e.packageDir(want)
			files, err := fingerprint(dir, []string{"."})
			if err != nil {
				return PackageSummary{}, nil, "", fmt.Errorf("the package %s tested upstream is not on this server: %w", short(want), err)
			}
			if got := packageDigest(files); got != want {
				return PackageSummary{}, nil, "", fmt.Errorf("the stored package changed: %s, release pinned %s", got, want)
			}
			pkg := summarize(want, files)
			pkg.Reused = true
			if f.Package.Results != "" {
				pkg.Results = readResults(filepath.Join(dir, filepath.FromSlash(f.Package.Results)))
			}
			_, _ = e.store.Update(r.ID, func(x *Run) { p := pkg; x.Package = &p })
			e.step(r.ID, "package.reused", "ok", short(want)+" (built and tested upstream, not rebuilt)")
			return pkg, files, dir, nil
		}
	}
	var results []BuildResult
	save := func() {
		_, _ = e.store.Update(r.ID, func(x *Run) { x.Package = &PackageSummary{Steps: append([]BuildResult{}, results...)} })
	}
	for _, s := range f.Build {
		start := time.Now()
		out, err := e.runScript(ctx, src, s.Run, s.TimeoutOr(10*time.Minute), append(e.appBaseEnv(r, res), res.AppEnv()...))
		br := BuildResult{Name: s.Name, Status: "ok", Seconds: time.Since(start).Round(time.Millisecond).Seconds(), Output: tailStr(out, 600)}
		if err != nil {
			br.Status = "fail"
			results = append(results, br)
			save()
			e.step(r.ID, "build", "fail", s.Name+": "+tailStr(out, 600))
			return PackageSummary{}, nil, "", fmt.Errorf("build step %q failed: %v: %s", s.Name, err, tailStr(out, 1500))
		}
		results = append(results, br)
		save()
		e.step(r.ID, "build", "ok", s.Name)
	}
	files, err := fingerprint(src, f.Package.Paths)
	if err != nil {
		return PackageSummary{}, nil, "", fmt.Errorf("package: %w", err)
	}
	if len(files) == 0 {
		return PackageSummary{}, nil, "", fmt.Errorf("package: the build produced no files in %v", f.Package.Paths)
	}
	digest := packageDigest(files)
	dir := e.packageDir(digest)
	if err := storePackage(src, dir, files); err != nil {
		return PackageSummary{}, nil, "", fmt.Errorf("store package: %w", err)
	}
	pkg := summarize(digest, files)
	pkg.Steps = results
	if f.Package.Results != "" {
		pkg.Results = readResults(filepath.Join(dir, filepath.FromSlash(f.Package.Results)))
		if len(pkg.Results) == 0 {
			e.step(r.ID, "package.results", "warn", f.Package.Results+" is missing or not a flat JSON object")
		}
	}
	_, _ = e.store.Update(r.ID, func(x *Run) { p := pkg; x.Package = &p })
	e.step(r.ID, "package.sealed", "ok", fmt.Sprintf("%s (%d files, %d bytes)", short(digest), pkg.Files, pkg.Bytes))
	return pkg, files, dir, nil
}

func summarize(digest string, files []packageFile) PackageSummary {
	p := PackageSummary{Digest: digest, Files: len(files)}
	for _, f := range files {
		p.Bytes += f.Size
	}
	return p
}

func short(d string) string { return shortSHA(strings.TrimPrefix(d, "sha256:")) }

// attestBuild signs the build statement and stores the envelope under its
// own digest (write-once: an existing envelope is never replaced).
func (e *Engine) attestBuild(r Run, pkg PackageSummary, files []packageFile) (string, error) {
	type subject struct {
		Name   string            `json:"name"`
		Digest map[string]string `json:"digest"`
	}
	stmt := map[string]any{
		"_type":         "https://in-toto.io/Statement/v1",
		"subject":       []subject{{Name: r.Repo, Digest: map[string]string{"sha256": strings.TrimPrefix(pkg.Digest, "sha256:")}}},
		"predicateType": BuildPredicate,
		"predicate": map[string]any{
			"repository": r.Repo, "commit": r.Commit, "branch": r.Branch, "environment": r.Environment, "run": r.ID,
			"reused": pkg.Reused, "steps": pkg.Steps, "files": files, "builtAt": time.Now().UTC(),
		},
	}
	payload, err := json.Marshal(stmt)
	if err != nil {
		return "", err
	}
	env, err := dsse.Sign(BuildPayloadType, payload, e.c.Signer)
	if err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	p := e.BundlePath(digest)
	if _, err := os.Stat(p); err == nil {
		return digest, nil
	}
	return digest, writeOnce(p, raw)
}

// deployLocked runs deploy (may be nil) under the deploy lock, and, if it
// fails and rollback is set, rollback under the same lock. The lock is
// released on every path. It returns the deploy error, whether a rollback
// ran, and the rollback error.
func (e *Engine) deployLocked(ctx context.Context, runID, key string, deploy, rollback func(context.Context) error) (derr error, rbDone bool, rbErr error) {
	l, err := e.acquireWaiting(ctx, key)
	if err != nil {
		return err, false, nil
	}
	ev := func(kind string, cur lease.Lease, detail map[string]string) {
		e.recordLock(runID, LockEvent{Kind: kind, Resource: key, Holder: cur.Holder, Token: cur.Token, ExpiresAt: cur.ExpiresAt, Detail: detail})
	}
	ev(string(tfapply.KindLeaseAcquired), l, map[string]string{"ttl": l.TTL.String()})
	ka := e.leases.KeepAlive(ctx, l, l.TTL/3)
	defer func() {
		ka.Stop()
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		cur := ka.Current()
		if err := e.leases.Release(cctx, cur); err != nil {
			derr = errors.Join(derr, fmt.Errorf("release deploy lock: %w", err))
			return
		}
		ev(string(journal.KindLeaseReleased), cur, nil)
	}()
	if l.Takeover {
		ev(string(journal.KindLeaseTakeover), l, map[string]string{"previousHolder": l.Previous.Holder,
			"previousToken": fmt.Sprint(l.Previous.Token), "previousExpiresAt": l.Previous.ExpiresAt.Format(time.RFC3339Nano)})
		// Let a partitioned-but-alive previous holder notice it lost the lock.
		if wait := time.Until(l.Previous.ExpiresAt.Add(e.takeoverGrace())); wait > 0 {
			select {
			case <-time.After(wait):
			case <-ka.Context().Done():
				return context.Cause(ka.Context()), false, nil
			}
		}
	}
	if deploy != nil {
		ev(lockDeployStarted, ka.Current(), nil)
		e.step(runID, "deploy.started", "info", key)
		if derr = deploy(ka.Context()); derr == nil {
			ev(lockDeploySucceeded, ka.Current(), nil)
			e.step(runID, "deploy.succeeded", "ok", key)
			return nil, false, nil
		}
		ev(lockDeployFailed, ka.Current(), map[string]string{"error": tailStr([]byte(derr.Error()), 300)})
		e.step(runID, "deploy.failed", "fail", derr.Error())
		if rollback == nil {
			return derr, false, nil
		}
	}
	if rollback == nil {
		return derr, false, nil
	}
	ev(string(journal.KindRollbackStarted), ka.Current(), nil)
	e.step(runID, "rollback.started", "info", "redeploying the known-good package (under the held lock)")
	if rbErr = rollback(ka.Context()); rbErr != nil {
		ev(string(journal.KindRollbackFailed), ka.Current(), map[string]string{"error": tailStr([]byte(rbErr.Error()), 300)})
		return derr, true, rbErr
	}
	ev(string(journal.KindRollbackDone), ka.Current(), nil)
	e.step(runID, "rollback.deployed", "ok", "known-good package redeployed")
	return derr, true, nil
}

func (e *Engine) takeoverGrace() time.Duration {
	if e.c.TakeoverGrace > 0 {
		return e.c.TakeoverGrace
	}
	return e.c.LeaseTTL/3 + tfapply.DefaultKillGrace
}

// acquireWaiting takes the lease, waiting up to BusyWait while another live
// runner holds it.
func (e *Engine) acquireWaiting(ctx context.Context, key string) (lease.Lease, error) {
	deadline := time.Now().Add(e.c.BusyWait)
	for {
		l, err := e.leases.Acquire(ctx, key, e.c.Holder, e.c.LeaseTTL)
		var held *lease.HeldError
		if err == nil || !errors.As(err, &held) {
			return l, err
		}
		if time.Now().After(deadline) {
			return lease.Lease{}, fmt.Errorf("%s is locked by %s (token %d) until %s: %w", key, held.Current.Holder,
				held.Current.Token, held.Current.ExpiresAt.Format(time.RFC3339), err)
		}
		select {
		case <-ctx.Done():
			return lease.Lease{}, ctx.Err()
		case <-time.After(min(time.Second, e.c.BusyWait/4+time.Millisecond)):
		}
	}
}

// redeployKnownGood deploys the known-good package again.
func (e *Engine) redeployKnownGood(ctx context.Context, r Run, f pipelinefile.File, res pipelinefile.Resolved, kg KnownGood) error {
	want := kg.ConfigRootHashs["package"]
	if want == "" {
		return errors.New("the known-good release has no package")
	}
	dir := e.packageDir(want)
	files, err := fingerprint(dir, []string{"."})
	if err != nil {
		return fmt.Errorf("known-good package %s: %w", short(want), err)
	}
	if got := packageDigest(files); got != want {
		return fmt.Errorf("known-good package changed on disk: %s, recorded %s", got, want)
	}
	rr := r
	rr.Commit = kg.Commit
	return e.runDeploy(ctx, rr, f, res, want, dir, true)
}

// verifyRollback verifies the restored known-good release.
func (e *Engine) verifyRollback(ctx context.Context, r Run, f pipelinefile.File, res pipelinefile.Resolved, kg KnownGood, rb *RollbackSummary, why string) (Status, string) {
	e.c.Metrics.Add("oprelease_rollbacks_total", "autonomous rollbacks by trigger", 1, "repo", r.Repo, "trigger", rb.Trigger)
	v := monitor.Verify(ctx, res.Health, res.Health.Build(e.probeEnv()), e.c.Metrics.ObserveProbes)
	rb.Verification = &v
	if !v.Healthy {
		rb.Error = "known-good release is unhealthy: " + v.Reason
		_, _ = e.store.Update(r.ID, func(x *Run) { x.Rollback = rb })
		e.step(r.ID, "rollback.failed", "fail", rb.Error)
		return StatusRollbackFailed, why + "; rollback to " + shortSHA(kg.Commit) + " failed: " + rb.Error
	}
	_, _ = e.store.Update(r.ID, func(x *Run) { x.Rollback = rb })
	e.step(r.ID, "rollback.healthy", "ok", "known-good "+shortSHA(kg.Commit)+" restored")
	e.watch(res.Health)
	return StatusRolledBack, why + "; restored known-good " + shortSHA(kg.Commit)
}

// appBaseEnv is the environment of build commands: no server credentials.
func (e *Engine) appBaseEnv(r Run, res pipelinefile.Resolved) []string {
	return []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "CI=true",
		"OPRELEASE_COMMIT=" + r.Commit, "OPRELEASE_ENVIRONMENT=" + res.Environment, "OPRELEASE_REPOSITORY=" + r.Repo}
}

// runDeploy runs the deploy command at the package's source tree with the
// server's credentials.
func (e *Engine) runDeploy(ctx context.Context, r Run, f pipelinefile.File, res pipelinefile.Resolved, digest, pkgDir string, rollback bool) error {
	env := append(e.appBaseEnv(r, res), e.env()...)
	env = append(env, "OPRELEASE_PACKAGE_DIR="+filepath.ToSlash(pkgDir), "OPRELEASE_PACKAGE_DIGEST="+digest,
		fmt.Sprintf("OPRELEASE_ROLLBACK=%t", rollback))
	env = append(env, res.AppEnv()...)
	// The deploy command and its scripts come from the package's commit.
	dir, err := e.checkoutAt(ctx, r, filepath.Join(e.c.DataDir, "work", r.ID, "deploy-"+shortSHA(r.Commit)))
	if err != nil {
		return err
	}
	out, err := e.runScript(ctx, dir, f.Deploy.Run, f.Deploy.TimeoutOr(10*time.Minute), env)
	if err != nil {
		return fmt.Errorf("%v: %s", err, tailStr(out, 1500))
	}
	return nil
}

// checkoutAt checks out r.Commit into dir (reused when present).
func (e *Engine) checkoutAt(ctx context.Context, r Run, dir string) (string, error) {
	src := filepath.Join(dir, "src")
	if _, err := os.Stat(filepath.Join(src, ".git")); err == nil {
		return src, nil
	}
	return src, e.checkout(ctx, source{r.Repo, r.CloneURL, r.Source, r.Environment}, r.Commit, src)
}

// runScript runs a shell command in dir with exactly env (plus a private HOME).
func (e *Engine) runScript(ctx context.Context, dir, script string, timeout time.Duration, env []string) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	home, err := os.MkdirTemp("", "oprelease-step-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(home)
	cmd := exec.CommandContext(cctx, "sh", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, env...), "HOME="+home)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	if cctx.Err() == context.DeadlineExceeded {
		err = fmt.Errorf("timed out after %s", timeout)
	}
	return out.Bytes(), err
}

func (e *Engine) packageDir(digest string) string {
	return filepath.Join(e.c.DataDir, "packages", strings.TrimPrefix(digest, "sha256:"))
}

// fingerprint lists the regular files under paths (relative to root),
// sorted, with their SHA-256. Symlinks are refused.
func fingerprint(root string, paths []string) ([]packageFile, error) {
	seen := map[string]bool{}
	var out []packageFile
	for _, p := range paths {
		base := filepath.Join(root, filepath.FromSlash(p))
		if _, err := os.Lstat(base); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		err := filepath.WalkDir(base, func(full string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("%s is a symbolic link", full)
			}
			if d.IsDir() {
				if d.Name() == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(root, full)
			if err != nil {
				return err
			}
			rel = path.Clean(filepath.ToSlash(rel))
			if seen[rel] {
				return nil
			}
			seen[rel] = true
			fh, err := os.Open(full)
			if err != nil {
				return err
			}
			defer fh.Close()
			h := sha256.New()
			n, err := io.Copy(h, fh)
			if err != nil {
				return err
			}
			out = append(out, packageFile{Path: rel, SHA256: hex.EncodeToString(h.Sum(nil)), Size: n})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// packageDigest is sha256 over "<sha256>  <path>\n" lines, sorted by path.
func packageDigest(files []packageFile) string {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s  %s\n", f.SHA256, f.Path)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// storePackage copies the files into dir, content-addressed and write-once:
// an existing package directory is kept as it is.
func storePackage(src, dir string, files []packageFile) error {
	if _, err := os.Stat(dir); err == nil {
		return nil
	}
	tmp := dir + ".tmp-" + fmt.Sprint(time.Now().UnixNano())
	for _, f := range files {
		dst := filepath.Join(tmp, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		b, err := os.ReadFile(filepath.Join(src, filepath.FromSlash(f.Path)))
		if err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil { // integrity is checked by digest before every use
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil {
		os.RemoveAll(tmp)
		if _, serr := os.Stat(dir); serr == nil { // a concurrent run stored it first
			return nil
		}
		return err
	}
	return nil
}

func writeOnce(p string, b []byte) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
