package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/monitor"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/policy"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/preflight"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

func (e *Engine) process(ctx context.Context, id string) {
	start := time.Now()
	r, err := e.store.Update(id, func(r *Run) { r.Status = StatusRunning })
	if err != nil {
		e.logf("run %s: %v", id, err)
		return
	}
	if r.DeploymentID != "" {
		if _, err := e.c.Lifecycle.Start(r.DeploymentID, r.ID); err != nil {
			r, _ = e.store.Update(id, func(r *Run) { r.Status, r.Reason = StatusFailed, "deployment: "+err.Error() })
			e.count(StatusFailed)
			return
		}
		e.step(id, "deployment.started", "info", r.Environment+" "+r.DeploymentID+" of "+r.ReleaseID)
	}
	e.setStatus(ctx, r, github.StatusPending, "Ops-release.ai: planning and policy checks")
	work := filepath.Join(e.c.DataDir, "work", id)

	final, reason := e.release(ctx, r, work)

	r, _ = e.store.Update(id, func(r *Run) { r.Status, r.Reason = final, reason })
	e.count(final)
	e.c.Metrics.Set("oprelease_last_run_duration_seconds", "wall time of the last finished run", time.Since(start).Seconds(), "repo", r.Repo)
	e.step(id, "run.finished", map[bool]string{true: "ok", false: "fail"}[final == StatusSucceeded], string(final)+" "+reason)
	if r.DeploymentID != "" {
		// A rolled-back deployment did not deliver the release: Failed.
		if _, err := e.c.Lifecycle.Finish(r.DeploymentID, lifecycle.Outcome{Succeeded: final == StatusSucceeded,
			BundleDigest: r.BundleDigest, ConfigRootHashes: r.ConfigRoots, Reason: reason}); err != nil {
			e.step(id, "deployment.finished", "fail", err.Error())
		} else {
			e.step(id, "deployment.finished", "info", r.Environment+" "+string(final))
		}
	}

	switch final {
	case StatusSucceeded:
		e.setStatus(ctx, r, github.StatusSuccess, "Released and verified healthy")
	case StatusBlocked:
		e.setStatus(ctx, r, github.StatusFailure, "Blocked: "+reason)
	case StatusRolledBack:
		e.setStatus(ctx, r, github.StatusFailure, "Rolled back: "+reason)
	default:
		e.setStatus(ctx, r, github.StatusError, string(final)+": "+reason)
	}
	if !e.c.KeepWorkdirs {
		_ = os.RemoveAll(work)
	}
}

