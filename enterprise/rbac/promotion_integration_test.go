//go:build integration

package rbac_test

// Integration: enterprise RBAC gate wired in front of core's state lock,
// using only core's public packages.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock/memlock"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/policy"
)

func promote(ctx context.Context, l lock.Locker, gates policy.Chain, s policy.Subject, apply func() error) error {
	if _, err := gates.Evaluate(ctx, s); err != nil {
		return err // denied before any state lock is taken
	}
	return lock.WithLock(ctx, l, "tfstate/"+s.Target, s.Principal, time.Minute,
		func(context.Context, lock.Info) error { return apply() })
}

func TestDeniedPromotionNeverTouchesStateLock(t *testing.T) {
	l := memlock.New()
	applied := false
	err := promote(context.Background(), l, policy.Chain{gate()},
		policy.Subject{Principal: "dev1", Groups: []string{"dev"}, Tenant: "acme", Action: "promote", Target: "prod/db"},
		func() error { applied = true; return nil })
	if !errors.Is(err, policy.ErrDenied) || applied {
		t.Fatalf("err=%v applied=%v", err, applied)
	}
}

func TestAllowedPromotionFailingApplyReleasesLock(t *testing.T) {
	l := memlock.New()
	s := policy.Subject{Principal: "sre1", Groups: []string{"sre"}, Tenant: "acme", Action: "promote", Target: "prod/db"}
	if err := promote(context.Background(), l, policy.Chain{gate()}, s,
		func() error { return errors.New("terraform apply failed") }); err == nil {
		t.Fatal("want apply error")
	}
	// A retry (idempotent re-run) must be able to take the lock again.
	if err := promote(context.Background(), l, policy.Chain{gate()}, s, func() error { return nil }); err != nil {
		t.Fatalf("retry blocked by leaked lock: %v", err)
	}
}
