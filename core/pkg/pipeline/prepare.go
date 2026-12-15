package pipeline

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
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
		env = append(env, "TF_VAR_aws_endpoint="+e.c.AWS.Endpoint)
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
	Commit     string
	Src        string
	Spec       bundlebuild.Spec
	Health     monitor.HealthSpec
	Result     bundlebuild.Result
	BundlePath string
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
	r, err := e.tfRunner().Run(ctx, dir, args...)
	if err == nil && (r.ExitCode != 0 || r.Interrupted) {
		err = fmt.Errorf("terraform %s: exit %d: %s", args[0], r.ExitCode, tailStr(r.Stderr, 1500))
	}
	return r.Stdout, err
}

// prepare checks out commit into dir, plans every workspace and builds the
// signed bundle. Workspace names are namespaced by repo ("owner/repo/ws") so
// leases and state keys never collide across repositories.
func (e *Engine) prepare(ctx context.Context, runID, repo, cloneURL, commit, dir, label string) (*prepared, error) {
	tok, err := e.token(ctx)
	if err != nil {
		return nil, fmt.Errorf("github token: %w", err)
	}
	src := filepath.Join(dir, "src")
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := github.Checkout(ctx, e.c.GitBin, cloneURL, commit, src, tok); err != nil {
		return nil, err
	}
	e.step(runID, label+"checkout", "ok", shortSHA(commit))

	spec, err := bundlebuild.LoadSpec(filepath.Join(src, SpecFile))
	if err != nil {
		return nil, err
	}
	health, err := monitor.LoadHealthSpec(filepath.Join(src, HealthFile))
	if err != nil {
		return nil, err
	}
	spec.CommitSHA = commit
	spec.VersionID = spec.VersionID + "+" + shortSHA(commit)
	if spec.OPA.Binary == "" {
		spec.OPA.Binary = e.c.OPABin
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
			return nil, err
		}
		e.step(runID, label+"terraform.init", "ok", w.Name)
		// Planning does not take the state lock: a saved plan is rejected by
		// apply if the state moved since, and apply itself runs under the lease.
		if _, err := e.tf(ctx, w.Dir, "plan", "-input=false", "-no-color", "-lock=false", "-out="+w.Plan); err != nil {
			return nil, err
		}
		js, err := e.tf(ctx, w.Dir, "show", "-json", "-no-color", w.Plan)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(w.PlanJSON, js, 0o600); err != nil {
			return nil, err
		}
		e.step(runID, label+"terraform.plan", "ok", w.Name)
	}

	b := bundlebuild.Builder{Runner: envRunner{e.env()}, Signers: []dsse.Signer{e.c.Signer},
		TerraformBin: e.c.TerraformBin, GitBin: e.c.GitBin}
	res, err := b.Build(ctx, spec)
	if err != nil {
		return nil, err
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
	return &prepared{Commit: commit, Src: src, Spec: spec, Health: health, Result: res, BundlePath: bp}, nil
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
