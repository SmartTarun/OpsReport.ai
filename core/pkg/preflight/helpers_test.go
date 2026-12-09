package preflight_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/internal/fixtures"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/preflight"
)

var t0 = time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

type allow struct{}

func (allow) Eval(context.Context, string, string, []byte) (bundlebuild.Outcome, error) {
	return bundlebuild.Outcome{Allowed: true}, nil
}

// sealed builds a two-workspace bundle from files under a temp dir.
func sealed(t *testing.T) (bundle.SealedBundle, bundlebuild.Spec, string) {
	t.Helper()
	root := t.TempDir()
	for _, ws := range []string{"prod-eu", "prod-us"} {
		write(t, filepath.Join(root, ws, "main.tf"), "resource \"null_resource\" \""+ws+"\" {}\n")
		write(t, filepath.Join(root, ws, "plan.bin"), "PLAN-"+ws)
		write(t, filepath.Join(root, ws, "state.json"), `{"version":4,"serial":7,"lineage":"`+ws+`"}`)
	}
	write(t, filepath.Join(root, "policies/p.rego"), "package oprelease\n")
	s := bundlebuild.Spec{
		VersionID: "v1", Author: "bot", CommitSHA: strings.Repeat("c", 40),
		Artifacts: []bundlebuild.SpecArtifact{{Name: "api", Reference: "r/api@sha256:" + strings.Repeat("a", 64)}},
		OPA:       bundlebuild.SpecOPA{Bundle: filepath.Join(root, "policies")},
		Policies: []bundlebuild.SpecPolicy{
			{ID: "cost.x", Category: "cost", Query: "q"}, {ID: "network.x", Category: "network", Query: "q"}, {ID: "security.x", Category: "security", Query: "q"},
		},
	}
	for _, ws := range []string{"prod-eu", "prod-us"} {
		d := filepath.Join(root, ws)
		s.Workspaces = append(s.Workspaces, bundlebuild.SpecWorkspace{Name: ws, Dir: d, Plan: filepath.Join(d, "plan.bin"), State: filepath.Join(d, "state.json")})
	}
	res, err := bundlebuild.Builder{Evaluator: allow{}, Now: func() time.Time { return t0 }, Signers: []dsse.Signer{fixtures.Signer("policy")}}.
		Build(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	return res.Bundle, s, root
}

func opts(s bundlebuild.Spec) preflight.Options {
	return preflight.Options{
		Verify: bundle.VerifyOptions{PolicyKeys: dsse.NewKeyring(fixtures.Signer("policy").Verifier())},
		Spec:   s, Now: func() time.Time { return t0 },
	}
}

func status(r preflight.Report, name, ws string) string {
	for _, c := range r.Checks {
		if c.Name == name && c.Workspace == ws {
			return c.Status
		}
	}
	return "missing"
}
