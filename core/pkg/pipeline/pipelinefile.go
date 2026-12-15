package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/cost"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/monitor"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
)

// costQuery marks the built-in cost gate in a bundle's policy list.
const costQuery = "builtin:oprelease.cost.budget"

// filePlan is a release driven by .oprelease.yml.
type filePlan struct {
	Path     string
	File     pipelinefile.File
	Resolved pipelinefile.Resolved
}

// specs loads the release definition from src: .oprelease.yml when present,
// otherwise the legacy oprelease.json + oprelease.health.json.
func (e *Engine) specs(src, dir, env, repo string) (bundlebuild.Spec, monitor.HealthSpec, *filePlan, error) {
	p := pipelinefile.Find(src)
	if p == "" {
		spec, err := bundlebuild.LoadSpec(filepath.Join(src, SpecFile))
		if err != nil {
			return spec, monitor.HealthSpec{}, nil, err
		}
		health, err := monitor.LoadHealthSpec(filepath.Join(src, HealthFile))
		return spec, health, nil, err
	}
	f, err := pipelinefile.Load(p)
	if err != nil {
		return bundlebuild.Spec{}, monitor.HealthSpec{}, nil, fmt.Errorf("%s: %w", filepath.Base(p), err)
	}
	r, err := f.For(env)
	if err != nil {
		return bundlebuild.Spec{}, monitor.HealthSpec{}, nil, err
	}
	name := f.Name
	if name == "" {
		name = path.Base(strings.TrimPrefix(repo, "hosted:"))
	}
	spec := bundlebuild.Spec{VersionID: name, Author: "oprelease-pipeline", Repo: src}
	for _, a := range f.Artifacts {
		spec.Artifacts = append(spec.Artifacts, bundlebuild.SpecArtifact{Name: a.Name, Reference: a.Image})
	}
	for _, ws := range r.Order {
		plan := filepath.Join(dir, "plans", ws, "plan.bin")
		spec.Workspaces = append(spec.Workspaces, bundlebuild.SpecWorkspace{Name: ws,
			Dir: filepath.Join(src, filepath.FromSlash(r.Dirs[ws])), Plan: plan, PlanJSON: plan + ".json"})
	}
	pol := f.Policies.Dir
	if pol == "" {
		pol = "policies"
	}
	spec.OPA.Bundle = filepath.Join(src, filepath.FromSlash(pol))
	if st, err := os.Stat(spec.OPA.Bundle); err != nil || !st.IsDir() {
		if len(f.Policies.Rules) > 0 {
			return spec, monitor.HealthSpec{}, nil, fmt.Errorf("policies.dir %q does not exist", pol)
		}
		spec.OPA.Bundle = filepath.Join(dir, "no-policies")
		if err := os.MkdirAll(spec.OPA.Bundle, 0o755); err != nil {
			return spec, monitor.HealthSpec{}, nil, err
		}
	}
	for _, rule := range f.Policies.Rules {
		spec.Policies = append(spec.Policies, bundlebuild.SpecPolicy{ID: rule.ID, Category: rule.Category, Query: rule.Query})
	}
	spec.Policies = append(spec.Policies, bundlebuild.SpecPolicy{ID: pipelinefile.CostPolicyID, Category: "cost", Query: costQuery})
	return spec, r.Health, &filePlan{Path: p, File: f, Resolved: r}, nil
}

// vendorModules writes every pinned catalog module into every workspace.
func (e *Engine) vendorModules(ctx context.Context, runID, label string, fp *filePlan, spec bundlebuild.Spec) error {
	if len(fp.File.Modules) == 0 {
		return nil
	}
	if e.c.Modules == nil {
		return fmt.Errorf("the pipeline uses catalog modules, but this server has no module catalog configured")
	}
	for _, m := range fp.File.Modules {
		var used string
		for _, w := range spec.Workspaces {
			v, err := e.c.Modules.Vendor(ctx, m.Name, m.Version, filepath.Join(w.Dir, bundlebuild.VendorDir, m.Name))
			if err != nil {
				return err
			}
			used = v.Tag + " " + shortSHA(v.Commit)
		}
		e.step(runID, label+"module.vendored", "ok", used)
	}
	return nil
}

// scriptChecks runs the file's `run` checks at the repository root, with no
// server credentials in the environment.
func (e *Engine) scriptChecks(ctx context.Context, runID string, fp *filePlan, src, commit string) error {
	for _, c := range fp.File.Checks {
		if c.Run == "" {
			continue
		}
		if !e.c.RunScripts {
			return fmt.Errorf("check %q runs a script, and this server does not run scripts (set OPRELEASE_RUN_SCRIPTS=true to allow it)", c.Name)
		}
		timeout := 10 * time.Minute
		if c.Timeout != "" {
			timeout, _ = time.ParseDuration(c.Timeout)
		}
		cctx, cancel := context.WithTimeout(ctx, timeout)
		home, _ := os.MkdirTemp("", "oprelease-check-")
		cmd := exec.CommandContext(cctx, "sh", "-c", c.Run)
		cmd.Dir = src
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "LANG=C.UTF-8", "CI=true",
			"OPRELEASE_COMMIT=" + commit, "OPRELEASE_ENVIRONMENT=" + fp.Resolved.Environment}
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		cancel()
		os.RemoveAll(home)
		if err != nil {
			e.step(runID, "check", "fail", c.Name+": "+tailStr(out.Bytes(), 600))
			return fmt.Errorf("check %q failed: %v: %s", c.Name, err, tailStr(out.Bytes(), 1500))
		}
		e.step(runID, "check", "ok", c.Name)
	}
	return nil
}

// terraformChecks runs fmt/validate checks in every (initialised) workspace.
func (e *Engine) terraformChecks(ctx context.Context, runID string, fp *filePlan, spec bundlebuild.Spec) error {
	for _, c := range fp.File.Checks {
		if c.Terraform == "" {
			continue
		}
		for _, w := range spec.Workspaces {
			args := []string{"validate", "-no-color"}
			if c.Terraform == "fmt" {
				args = []string{"fmt", "-check", "-recursive", "-no-color"}
			}
			if out, err := e.tf(ctx, w.Dir, args...); err != nil {
				e.step(runID, "check", "fail", c.Name+" ("+w.Name+")")
				return fmt.Errorf("check %q failed in workspace %s: %v %s", c.Name, w.Name, err, tailStr(out, 600))
			}
		}
		e.step(runID, "check", "ok", c.Name)
	}
	return nil
}

// gateEvaluator answers the built-in cost gate and passes every other query
// to OPA. Its outcome is sealed in the bundle like any policy result.
type gateEvaluator struct {
	next     bundlebuild.Evaluator
	table    *cost.Table
	budget   cost.Budget
	advisory bool // rollbacks are never blocked by cost
	report   *cost.Report
}

func (g *gateEvaluator) Eval(ctx context.Context, dir, query string, input []byte) (bundlebuild.Outcome, error) {
	if query != costQuery {
		return g.next.Eval(ctx, dir, query, input)
	}
	var in struct {
		Plans map[string]json.RawMessage `json:"plans"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return bundlebuild.Outcome{}, err
	}
	rep, err := g.table.Estimate(in.Plans)
	if err != nil {
		return bundlebuild.Outcome{}, err
	}
	g.report = &rep
	v := g.budget.Check(rep)
	if g.advisory { // reported in the cost.estimated step, never blocks a rollback
		return bundlebuild.Outcome{Allowed: true}, nil
	}
	return bundlebuild.Outcome{Allowed: len(v) == 0, Violations: v}, nil
}
