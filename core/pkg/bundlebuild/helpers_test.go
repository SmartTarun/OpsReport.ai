package bundlebuild_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
)

const commit = "9fceb02d0ae598e95dc970b74767f19372d61af8"

var fixedNow = func() time.Time { return time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC) }

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeRunner answers git and terraform commands from a table.
type fakeRunner struct {
	dirty bool
	state map[string]string // dir -> terraform state pull output
	calls []string
}

func (f *fakeRunner) Run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch {
	case name == "git" && args[0] == "rev-parse":
		return []byte(commit + "\n"), nil
	case name == "git" && args[0] == "status":
		if f.dirty {
			return []byte(" M main.tf\n"), nil
		}
		return nil, nil
	case name == "terraform" && args[0] == "state":
		if s, ok := f.state[dir]; ok {
			return []byte(s), nil
		}
		return nil, fmt.Errorf("no state for %s", dir)
	}
	return nil, fmt.Errorf("unexpected command %s %v", name, args)
}

// fakeEval returns a fixed outcome per query.
type fakeEval map[string]any // query -> bundlebuild.Outcome or error

func (f fakeEval) Eval(_ context.Context, _, query string, input []byte) (bundlebuild.Outcome, error) {
	switch v := f[query].(type) {
	case bundlebuild.Outcome:
		return v, nil
	case error:
		return bundlebuild.Outcome{}, v
	}
	return bundlebuild.Outcome{Allowed: true}, nil
}

// project lays out a release spec with two workspaces and an OPA bundle dir.
func project(t *testing.T) (specPath string, root string) {
	t.Helper()
	root = t.TempDir()
	write(t, filepath.Join(root, "infra/eu/main.tf"), "resource \"null_resource\" \"a\" {}\n")
	write(t, filepath.Join(root, "infra/eu/.terraform.lock.hcl"), "# lock\n")
	write(t, filepath.Join(root, "infra/eu/plan.bin"), "PLAN-EU")
	write(t, filepath.Join(root, "infra/eu/state.json"), `{"version":4,"serial":41,"lineage":"eu"}`)
	write(t, filepath.Join(root, "infra/us/main.tf"), "resource \"null_resource\" \"b\" {}\n")
	write(t, filepath.Join(root, "infra/us/plan.bin"), "PLAN-US")
	write(t, filepath.Join(root, "infra/us/plan.json"), `{"resource_changes":[]}`)
	write(t, filepath.Join(root, "policies/release.rego"), "package oprelease\n")
	specPath = filepath.Join(root, "oprelease.json")
	write(t, specPath, `{
  "versionId": "payments-2026.12.09-1",
  "author": "release-bot@oprelease.ai",
  "artifacts": [{"name": "api", "reference": "registry.example.com/payments/api@sha256:`+strings.Repeat("a", 64)+`"}],
  "workspaces": [
    {"name": "prod-us", "dir": "infra/us", "plan": "infra/us/plan.bin", "planJson": "infra/us/plan.json"},
    {"name": "prod-eu", "dir": "infra/eu", "plan": "infra/eu/plan.bin", "state": "infra/eu/state.json"}
  ],
  "opa": {"bundle": "policies"},
  "policies": [
    {"id": "security.signed-images", "category": "security", "query": "data.oprelease.security.deny"},
    {"id": "network.no-public-ingress", "category": "network", "query": "data.oprelease.network.deny"},
    {"id": "cost.monthly-delta", "category": "cost", "query": "data.oprelease.cost.allow"}
  ]
}`)
	return specPath, root
}

func newRunner(root string) *fakeRunner {
	return &fakeRunner{state: map[string]string{
		filepath.Join(root, "infra/us"): `{"version":4,"serial":17,"lineage":"us"}`,
	}}
}
