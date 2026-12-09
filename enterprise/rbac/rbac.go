// Package rbac is an Enterprise promotion gate: group/tenant/action/target
// bindings. It depends on core only through core/pkg/policy.
package rbac

import (
	"context"
	"fmt"
	"path"
	"slices"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/policy"
)

// Binding grants Group, inside Tenant, the listed Actions on Targets.
// Targets are path.Match globs ("prod/*").
type Binding struct {
	Group   string
	Tenant  string
	Actions []string
	Targets []string
}

type Gate struct{ bindings []Binding }

func New(b []Binding) *Gate { return &Gate{bindings: slices.Clone(b)} }

func (g *Gate) Name() string { return "enterprise/rbac" }

func (g *Gate) Evaluate(_ context.Context, s policy.Subject) (policy.Decision, error) {
	for _, b := range g.bindings {
		if b.Tenant != s.Tenant || !slices.Contains(s.Groups, b.Group) || !slices.Contains(b.Actions, s.Action) {
			continue
		}
		for _, pat := range b.Targets {
			ok, err := path.Match(pat, s.Target)
			if err != nil {
				return policy.Decision{}, fmt.Errorf("bad target pattern %q: %w", pat, err)
			}
			if ok {
				return policy.Decision{Allowed: true,
					Reason: fmt.Sprintf("group %s may %s %s in tenant %s", b.Group, s.Action, s.Target, s.Tenant)}, nil
			}
		}
	}
	return policy.Decision{Allowed: false,
		Reason: fmt.Sprintf("no binding lets %v %s %s in tenant %s", s.Groups, s.Action, s.Target, s.Tenant)}, nil
}
