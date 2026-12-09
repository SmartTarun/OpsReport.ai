package policy_test

import (
	"context"
	"errors"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/policy"
)

type fixed struct {
	name string
	d    policy.Decision
	err  error
	hits *int
}

func (f fixed) Name() string { return f.name }
func (f fixed) Evaluate(context.Context, policy.Subject) (policy.Decision, error) {
	if f.hits != nil {
		*f.hits++
	}
	return f.d, f.err
}

func TestEmptyChainAllows(t *testing.T) {
	if _, err := (policy.Chain{}).Evaluate(context.Background(), policy.Subject{}); err != nil {
		t.Fatal(err)
	}
}

func TestChainStopsAtFirstDenial(t *testing.T) {
	var after int
	c := policy.Chain{
		fixed{name: "a", d: policy.Decision{Allowed: true, Reason: "ok"}},
		fixed{name: "b", d: policy.Decision{Allowed: false, Reason: "cost over budget"}},
		fixed{name: "c", d: policy.Decision{Allowed: true}, hits: &after},
	}
	ds, err := c.Evaluate(context.Background(), policy.Subject{})
	if !errors.Is(err, policy.ErrDenied) {
		t.Fatalf("want ErrDenied, got %v", err)
	}
	if len(ds) != 2 || ds[1].Gate != "b" || after != 0 {
		t.Fatalf("decisions=%+v after=%d", ds, after)
	}
}

func TestGateErrorFailsClosed(t *testing.T) {
	c := policy.Chain{fixed{name: "opa", err: errors.New("opa unreachable")}}
	ds, err := c.Evaluate(context.Background(), policy.Subject{})
	if !errors.Is(err, policy.ErrDenied) || ds[0].Allowed {
		t.Fatalf("gate error must deny: %v %+v", err, ds)
	}
}