// release runs steps 1-5 and returns the terminal status.
func (e *Engine) release(ctx context.Context, r Run, work string) (Status, string) {
	so := source{r.Repo, r.CloneURL, r.Source, r.Environment}
	dir := filepath.Join(work, "release")
	src := filepath.Join(dir, "src")
	if err := os.RemoveAll(dir); err != nil {
		return StatusFailed, err.Error()
	}
	if err := e.checkout(ctx, so, r.Commit, src); err != nil {
		return StatusFailed, err.Error()
	}
	e.step(r.ID, "checkout", "ok", shortSHA(r.Commit))
	// The pipeline kind decides the flow: application or infrastructure.
	if file := pipelinefile.Find(src); file != "" {
		if f, err := pipelinefile.Load(file); err == nil {
			if why, ok := e.requiresMet(r, f); !ok {
				e.step(r.ID, "requires", "blocked", why)
				return StatusBlocked, why
			}
			if f.IsApp() {
				return e.releaseApp(ctx, r, work, src, file, f)
			}
		}
	}
	_, _ = e.store.Update(r.ID, func(x *Run) { x.Kind = pipelinefile.KindInfra })
	p, err := e.prepareSrc(ctx, r.ID, so, r.Commit, dir, "")
	if err != nil {
		return StatusFailed, err.Error()
	}
	roots := p.logicalConfigRoots()
	_, _ = e.store.Update(r.ID, func(x *Run) {
		x.BundleDigest = p.Result.Digest
		x.ConfigRoots = roots
		x.Cost = p.Cost
		if p.File != nil {
			x.Pipeline = filepath.Base(p.File.Path)
		}
		x.Policies = policySummaries(p.Result.Results)
	})
	if p.Result.Denied {
		return StatusBlocked, "policy denied: " + denials(p.Result.Results)
	}
	// Same release, same configuration: every environment after the first
	// must prove the configuration verified upstream, and pass its approvals.
	if st, why := e.checkDeployment(r, roots); st != "" {
		return st, why
	}

	rep, err := e.preflight(ctx, r, p)
	if err != nil {
		return StatusFailed, "preflight: " + err.Error()
	}
	if !rep.Ready {
		return StatusBlocked, "preflight not ready: " + failedChecks(rep)
	}

	// Step 4: lease-locked apply, workspace by workspace.
	kg, haveKG := e.store.KnownGood(r.Repo, r.Environment)
	var applied []string
	for _, w := range p.Spec.Workspaces {
		sb, _ := p.binding(w.Name)
		req := tfapply.Request{Workspace: w.Name, Dir: w.Dir, PlanFile: w.Plan, PlanDigest: sb.PlanDigest, Observe: e.lockObserver(r.ID)}
		var hookPrepared *prepared
		if haveKG {
			req.Rollback = func(ctx context.Context, _ lease.Lease) error {
				// Still under this workspace's lease: re-plan the known-good
				// commit against the current state and apply it.
				e.step(r.ID, "rollback.started", "info", "apply_failed -> "+shortSHA(kg.Commit)+" (under the held lease)")
				kp, err := e.prepareKnownGood(ctx, r.ID, kg, filepath.Join(work, "hook"))
				if err != nil {
					return err
				}
				hookPrepared = kp
				kw, _ := kp.Spec.Workspace(w.Name)
				_, err = e.tf(ctx, kw.Dir, "apply", "-input=false", "-no-color", "-lock=true", "-lock-timeout=30s", kw.Plan)
				return err
			}
		}
		res, aerr := e.exec.Apply(ctx, req)
		sum := ApplySummary{Workspace: w.Name, Status: string(res.Status), LeaseToken: res.LeaseToken, Recovered: res.Recovered}
		if aerr != nil {
			sum.Error = aerr.Error()
		}
		if errors.Is(aerr, tfapply.ErrBusy) {
			sum.Status = "busy"
		}
		_, _ = e.store.Update(r.ID, func(x *Run) { x.Applies = append(x.Applies, sum) })
		if len(res.Recovered) > 0 {
			e.step(r.ID, "lock.recovered", "info", fmt.Sprintf("%s: force-unlocked stale Terraform lock %v", w.Name, res.Recovered))
		}
		if res.Status == tfapply.StatusApplied || res.Status == tfapply.StatusSkipped {
			e.step(r.ID, "terraform.apply", "ok", w.Name+" "+string(res.Status))
			applied = append(applied, w.Name)
			continue
		}
		e.step(r.ID, "terraform.apply", "fail", w.Name+" "+sum.Status+": "+sum.Error)
		e.c.Metrics.Add("oprelease_apply_failures_total", "failed terraform applies", 1, "repo", r.Repo)
		if !haveKG {
			return StatusFailed, fmt.Sprintf("apply %s %s and there is no known-good release to roll back to: %s", w.Name, sum.Status, sum.Error)
		}
		if res.Status != tfapply.StatusRolledBack {
			// Interrupted, busy, or the in-lease rollback itself failed.
			rb := &RollbackSummary{ToCommit: kg.Commit, Trigger: "apply_failed", Error: sum.Error}
			if hookPrepared != nil {
				rb.BundleDigest = hookPrepared.Result.Digest
			}
			_, _ = e.store.Update(r.ID, func(x *Run) { x.Rollback = rb })
			return StatusRollbackFailed, fmt.Sprintf("apply %s %s: %s", w.Name, sum.Status, sum.Error)
		}
		// The failed workspace is back on known-good; roll back the ones that
		// already applied in this run, then verify.
		return e.rollback(ctx, r, kg, "apply_failed", applied, hookPrepared,
			fmt.Sprintf("apply of %s failed (%s)", w.Name, sum.Error))
	}

	// Step 5: verify the release; promote to known-good or roll back.
	e.step(r.ID, "verify.started", "info", fmt.Sprintf("%d probes, %d consecutive green rounds within %s",
		len(p.Health.Probes), p.Health.Consecutive, time.Duration(p.Health.Window)))
	v := monitor.Verify(ctx, p.Health, p.Health.Build(e.probeEnv()), e.c.Metrics.ObserveProbes)
	_, _ = e.store.Update(r.ID, func(x *Run) { x.Verification = &v })
	if v.Healthy {
		e.step(r.ID, "verify.healthy", "ok", fmt.Sprintf("%d rounds", v.Rounds))
		hashes := map[string]string{}
		for _, sb := range p.Result.Bundle.Manifest.StateBindings {
			hashes[sb.Workspace] = sb.ConfigRootHash
		}
		if err := e.store.SetKnownGood(KnownGood{Repo: r.Repo, Environment: r.Environment, Source: r.Source, CloneURL: r.CloneURL, Commit: r.Commit, BundleDigest: p.Result.Digest,
			ConfigRootHashs: hashes, RunID: r.ID, VerifiedAt: time.Now().UTC()}); err != nil {
			return StatusFailed, "record known-good: " + err.Error()
		}
		e.watch(p.Health)
		return StatusSucceeded, ""
	}
	e.step(r.ID, "verify.unhealthy", "fail", v.Reason)
	if !haveKG {
		return StatusFailed, "verification failed and there is no known-good release to roll back to: " + v.Reason
	}
	return e.rollback(ctx, r, kg, "verification_failed", applied, nil, "verification failed: "+v.Reason)
}

