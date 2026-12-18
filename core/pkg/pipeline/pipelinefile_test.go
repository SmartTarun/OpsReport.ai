package pipeline

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/modules"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
)

// fakeTerraform records the TF_VAR_* environment of plan and turns
// TF_VAR_instance_type into a one-instance plan, so cost gates can be tested
// without providers.
const fakeTerraform = `#!/bin/sh
cmd="$1"; shift
case "$cmd" in
  init|validate) exit 0 ;;
  fmt) [ -f BADFMT ] && { echo "main.tf" ; exit 3; }; exit 0 ;;
  plan)
    for a in "$@"; do case "$a" in -out=*) out="${a#-out=}" ;; esac; done
    env | grep '^TF_VAR_' | sort > "$out.env"
    test -f .modules/vpc/main.tf && echo vendored >> "$out.env"
    printf '{"resource_changes":[{"address":"aws_instance.app","mode":"managed","type":"aws_instance","change":{"actions":["create"],"before":null,"after":{"instance_type":"%s"}}}]}' "$TF_VAR_instance_type" > "$out.fake"
    echo plan > "$out" ;;
  show) for a in "$@"; do p="$a"; done; cat "$p.fake" ;;
  state) echo '{"serial":3,"lineage":"x"}' ;;
  *) echo "unexpected terraform $cmd" >&2; exit 1 ;;
esac
`

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	for p, c := range files {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const pipelineYAML = `version: 1
name: shop
variables: {region: us-east-1, tags: {team: payments}}
modules: [{name: vpc, version: 1.0.0}]
workspaces:
  - {name: app, dir: infra/app, dependsOn: [net]}
  - {name: net, dir: infra/net}
checks:
  - {name: format, terraform: fmt}
  - {name: unit tests, run: "test -f infra/app/main.tf && echo ok"}
policies:
  rules:
    - {id: security.baseline, category: security, query: data.oprelease.security.deny}
    - {id: network.no-public-ingress, category: network, query: data.oprelease.network.deny}
cost: {maxIncrease: 100}
monitoring: {probes: [{name: up, type: http, url: "http://127.0.0.1:1/healthz"}]}
environments:
  dev: {variables: {instance_type: t3.small}}
  prod: {variables: {instance_type: m5.xlarge}, cost: {maxIncrease: 50}}
`

type fileFixture struct {
	runID  *string
	e      *Engine
	repo   string
	commit string
}

func newFileFixture(t *testing.T, scripts bool, extra map[string]string) fileFixture {
	t.Helper()
	bin := t.TempDir()
	tf := filepath.Join(bin, "terraform")
	os.WriteFile(tf, []byte(fakeTerraform), 0o755)

	cat := t.TempDir()
	gitIn(t, cat, "init", "-q", "-b", "main")
	writeFiles(t, cat, map[string]string{"vpc/main.tf": "variable \"cidr\" {}\n"})
	gitIn(t, cat, "add", ".")
	gitIn(t, cat, "commit", "-qm", "vpc")
	gitIn(t, cat, "tag", "vpc/v1.0.0")

	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "main")
	files := map[string]string{".oprelease.yml": pipelineYAML, "infra/app/main.tf": "module \"vpc\" { source = \"./.modules/vpc\" }\n",
		"infra/net/main.tf": "# net\n", "policies/net.rego": "package oprelease.network\n"}
	for k, v := range extra {
		files[k] = v
	}
	writeFiles(t, repo, files)
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-qm", "init")
	e := newEngine(t, Config{TerraformBin: tf, Modules: &modules.Catalog{Repo: cat}, RunScripts: scripts, Evaluator: allowAll{}})
	return fileFixture{runID: new(string), e: e, repo: repo, commit: gitIn(t, repo, "rev-parse", "HEAD")}
}

func (f fileFixture) prepare(t *testing.T, env string) (*prepared, error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "work")
	run, _, err := f.e.store.create(Run{DeliveryID: "test-" + env, Repo: "hosted:o/shop", Status: StatusRunning})
	if err != nil {
		t.Fatal(err)
	}
	*f.runID = run.ID
	return f.e.prepare(context.Background(), run.ID, source{"hosted:o/shop", f.repo, SourceHosted, env}, f.commit, dir, "")
}

