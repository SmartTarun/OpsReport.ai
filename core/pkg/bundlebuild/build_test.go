package bundlebuild_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/internal/fixtures"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

func build(t *testing.T, spec bundlebuild.Spec, r bundlebuild.Runner, ev bundlebuild.Evaluator) (bundlebuild.Result, error) {
	t.Helper()
	return bundlebuild.Builder{Runner: r, Evaluator: ev, Now: fixedNow, Signers: []dsse.Signer{fixtures.Signer("policy")}}.
		Build(context.Background(), spec)
}

func verifyOpts() bundle.VerifyOptions {
	return bundle.VerifyOptions{PolicyKeys: dsse.NewKeyring(fixtures.Signer("policy").Verifier())}
}

func TestLoadSpecResolvesPathsAndRejectsUnknownFields(t *testing.T) {
	p, root := project(t)
	s, err := bundlebuild.LoadSpec(p)
	if err != nil {
		t.Fatal(err)
	}
	eu, _ := s.Workspace("prod-eu")
	if eu.Dir != filepath.Join(root, "infra/eu") || s.Repo != root || s.OPA.Bundle != filepath.Join(root, "policies") {
		t.Fatalf("paths not resolved: %+v repo=%s", eu, s.Repo)
	}
	write(t, p, `{"versionId":"v","author":"a","workspace":[]}`)
	if _, err := bundlebuild.LoadSpec(p); !errors.Is(err, bundlebuild.ErrInvalidSpec) {
		t.Fatalf("unknown field must be rejected, got %v", err)
	}
	write(t, p, `{"versionId":"v","author":"a","workspaces":[{"name":"w"}],"opa":{"bundle":"p"}}`)
	if _, err := bundlebuild.LoadSpec(p); !errors.Is(err, bundlebuild.ErrInvalidSpec) {
		t.Fatalf("workspace without dir/plan must be rejected, got %v", err)
	}
}

