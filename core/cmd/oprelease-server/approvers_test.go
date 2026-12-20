package main

import (
	"slices"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
)

func TestApplyApprovers(t *testing.T) {
	cfg := lifecycle.Example()
	if err := applyApprovers(&cfg, "qa=qa-lead, release-manager; prod=release-manager, platform"); err != nil {
		t.Fatal(err)
	}
	if e, _ := cfg.Environment("qa"); !slices.Equal(e.Approvers, []string{"qa-lead", "release-manager"}) {
		t.Fatalf("qa %v", e.Approvers)
	}
	if e, _ := cfg.Environment("dev"); len(e.Approvers) != 0 {
		t.Fatalf("dev %v", e.Approvers)
	}
	for _, bad := range []string{"staging=x", "prod", "prod=bad name", "prod=release-manager"} { // prod needs 2 approvals
		c := lifecycle.Example()
		if err := applyApprovers(&c, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