func TestPipelineFile_DrivesTheRelease(t *testing.T) {
	f := newFileFixture(t, true, nil)
	p, err := f.prepare(t, "dev")
	if err != nil {
		t.Fatal(err)
	}
	// dependency order: net before app, namespaced per environment
	if ws := p.Spec.Workspaces; ws[0].Name != "hosted:o/shop/dev/net" || ws[1].Name != "hosted:o/shop/dev/app" {
		t.Fatalf("order %v, %v", ws[0].Name, ws[1].Name)
	}
	env, _ := os.ReadFile(p.Spec.Workspaces[1].Plan + ".env")
	for _, want := range []string{"TF_VAR_environment=dev", "TF_VAR_instance_type=t3.small", "TF_VAR_region=us-east-1",
		`TF_VAR_tags={"team":"payments"}`, "vendored"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("plan env lacks %q:\n%s", want, env)
		}
	}
	// the cost gate is a signed attestation in the bundle, and allows 15.18/month
	var costResult *bundle.PolicyResult
	for i, r := range p.Result.Results {
		if r.PolicyID == pipelinefile.CostPolicyID {
			costResult = &p.Result.Results[i]
		}
	}
	if costResult == nil || costResult.Decision != bundle.DecisionAllow || p.Result.Denied {
		t.Fatalf("cost gate %+v denied=%v", costResult, p.Result.Denied)
	}
	if len(p.Result.Bundle.PolicyAttestations) != len(p.Result.Results) {
		t.Fatal("cost result not attested")
	}
	if p.Cost == nil || p.Cost.After != 30.36 { // two workspaces, one t3.small each
		t.Fatalf("cost %+v", p.Cost)
	}
	steps := strings.Join(stepNames(f.e, *f.runID), ",")
	for _, s := range []string{"pipeline.loaded", "module.vendored", "check", "cost.estimated", "bundle.sealed"} {
		if !strings.Contains(steps, s) {
			t.Errorf("missing step %s in %s", s, steps)
		}
	}
	// the vendored module is pinned by the config root hash
	if _, err := os.Stat(filepath.Join(p.Spec.Workspaces[1].Dir, ".modules", "vpc", "main.tf")); err != nil {
		t.Fatal(err)
	}
}

func stepNames(e *Engine, id string) []string {
	r, _ := e.store.Get(id)
	var out []string
	for _, s := range r.Steps {
		out = append(out, s.Name)
	}
	return out
}

func TestPipelineFile_CostGateDeniesOverBudget(t *testing.T) {
	f := newFileFixture(t, true, nil)
	p, err := f.prepare(t, "prod") // m5.xlarge = 140.16/month, prod allows +50
	if err != nil {
		t.Fatal(err)
	}
	if !p.Result.Denied || !strings.Contains(denials(p.Result.Results), "more than the allowed 50.00 USD") {
		t.Fatalf("denied=%v %s", p.Result.Denied, denials(p.Result.Results))
	}
	// A rollback re-plan is never blocked by cost; the finding stays as advice.
	dir := filepath.Join(t.TempDir(), "rb")
	rb, err := f.e.prepare(context.Background(), "run-2", source{"hosted:o/shop", f.repo, SourceHosted, "prod"}, f.commit, dir, "rollback.")
	if err != nil || rb.Result.Denied || rb.Cost == nil || rb.Cost.After != 280.32 {
		t.Fatalf("rollback: %v %+v", err, rb)
	}
}