// prepareKnownGood re-plans the known-good commit and proves it is the same
// configuration that was verified (config root hash per workspace).
func (e *Engine) prepareKnownGood(ctx context.Context, runID string, kg KnownGood, dir string) (*prepared, error) {
	kp, err := e.prepare(ctx, runID, source{kg.Repo, kg.CloneURL, kg.Source, kg.Environment}, kg.Commit, dir, "rollback.")
	if err != nil {
		return nil, err
	}
	if kp.Result.Denied {
		return nil, fmt.Errorf("known-good bundle is now denied by policy: %s", denials(kp.Result.Results))
	}
	for ws, want := range kg.ConfigRootHashs {
		sb, ok := kp.binding(ws)
		if !ok || sb.ConfigRootHash != want {
			return nil, fmt.Errorf("known-good config for %s changed: config root hash %s, verified %s", ws, sb.ConfigRootHash, want)
		}
	}
	return kp, nil
}

// rollback applies the known-good release to workspaces (each under its own
// lease) and verifies its health contract. kp is the known-good release if it
// was already prepared (by the in-lease rollback hook) and nothing else needs
// applying; otherwise it is re-planned here.
func (e *Engine) rollback(ctx context.Context, r Run, kg KnownGood, trigger string, workspaces []string, kp *prepared, why string) (Status, string) {
	e.c.Metrics.Add("oprelease_rollbacks_total", "autonomous rollbacks by trigger", 1, "repo", r.Repo, "trigger", trigger)
	rb := &RollbackSummary{ToCommit: kg.Commit, Trigger: trigger}
	save := func() { _, _ = e.store.Update(r.ID, func(x *Run) { c := *rb; x.Rollback = &c }) }
	if kp == nil {
		e.step(r.ID, "rollback.started", "info", trigger+" -> "+shortSHA(kg.Commit))
	}
	fail := func(err error) (Status, string) {
		rb.Error = err.Error()
		save()
		e.step(r.ID, "rollback.failed", "fail", err.Error())
		return StatusRollbackFailed, why + "; rollback to " + shortSHA(kg.Commit) + " failed: " + err.Error()
	}

	if kp == nil || len(workspaces) > 0 {
		var err error
		if kp, err = e.prepareKnownGood(ctx, r.ID, kg, filepath.Join(e.c.DataDir, "work", r.ID, "rollback")); err != nil {
			return fail(err)
		}
	}
	rb.BundleDigest = kp.Result.Digest
	for _, ws := range workspaces {
		w, ok := kp.Spec.Workspace(ws)
		if !ok {
			return fail(fmt.Errorf("workspace %s is not in the known-good release", ws))
		}
		sb, _ := kp.binding(ws)
		res, aerr := e.exec.Apply(ctx, tfapply.Request{Workspace: ws, Dir: w.Dir, PlanFile: w.Plan, PlanDigest: sb.PlanDigest, Observe: e.lockObserverIn(r.ID, "rollback")})
		sum := ApplySummary{Workspace: ws, Status: string(res.Status), LeaseToken: res.LeaseToken, Recovered: res.Recovered}
		if aerr != nil {
			sum.Error = aerr.Error()
		}
		rb.Applies = append(rb.Applies, sum)
		save()
		if aerr != nil {
			return fail(fmt.Errorf("apply known-good %s: %w", ws, aerr))
		}
		e.step(r.ID, "rollback.apply", "ok", ws+" "+string(res.Status))
	}
	v := monitor.Verify(ctx, kp.Health, kp.Health.Build(e.probeEnv()), e.c.Metrics.ObserveProbes)
	rb.Verification = &v
	save()
	if !v.Healthy {
		return fail(errors.New("known-good release is unhealthy: " + v.Reason))
	}
	e.step(r.ID, "rollback.healthy", "ok", "known-good "+shortSHA(kg.Commit)+" restored")
	e.watch(kp.Health)
	return StatusRolledBack, why + "; restored known-good " + shortSHA(kg.Commit)
}