func TestBuildProducesVerifiableBundle(t *testing.T) {
	p, root := project(t)
	s, _ := bundlebuild.LoadSpec(p)
	res, err := build(t, s, newRunner(root), fakeEval{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Denied {
		t.Fatal("all policies allowed but Denied set")
	}
	rep, err := bundle.Verify(res.Bundle, verifyOpts())
	if err != nil {
		t.Fatalf("sealed bundle does not verify: %v", err)
	}
	if rep.BundleDigest != res.Digest || len(rep.Results) != 3 {
		t.Fatalf("report %+v", rep)
	}
	m := res.Bundle.Manifest
	if m.Metadata.CommitSHA != commit || m.Metadata.CreatedAt != "2026-12-09T14:00:00Z" {
		t.Fatalf("metadata %+v", m.Metadata)
	}
	if m.StateBindings[0].Workspace != "prod-eu" || m.StateBindings[0].StateSerial != 41 || m.StateBindings[1].StateSerial != 17 {
		t.Fatalf("state bindings %+v", m.StateBindings)
	}
	// The pinned plan digest is exactly what oprelease-apply checks.
	if err := tfapply.VerifyPlanDigest(filepath.Join(root, "infra/eu/plan.bin"), m.StateBindings[0].PlanDigest); err != nil {
		t.Fatal(err)
	}
	if m.Artifacts[0].Digest != "sha256:"+strings.Repeat("a", 64) {
		t.Fatalf("artifact digest %q", m.Artifacts[0].Digest)
	}
}

func TestBuildIsDeterministic(t *testing.T) {
	p, root := project(t)
	s, _ := bundlebuild.LoadSpec(p)
	a, err := build(t, s, newRunner(root), fakeEval{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := build(t, s, newRunner(root), fakeEval{})
	ea, _ := a.Bundle.Encode()
	eb, _ := b.Bundle.Encode()
	if !bytes.Equal(ea, eb) {
		t.Fatal("same inputs and clock produced different bundles")
	}
}

func TestBuildRecordsDenialsAndEvalErrorsAsSignedDeny(t *testing.T) {
	p, root := project(t)
	s, _ := bundlebuild.LoadSpec(p)
	res, err := build(t, s, newRunner(root), fakeEval{
		"data.oprelease.network.deny": bundlebuild.Outcome{Allowed: false, Violations: []string{"sg-1 allows 0.0.0.0/0"}},
		"data.oprelease.cost.allow":   errors.New("opa: not found"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Denied {
		t.Fatal("Denied not set")
	}
	byID := map[string]bundle.PolicyResult{}
	for _, r := range res.Results {
		byID[r.PolicyID] = r
	}
	if byID["network.no-public-ingress"].Decision != bundle.DecisionDeny || byID["cost.monthly-delta"].Decision != bundle.DecisionDeny {
		t.Fatalf("results %+v", byID)
	}
	if !strings.Contains(byID["cost.monthly-delta"].Violations[0], "evaluation error") {
		t.Fatalf("eval error not recorded: %v", byID["cost.monthly-delta"].Violations)
	}
	if _, err := bundle.Verify(res.Bundle, verifyOpts()); !errors.Is(err, bundle.ErrPolicyDenied) {
		t.Fatalf("denied bundle must fail verification with ErrPolicyDenied, got %v", err)
	}
}

func TestBuildRejects(t *testing.T) {
	cases := map[string]func(s *bundlebuild.Spec, r *fakeRunner, root string){
		"dirty work tree":       func(s *bundlebuild.Spec, r *fakeRunner, _ string) { r.dirty = true },
		"tag-only artifact":     func(s *bundlebuild.Spec, _ *fakeRunner, _ string) { s.Artifacts[0].Reference = "registry/x:latest" },
		"missing cost category": func(s *bundlebuild.Spec, _ *fakeRunner, _ string) { s.Policies = s.Policies[:2] },
		"missing plan": func(s *bundlebuild.Spec, _ *fakeRunner, root string) {
			os.Remove(filepath.Join(root, "infra/eu/plan.bin"))
		},
		"state without serial": func(s *bundlebuild.Spec, _ *fakeRunner, root string) {
			write(t, filepath.Join(root, "infra/eu/state.json"), `{}`)
		},
		"terraform state pull err": func(s *bundlebuild.Spec, r *fakeRunner, _ string) { r.state = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p, root := project(t)
			s, _ := bundlebuild.LoadSpec(p)
			r := newRunner(root)
			mutate(&s, r, root)
			if _, err := build(t, s, r, fakeEval{}); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestBuildAllowDirtyAndCommitOverride(t *testing.T) {
	p, root := project(t)
	s, _ := bundlebuild.LoadSpec(p)
	r := newRunner(root)
	r.dirty = true
	b := bundlebuild.Builder{Runner: r, Evaluator: fakeEval{}, Now: fixedNow, Signers: []dsse.Signer{fixtures.Signer("policy")}, AllowDirty: true}
	if _, err := b.Build(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	s.CommitSHA = strings.Repeat("b", 40)
	r.calls = nil
	res, err := b.Build(context.Background(), s)
	if err != nil || res.Bundle.Manifest.Metadata.CommitSHA != s.CommitSHA {
		t.Fatalf("override ignored: %v", err)
	}
	for _, c := range r.calls {
		if strings.HasPrefix(c, "git") {
			t.Fatalf("git must not run when commitSha is pinned: %s", c)
		}
	}
}

func TestBuildNeedsSigner(t *testing.T) {
	p, root := project(t)
	s, _ := bundlebuild.LoadSpec(p)
	if _, err := (bundlebuild.Builder{Runner: newRunner(root), Evaluator: fakeEval{}}).Build(context.Background(), s); err == nil {
		t.Fatal("build without a signing key must fail")
	}
}

func TestOPAInputBindsBundleDigest(t *testing.T) {
	p, root := project(t)
	s, _ := bundlebuild.LoadSpec(p)
	var seen []byte
	ev := evalFunc(func(in []byte) { seen = in })
	res, err := build(t, s, newRunner(root), ev)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(seen, []byte(res.Digest)) || !bytes.Contains(seen, []byte(`"resource_changes"`)) {
		t.Fatalf("OPA input must carry the bundle digest and plan JSON: %s", seen)
	}
	if res.Results[0].InputDigest != fixtures.SHA256(seen) {
		t.Fatal("inputDigest does not match the document OPA evaluated")
	}
}

type evalFunc func([]byte)

func (f evalFunc) Eval(_ context.Context, _, _ string, in []byte) (bundlebuild.Outcome, error) {
	f(in)
	return bundlebuild.Outcome{Allowed: true}, nil
}
