package preflight_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/internal/fixtures"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/policy"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/preflight"
)

func TestReadyWhenNothingDrifted(t *testing.T) {
	sb, s, _ := sealed(t)
	rep, err := preflight.Run(context.Background(), sb, opts(s))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Ready || rep.Busy {
		t.Fatalf("expected ready: %+v", rep)
	}
	for _, c := range rep.Checks {
		if c.Status != preflight.Pass {
			t.Fatalf("check %+v", c)
		}
	}
}

func TestDriftIsDetected(t *testing.T) {
	cases := map[string]struct {
		mutate func(root string)
		check  string
	}{
		"config edited": {func(r string) { write(t, filepath.Join(r, "prod-eu/main.tf"), "changed") }, "drift.config"},
		"plan replaced": {func(r string) { write(t, filepath.Join(r, "prod-eu/plan.bin"), "OTHER") }, "drift.plan"},
		"state advanced": {func(r string) {
			write(t, filepath.Join(r, "prod-eu/state.json"), `{"version":4,"serial":8,"lineage":"prod-eu"}`)
		}, "drift.state"},
		"state rewritten same serial": {func(r string) {
			write(t, filepath.Join(r, "prod-eu/state.json"), `{"version":4,"serial":7,"lineage":"other"}`)
		}, "drift.state"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			sb, s, root := sealed(t)
			c.mutate(root)
			rep, err := preflight.Run(context.Background(), sb, opts(s))
			if err != nil {
				t.Fatal(err)
			}
			if rep.Ready || status(rep, c.check, "prod-eu") != preflight.Fail || status(rep, c.check, "prod-us") != preflight.Pass {
				t.Fatalf("drift not isolated to prod-eu %s: %+v", c.check, rep.Checks)
			}
		})
	}
}

func TestBundleProblemsFail(t *testing.T) {
	t.Run("untrusted key", func(t *testing.T) {
		sb, s, _ := sealed(t)
		o := opts(s)
		o.Verify.PolicyKeys = dsse.NewKeyring(fixtures.Signer("someone-else").Verifier())
		rep, _ := preflight.Run(context.Background(), sb, o)
		if rep.Ready || status(rep, "bundle.attestations", "") != preflight.Fail {
			t.Fatalf("%+v", rep.Checks)
		}
	})
	t.Run("manifest tampered after signing", func(t *testing.T) {
		sb, s, _ := sealed(t)
		sb.Manifest.Metadata.Author = "mallory"
		rep, _ := preflight.Run(context.Background(), sb, opts(s))
		if rep.Ready || status(rep, "bundle.attestations", "") != preflight.Fail {
			t.Fatalf("%+v", rep.Checks)
		}
	})
	t.Run("invalid manifest", func(t *testing.T) {
		sb, s, _ := sealed(t)
		sb.Manifest.Policies = sb.Manifest.Policies[:1]
		rep, _ := preflight.Run(context.Background(), sb, opts(s))
		if rep.Ready || status(rep, "bundle.manifest", "") != preflight.Fail {
			t.Fatalf("%+v", rep.Checks)
		}
	})
	t.Run("workspace missing from spec", func(t *testing.T) {
		sb, s, _ := sealed(t)
		s.Workspaces = s.Workspaces[:1]
		rep, _ := preflight.Run(context.Background(), sb, opts(s))
		if rep.Ready || status(rep, "workspace.spec", "prod-us") != preflight.Fail {
			t.Fatalf("%+v", rep.Checks)
		}
	})
}

type gate struct {
	allow bool
	err   error
	saw   []policy.Subject
}

func (g *gate) Name() string { return "test-gate" }
func (g *gate) Evaluate(_ context.Context, s policy.Subject) (policy.Decision, error) {
	g.saw = append(g.saw, s)
	return policy.Decision{Allowed: g.allow, Reason: "test"}, g.err
}

func TestPromotionGates(t *testing.T) {
	sb, s, _ := sealed(t)
	g := &gate{allow: true}
	o := opts(s)
	o.Gates, o.Subject = policy.Chain{g}, policy.Subject{Principal: "alice"}
	rep, _ := preflight.Run(context.Background(), sb, o)
	if !rep.Ready || len(g.saw) != 2 || g.saw[0].Action != "promote" || g.saw[0].Target != "prod-eu" || g.saw[0].Principal != "alice" {
		t.Fatalf("ready=%v saw=%+v", rep.Ready, g.saw)
	}
	for _, bad := range []*gate{{allow: false}, {err: errors.New("idp down")}} {
		o.Gates = policy.Chain{bad}
		rep, _ := preflight.Run(context.Background(), sb, o)
		if rep.Ready || status(rep, "gate.promote", "prod-eu") != preflight.Fail {
			t.Fatalf("gate must fail closed: %+v", rep.Checks)
		}
	}
}

func TestReportCarriesBundleDigest(t *testing.T) {
	sb, s, _ := sealed(t)
	rep, _ := preflight.Run(context.Background(), sb, opts(s))
	d, _ := sb.Manifest.Digest()
	if rep.BundleDigest != d {
		t.Fatal("digest mismatch")
	}
	_ = bundle.SchemaVersion
}
