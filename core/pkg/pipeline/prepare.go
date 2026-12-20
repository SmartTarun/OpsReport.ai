package pipeline

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/cost"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/monitor"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

// env is the environment terraform and opa run with.
func (e *Engine) env() []string {
	env := []string{"TF_IN_AUTOMATION=1", "TF_INPUT=0", "CHECKPOINT_DISABLE=1",
		"TF_PLUGIN_CACHE_DIR=" + filepath.Join(e.c.DataDir, "plugin-cache"),
		"AWS_REGION=" + e.c.Backend.Region, "AWS_DEFAULT_REGION=" + e.c.Backend.Region}
	if cr := e.c.AWS.Creds; cr.AccessKeyID != "" {
		env = append(env, "AWS_ACCESS_KEY_ID="+cr.AccessKeyID, "AWS_SECRET_ACCESS_KEY="+cr.SecretAccessKey)
		if cr.SessionToken != "" {
			env = append(env, "AWS_SESSION_TOKEN="+cr.SessionToken)
		}
	}
	if e.c.AWS.Endpoint != "" {
		// Convention: root modules accept var.aws_endpoint to target LocalStack.
		env = append(env, "TF_VAR_aws_endpoint="+e.c.AWS.Endpoint, "AWS_ENDPOINT_URL="+e.c.AWS.Endpoint)
	}
	return append(env, e.c.TerraformEnv...)
}

func (e *Engine) tfRunner() tfapply.ExecRunner {
	return tfapply.ExecRunner{Bin: e.c.TerraformBin, Env: e.env(), KillGrace: 20 * time.Second}
}

// envRunner is a bundlebuild.Runner that adds the engine environment.
type envRunner struct{ env []string }

func (r envRunner) Run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), r.env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// prepared is a commit checked out, planned and sealed into a bundle.
type prepared struct {
	ns         string // workspace namespace
	Commit     string
	Src        string
	Spec       bundlebuild.Spec
	Health     monitor.HealthSpec
	Result     bundlebuild.Result
	BundlePath string
	Cost       *cost.Report // nil without a pipeline file
	File       *filePlan    // nil for legacy oprelease.json repos
}

func (p *prepared) binding(ws string) (bundle.StateBinding, bool) {
	for _, b := range p.Result.Bundle.Manifest.StateBindings {
		if b.Workspace == ws {
			return b, true
		}
	}
	return bundle.StateBinding{}, false
}

// stateKey is where a workspace's state lives in the backend bucket.
func stateKey(ws string) string { return ws + ".tfstate" }