func TestPipelineFile_ChecksStopTheRelease(t *testing.T) {
	f := newFileFixture(t, false, nil)
	if _, err := f.prepare(t, "dev"); err == nil || !strings.Contains(err.Error(), "does not run scripts") {
		t.Fatalf("scripts disabled: %v", err)
	}
	g := newFileFixture(t, true, map[string]string{"infra/app/BADFMT": "x"})
	if _, err := g.prepare(t, "dev"); err == nil || !strings.Contains(err.Error(), `check "format" failed in workspace`) {
		t.Fatalf("fmt: %v", err)
	}
	h := newFileFixture(t, true, map[string]string{".oprelease.yml": strings.Replace(pipelineYAML, "version: 1.0.0", "version: 9.9.9", 1)})
	if _, err := h.prepare(t, "dev"); err == nil || !strings.Contains(err.Error(), "no version 9.9.9") {
		t.Fatalf("missing module: %v", err)
	}
	i := newFileFixture(t, true, map[string]string{".oprelease.yml": "version: 1\nworkspaces: []\n"})
	if _, err := i.prepare(t, "dev"); err == nil || !strings.Contains(err.Error(), "line") {
		t.Fatalf("invalid file: %v", err)
	}
}

func TestPipelineFile_TriggerForHostedPushes(t *testing.T) {
	f := newFileFixture(t, true, map[string]string{".oprelease.yml": strings.Replace(pipelineYAML, "name: shop\n",
		"name: shop\ntrigger: {branches: [main, \"release/*\"], paths: [\"infra/**\"]}\n", 1)})
	ev := push("release/2", f.commit)
	ev.Repo.FullName, ev.Repo.CloneURL = "hosted:o/shop", f.repo
	if r, _, _ := f.e.SubmitHosted("d1", ev); r.Status != StatusQueued {
		t.Fatalf("release branch: %+v", r)
	}
	// a docs-only change does not release
	writeFiles(t, f.repo, map[string]string{"README.md": "docs\n"})
	gitIn(t, f.repo, "add", ".")
	gitIn(t, f.repo, "commit", "-qm", "docs")
	ev2 := push("main", gitIn(t, f.repo, "rev-parse", "HEAD"))
	ev2.Before = f.commit
	ev2.Repo.FullName, ev2.Repo.CloneURL = "hosted:o/shop", f.repo
	if r, _, _ := f.e.SubmitHosted("d2", ev2); r.Status != StatusIgnored || !strings.Contains(r.Reason, "trigger.paths") {
		t.Fatalf("docs push: %+v", r)
	}
	ev3 := push("feature/x", f.commit)
	ev3.Repo.FullName, ev3.Repo.CloneURL = "hosted:o/shop", f.repo
	if r, _, _ := f.e.SubmitHosted("d3", ev3); r.Status != StatusIgnored {
		t.Fatalf("feature branch: %+v", r)
	}
}

type allowAll struct{}

func (allowAll) Eval(context.Context, string, string, []byte) (bundlebuild.Outcome, error) {
	return bundlebuild.Outcome{Allowed: true}, nil
}

// A hosted push with no pipeline file at all (neither .oprelease.yml nor the
// legacy oprelease.json) has nothing to deploy: it is ignored, not failed.
func TestHostedPush_NoPipelineFileIsIgnored(t *testing.T) {
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "main")
	writeFiles(t, repo, map[string]string{"README.md": "# docs\n"})
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-qm", "init")
	e := newEngine(t, Config{})
	ev := push("main", gitIn(t, repo, "rev-parse", "HEAD"))
	ev.Repo.FullName, ev.Repo.CloneURL = "hosted:o/docs", repo
	if r, _, _ := e.SubmitHosted("n1", ev); r.Status != StatusIgnored || !strings.Contains(r.Reason, "no pipeline file") {
		t.Fatalf("push without a pipeline file: %+v", r)
	}
	writeFiles(t, repo, map[string]string{SpecFile: "{}\n"})
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-qm", "legacy spec")
	ev2 := push("main", gitIn(t, repo, "rev-parse", "HEAD"))
	ev2.Repo.FullName, ev2.Repo.CloneURL = "hosted:o/docs", repo
	if r, _, _ := e.SubmitHosted("n2", ev2); r.Status != StatusQueued {
		t.Fatalf("legacy spec push: %+v", r)
	}
}
