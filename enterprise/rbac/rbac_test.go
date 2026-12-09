package rbac_test

import (
	"context"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/policy"
	"github.com/SmartTarun/OpsReport.ai/enterprise/rbac"
)

var _ policy.Gate = (*rbac.Gate)(nil) // compile-time: enterprise plugs into core's public contract

func gate() *rbac.Gate {
	return rbac.New([]rbac.Binding{
		{Group: "sre", Tenant: "acme", Actions: []string{"promote", "rollback"}, Targets: []string{"prod/*"}},
		{Group: "dev", Tenant: "acme", Actions: []string{"promote"}, Targets: []string{"staging/*"}},
	})
}

func TestRBAC(t *testing.T) {
	cases := []struct {
		name string
		s    policy.Subject
		want bool
	}{
		{"sre promotes prod", policy.Subject{Groups: []string{"sre"}, Tenant: "acme", Action: "promote", Target: "prod/network"}, true},
		{"dev cannot touch prod", policy.Subject{Groups: []string{"dev"}, Tenant: "acme", Action: "promote", Target: "prod/network"}, false},
		{"dev promotes staging", policy.Subject{Groups: []string{"dev"}, Tenant: "acme", Action: "promote", Target: "staging/api"}, true},
		{"dev cannot rollback", policy.Subject{Groups: []string{"dev"}, Tenant: "acme", Action: "rollback", Target: "staging/api"}, false},
		{"tenant boundary holds", policy.Subject{Groups: []string{"sre"}, Tenant: "globex", Action: "promote", Target: "prod/network"}, false},
		{"no groups denied", policy.Subject{Tenant: "acme", Action: "promote", Target: "prod/network"}, false},
		{"glob does not overmatch", policy.Subject{Groups: []string{"sre"}, Tenant: "acme", Action: "promote", Target: "production/x"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, err := gate().Evaluate(context.Background(), c.s)
			if err != nil {
				t.Fatal(err)
			}
			if d.Allowed != c.want || d.Reason == "" {
				t.Fatalf("got %+v want allowed=%v", d, c.want)
			}
		})
	}
}

func TestRBACInChain(t *testing.T) {
	_, err := policy.Chain{gate()}.Evaluate(context.Background(),
		policy.Subject{Groups: []string{"dev"}, Tenant: "acme", Action: "promote", Target: "prod/db"})
	if err == nil {
		t.Fatal("chain must deny")
	}
}