func (e *Engine) backendConfig(path, ws string) error {
	var b strings.Builder
	q := func(k, v string) { fmt.Fprintf(&b, "%s = %q\n", k, v) }
	q("bucket", e.c.Backend.Bucket)
	q("key", stateKey(ws))
	q("region", e.c.Backend.Region)
	q("dynamodb_table", e.c.Backend.LockTable)
	if ep := e.c.AWS.Endpoint; ep != "" {
		fmt.Fprintf(&b, "endpoints = { s3 = %q, dynamodb = %q, sts = %q }\n", ep, ep, ep)
		for _, k := range []string{"use_path_style", "skip_credentials_validation", "skip_requesting_account_id",
			"skip_metadata_api_check", "skip_region_validation", "skip_s3_checksum"} {
			fmt.Fprintf(&b, "%s = true\n", k)
		}
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

func (e *Engine) tf(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return e.tfEnv(ctx, dir, nil, args...)
}

// tfEnv runs terraform with extra environment variables.
func (e *Engine) tfEnv(ctx context.Context, dir string, extra []string, args ...string) ([]byte, error) {
	rn := e.tfRunner()
	rn.Env = append(slices.Clone(rn.Env), extra...)
	r, err := rn.Run(ctx, dir, args...)
	if err == nil && (r.ExitCode != 0 || r.Interrupted) {
		err = fmt.Errorf("terraform %s: exit %d: %s", args[0], r.ExitCode, tailStr(r.Stderr, 1500))
	}
	return r.Stdout, err
}

// source identifies where a release comes from and where it goes.
type source struct {
	Repo, CloneURL, Kind, Environment string
}

// namespace prefixes workspace names: "owner/repo" without lifecycles,
// "owner/repo/<env>" with them, so each environment has its own state,
// leases and Terraform lock.
func (s source) namespace() string {
	if s.Environment == "" {
		return s.Repo
	}
	return s.Repo + "/" + s.Environment
}

// logicalConfigRoots maps un-namespaced workspace names to config root
// hashes, comparable across environments.
func (p *prepared) logicalConfigRoots() map[string]string {
	out := map[string]string{}
	for _, sb := range p.Result.Bundle.Manifest.StateBindings {
		out[strings.TrimPrefix(sb.Workspace, p.ns+"/")] = sb.ConfigRootHash
	}
	return out
}

// prepare checks out commit into dir, plans every workspace and builds the
// signed bundle. Workspace names are namespaced (see source.namespace) so
// leases and state keys never collide across repositories or environments.
// With an environment, terraform plan sees TF_VAR_environment.
func (e *Engine) prepare(ctx context.Context, runID string, so source, commit, dir, label string) (*prepared, error) {
	src := filepath.Join(dir, "src")
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := e.checkout(ctx, so, commit, src); err != nil {
		return nil, err
	}
	e.step(runID, label+"checkout", "ok", shortSHA(commit))
	return e.prepareSrc(ctx, runID, so, commit, dir, label)
}

// checkout checks out commit into src.
func (e *Engine) checkout(ctx context.Context, so source, commit, src string) error {
	tok := ""
	if so.Kind != SourceHosted {
		var err error
		if tok, err = e.token(ctx); err != nil {
			return fmt.Errorf("github token: %w", err)
		}
	}
	return github.Checkout(ctx, e.c.GitBin, so.CloneURL, commit, src, tok)
}

// prepareSrc is prepare for a commit already checked out in dir/src.
func (e *Engine) prepareSrc(ctx context.Context, runID string, so source, commit, dir, label string) (*prepared, error) {
	repo := so.namespace()
	src := filepath.Join(dir, "src")
	spec, health, fp, err := e.specs(src, dir, so.Environment, so.Repo)
	if err != nil {
		return nil, err
	}
	if fp != nil {
		e.step(runID, label+"pipeline.loaded", "ok", filepath.Base(fp.Path))
		if err := e.vendorModules(ctx, runID, label, fp, spec); err != nil {
			return nil, err
		}
		if label == "" { // a rollback restores a release that already passed its checks
			if err := e.scriptChecks(ctx, runID, fp, src, commit); err != nil {
				return nil, err
			}
		}
	}
	spec.CommitSHA = commit
	spec.VersionID = spec.VersionID + "+" + shortSHA(commit)
	if spec.OPA.Binary == "" {
		spec.OPA.Binary = e.c.OPABin
	}
	var planEnv []string
	if so.Environment != "" {
		planEnv = []string{"TF_VAR_environment=" + so.Environment}
	}
	for i := range spec.Workspaces {
		w := &spec.Workspaces[i]
		w.Name = repo + "/" + w.Name
		w.State = "" // always pin the live backend state (terraform state pull)
		if err := os.MkdirAll(filepath.Dir(w.Plan), 0o755); err != nil {
			return nil, err
		}
		if w.PlanJSON == "" {
			w.PlanJSON = w.Plan + ".json"
		}
		bcfg := filepath.Join(dir, fmt.Sprintf("backend-%d.hcl", i))
		if err := e.backendConfig(bcfg, w.Name); err != nil {
			return nil, err
		}
		// -lockfile=readonly: the committed .terraform.lock.hcl is authoritative.
		// Otherwise init may add provider hashes (e.g. registry zh: hashes vs a
		// plugin-cache install), which changes the config root hash of the same
		// commit and would make a known-good rollback unprovable.
		if _, err := e.tf(ctx, w.Dir, "init", "-input=false", "-no-color", "-reconfigure", "-lockfile=readonly", "-backend-config="+bcfg); err != nil {
			return nil, lockHint(err, w.Name)
		}
		e.step(runID, label+"terraform.init", "ok", w.Name)
	}
	if fp != nil && label == "" {
		if err := e.terraformChecks(ctx, runID, fp, spec); err != nil {
			return nil, err
		}
	}
	for i := range spec.Workspaces {
		w := &spec.Workspaces[i]
		env := planEnv
		if fp != nil {
			// The server's own variables (environment, aws_endpoint) come last
			// and cannot be overridden by the file (validation refuses it too).
			env = append(fp.Resolved.Environ(strings.TrimPrefix(w.Name, repo+"/")), planEnv...)
		}
		// Planning does not take the state lock: a saved plan is rejected by
		// apply if the state moved since, and apply itself runs under the lease.
		if _, err := e.tfEnv(ctx, w.Dir, env, "plan", "-input=false", "-no-color", "-lock=false", "-out="+w.Plan); err != nil {
			return nil, err
		}
		js, err := e.tf(ctx, w.Dir, "show", "-json", "-no-color", w.Plan)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(w.PlanJSON, js, 0o600); err != nil {
			return nil, err
		}
		if label == "" { // keep the plan of a real run, for the cloud agent to scan later
			e.keepPlan(runID, w.Name, js)
		}
		e.step(runID, label+"terraform.plan", "ok", w.Name)
	}

	b := bundlebuild.Builder{Runner: envRunner{e.env()}, Signers: []dsse.Signer{e.c.Signer},
		TerraformBin: e.c.TerraformBin, GitBin: e.c.GitBin}
	b.Evaluator = e.c.Evaluator
	var gate *gateEvaluator
	if fp != nil {
		table := e.c.Prices
		if table == nil {
			table = cost.Default()
		}
		var next bundlebuild.Evaluator = bundlebuild.OPAEvaluator{Bin: spec.OPA.Binary, Runner: b.Runner}
		if e.c.Evaluator != nil {
			next = e.c.Evaluator
		}
		gate = &gateEvaluator{next: next, table: table,
			budget: fp.Resolved.Budget, advisory: label != ""}
		b.Evaluator = gate
	}
	res, err := b.Build(ctx, spec)
	if err != nil {
		return nil, err
	}
	var report *cost.Report
	if gate != nil && gate.report != nil {
		report = gate.report
		e.step(runID, label+"cost.estimated", map[bool]string{true: "ok", false: "fail"}[len(fp.Resolved.Budget.Check(*report)) == 0 || label != ""],
			fmt.Sprintf("%.2f -> %.2f %s/month (%+.2f)", report.Before, report.After, report.Currency, report.Delta))
	}
	raw, err := res.Bundle.Encode()
	if err != nil {
		return nil, err
	}
	bp := e.BundlePath(res.Digest)
	if err := os.WriteFile(bp, raw, 0o644); err != nil {
		return nil, err
	}
	verdict := "ok"
	if res.Denied {
		verdict = "fail"
	}
	e.step(runID, label+"bundle.sealed", verdict, res.Digest)
	return &prepared{ns: repo, Commit: commit, Src: src, Spec: spec, Health: health, Result: res, BundlePath: bp, Cost: report, File: fp}, nil
}

func tailStr(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if len(s) > n {
		s = "..." + s[len(s)-n:]
	}
	return s
}

func denials(rs []bundle.PolicyResult) string {
	var out []string
	for _, p := range rs {
		if p.Decision != bundle.DecisionAllow {
			out = append(out, p.PolicyID+": "+strings.Join(p.Violations, "; "))
		}
	}
	return strings.Join(out, " | ")
}

var planNameRE = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// keepPlan stores a run's plan JSON under the data directory: the work
// directory is removed when the run ends.
func (e *Engine) keepPlan(runID, workspace string, js []byte) {
	dir := filepath.Join(e.c.DataDir, "plans", planNameRE.ReplaceAllString(runID, "_"))
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, planNameRE.ReplaceAllString(workspace, "_")+".json"), js, 0o600)
	_ = os.WriteFile(filepath.Join(dir, planNameRE.ReplaceAllString(workspace, "_")+".name"), []byte(workspace), 0o600)
}