func (e *Engine) preflight(ctx context.Context, r Run, p *prepared) (preflight.Report, error) {
	deadline := time.Now().Add(e.c.BusyWait)
	for {
		rep, err := preflight.Run(ctx, p.Result.Bundle, preflight.Options{
			Verify: bundle.VerifyOptions{PolicyKeys: e.c.Trust, Threshold: 1}, Spec: p.Spec,
			Runner: envRunner{e.env()}, TerraformBin: e.c.TerraformBin, Leases: e.lstore, Gates: e.c.Gates,
			Subject: policy.Subject{Principal: r.Pusher}})
		if err != nil {
			return rep, err
		}
		_, _ = e.store.Update(r.ID, func(x *Run) { x.Preflight = &rep })
		if !rep.Busy || time.Now().After(deadline) {
			st := "ok"
			if !rep.Ready {
				st = "fail"
			}
			e.step(r.ID, "preflight", st, fmt.Sprintf("%d checks", len(rep.Checks)))
			return rep, nil
		}
		e.step(r.ID, "preflight", "info", "workspace busy, waiting for the lease")
		select {
		case <-ctx.Done():
			return rep, ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func failedChecks(rep preflight.Report) string {
	s := ""
	for _, c := range rep.Checks {
		if c.Status == preflight.Fail {
			if s != "" {
				s += "; "
			}
			s += c.Name + " " + c.Workspace + ": " + c.Detail
		}
	}
	return s
}

func (e *Engine) probeEnv() monitor.Env {
	return monitor.Env{AWS: e.c.AWS, LocalStackEndpoint: e.c.LocalStackEndpoint}
}

// watch points the background monitor at the release now live.
func (e *Engine) watch(h monitor.HealthSpec) {
	if e.c.Monitor != nil {
		e.c.Monitor.SetProbes(h.Build(e.probeEnv()))
	}
}

// requiresMet checks that every repository the pipeline file requires has a
// verified release in this run's environment. Nothing is built or locked
// before it passes.
func (e *Engine) requiresMet(r Run, f pipelinefile.File) (string, bool) {
	where := r.Environment
	var met []string
	for _, rq := range f.Requires {
		k, ok := e.store.KnownGood(rq.Repo, r.Environment)
		if !ok {
			k, ok = e.store.KnownGood("hosted:"+rq.Repo, r.Environment)
		}
		if !ok {
			msg := "waiting for " + rq.Repo + " to be released"
			if where != "" {
				msg += " in " + where
			}
			if rq.Why != "" {
				msg += " (" + rq.Why + ")"
			}
			return msg + ": release it first, then retry this release", false
		}
		met = append(met, rq.Repo+" at "+shortSHA(k.Commit))
	}
	if len(met) > 0 {
		e.step(r.ID, "requires", "ok", strings.Join(met, ", "))
	}
	return "", true
}
