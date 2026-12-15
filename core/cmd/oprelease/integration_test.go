//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/preflight"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

// The test binary doubles as a fake `opa`: with OPRELEASE_FAKE_OPA=1 it
// answers `opa eval ... <query>` with a deny set, non-empty when the query
// equals FAKE_OPA_DENY.
func TestMain(m *testing.M) {
	if os.Getenv("OPRELEASE_FAKE_OPA") == "1" {
		q := os.Args[len(os.Args)-1]
		v := "[]"
		if q == os.Getenv("FAKE_OPA_DENY") {
			v = `["0.0.0.0/0 ingress on sg-1"]`
		}
		fmt.Printf(`{"result":[{"expressions":[{"value":%s,"text":%q}]}]}`, v, q)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func put(t *testing.T, path, content string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// repo creates a committed project with one workspace whose state is a file.
func repo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	put(t, filepath.Join(root, "infra/prod/main.tf"), "resource \"null_resource\" \"x\" {}\n")
	put(t, filepath.Join(root, "policies/release.rego"), "package oprelease\n")
	put(t, filepath.Join(root, ".gitignore"), "*.bin\nstate.json\n.oprelease/\nkeys/\nbundle.json\n")
	put(t, filepath.Join(root, "oprelease.json"), `{
  "versionId": "payments-2026.12.09-1",
  "author": "release-bot@oprelease.ai",
  "artifacts": [{"name": "api", "reference": "registry.example.com/payments/api@sha256:`+strings.Repeat("a", 64)+`"}],
  "workspaces": [{"name": "prod", "dir": "infra/prod", "plan": "infra/prod/plan.bin", "state": "infra/prod/state.json"}],
  "opa": {"bundle": "policies"},
  "policies": [
    {"id": "security.signed-images", "category": "security", "query": "data.oprelease.security.deny"},
    {"id": "network.no-public-ingress", "category": "network", "query": "data.oprelease.network.deny"},
    {"id": "cost.monthly-delta", "category": "cost", "query": "data.oprelease.cost.deny"}
  ]
}`)
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "release")
	put(t, filepath.Join(root, "infra/prod/plan.bin"), "PLAN")
	put(t, filepath.Join(root, "infra/prod/state.json"), `{"version":4,"serial":41,"lineage":"l"}`)
	return root
}

type env struct{ root, spec, key, pub, bundle string }

func setup(t *testing.T) env {
	root := repo(t)
	t.Setenv("OPRELEASE_FAKE_OPA", "1")
	e := env{root: root, spec: filepath.Join(root, "oprelease.json"), key: filepath.Join(root, "keys/policy.key"),
		pub: filepath.Join(root, "keys/policy.pub"), bundle: filepath.Join(root, "bundle.json")}
	os.MkdirAll(filepath.Join(root, "keys"), 0o700)
	if code, _, errs := cli(t, "keygen", "--out", filepath.Join(root, "keys/policy")); code != 0 {
		t.Fatal(errs)
	}
	return e
}

func (e env) create(t *testing.T, extra ...string) (int, string, string) {
	return cli(t, append([]string{"bundle", "create", "--spec", e.spec, "--key", e.key, "--out", e.bundle, "--opa", os.Args[0], "--json"}, extra...)...)
}

func (e env) preflight(t *testing.T) (int, preflight.Report) {
	code, out, errs := cli(t, "preflight", "--bundle", e.bundle, "--spec", e.spec, "--trust", e.pub,
		"--state-dir", filepath.Join(e.root, ".oprelease"), "--json")
	var rep preflight.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("preflight output: %v\n%s\n%s", err, out, errs)
	}
	return code, rep
}

func TestEndToEndCreateVerifyPreflight(t *testing.T) {
	e := setup(t)
	code, out, errs := e.create(t)
	if code != 0 {
		t.Fatalf("create exit %d: %s %s", code, out, errs)
	}
	head, _ := exec.Command("git", "-C", e.root, "rev-parse", "HEAD").Output()
	raw, _ := os.ReadFile(e.bundle)
	if !strings.Contains(string(raw), strings.TrimSpace(string(head))) {
		t.Fatal("bundle does not pin the git commit")
	}
	if code, _, errs := cli(t, "bundle", "verify", "--bundle", e.bundle, "--trust", e.pub); code != 0 {
		t.Fatalf("verify exit %d: %s", code, errs)
	}
	code, rep := e.preflight(t)
	if code != 0 || !rep.Ready {
		t.Fatalf("preflight exit %d: %+v", code, rep)
	}
	if _, err := os.Stat(filepath.Join(e.root, ".oprelease")); !os.IsNotExist(err) {
		t.Fatal("preflight created apply state")
	}

	// State moved on after the bundle was cut: drift, not releasable.
	put(t, filepath.Join(e.root, "infra/prod/state.json"), `{"version":4,"serial":42,"lineage":"l"}`)
	if code, rep := e.preflight(t); code != exitDenied || rep.Ready {
		t.Fatalf("drift: exit %d %+v", code, rep)
	}
}

func TestCreateRefusesDirtyTreeAndReportsDenial(t *testing.T) {
	e := setup(t)
	put(t, filepath.Join(e.root, "infra/prod/main.tf"), "# edited, not committed\n")
	if code, _, errs := e.create(t); code != exitErr || !strings.Contains(errs, "uncommitted") {
		t.Fatalf("dirty tree: exit %d %s", code, errs)
	}
	t.Setenv("FAKE_OPA_DENY", "data.oprelease.network.deny")
	code, out, _ := e.create(t, "--allow-dirty")
	if code != exitDenied || !strings.Contains(out, "0.0.0.0/0 ingress") {
		t.Fatalf("denial: exit %d %s", code, out)
	}
	if code, _, _ := cli(t, "bundle", "verify", "--bundle", e.bundle, "--trust", e.pub); code != exitUnverify {
		t.Fatalf("denied bundle verified, exit %d", code)
	}
}

func TestCreateIsReproducibleWithPinnedTimestamp(t *testing.T) {
	e := setup(t)
	ts := "--created-at=2026-12-09T14:00:00Z"
	if code, _, errs := e.create(t, ts); code != 0 {
		t.Fatal(errs)
	}
	a, _ := os.ReadFile(e.bundle)
	time.Sleep(1100 * time.Millisecond)
	e.create(t, ts)
	b, _ := os.ReadFile(e.bundle)
	if string(a) != string(b) {
		t.Fatal("same commit, inputs and timestamp produced a different bundle")
	}
}

// A live runner holding the workspace lease makes preflight exit busy (4),
// the same code oprelease-apply uses; an expired lease is only a warning.
func TestPreflightSeesApplyLeases(t *testing.T) {
	e := setup(t)
	if code, _, errs := e.create(t); code != 0 {
		t.Fatal(errs)
	}
	st, err := lease.NewFileStore(filepath.Join(e.root, ".oprelease", "leases"))
	if err != nil {
		t.Fatal(err)
	}
	m := lease.NewManager(st)
	l, err := m.Acquire(context.Background(), tfapply.LeaseKey("prod"), "other-runner", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if code, rep := e.preflight(t); code != exitBusy || !rep.Busy {
		t.Fatalf("held lease: exit %d %+v", code, rep)
	}
	if err := m.Release(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.preflight(t); code != 0 {
		t.Fatalf("released lease: exit %d", code)
	}
}