// Plans returns the Terraform plans (workspace -> terraform show -json) a
// run made, for the cloud agent to scan without anyone running Terraform.
func (e *Engine) Plans(runID string) (map[string][]byte, error) {
	dir := filepath.Join(e.c.DataDir, "plans", planNameRE.ReplaceAllString(runID, "_"))
	ms, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, m := range ms {
		js, err := os.ReadFile(m)
		if err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(filepath.Base(m), ".json")
		if n, err := os.ReadFile(strings.TrimSuffix(m, ".json") + ".name"); err == nil {
			name = string(n)
		}
		out[name] = js
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("run %s kept no Terraform plan (only infrastructure runs plan)", runID)
	}
	return out, nil
}

// lockHint adds the fix when the committed lock file was made on another
// platform (a laptop on macOS, a Linux CI) and lacks this server's checksums:
// the lock file stays authoritative, so the fix is to record both platforms.
func lockHint(err error, dir string) error {
	m := err.Error()
	if !strings.Contains(m, "doesn't match any of the checksums") && !strings.Contains(m, "the lock file") && !strings.Contains(m, "locked provider") {
		return err
	}
	return fmt.Errorf("%w\nFix: the committed %s/.terraform.lock.hcl has no checksum for this server's platform (%s_%s). Copy the terraform { required_providers } block into an empty folder, run\n  terraform providers lock -platform=linux_amd64 -platform=windows_amd64 -platform=darwin_arm64\nthere, and commit the .terraform.lock.hcl it writes in place of this one", err, dir, runtime.GOOS, runtime.GOARCH)
}
