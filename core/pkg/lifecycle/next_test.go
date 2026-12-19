package lifecycle

import (
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/approval"
)

func TestNextStepAndPromotions(t *testing.T) {
	s := open(t, t.TempDir(), Example())
	var finished []Deployment
	s.OnFinished(func(d Deployment) { finished = append(finished, d) })
	r, dev, _, _ := s.CreateRelease(in)
	if n, _ := s.Next(r.ID); n.Waiting != "deploying" || n.Environment != "dev" {
		t.Fatalf("%+v", n)
	}
	succeed(t, s, dev, cfgA)
	if len(finished) != 1 || finished[0].Environment != "dev" || finished[0].Status != Succeeded {
		t.Fatalf("finished = %+v", finished)
	}
	n, _ := s.Next(r.ID) // qa auto-requested, waiting for an approval
	if n.Waiting != "approval" || n.Detail != "0 of 1 approvals for qa" {
		t.Fatalf("%+v", n)
	}
	qa, _, _ := s.Promote(r.ID, "qa", "tarun")
	qa, _ = s.Decide(qa.ID, "alice", approval.Approve, "")
	succeed(t, s, qa, cfgA)
	n, _ = s.Next(r.ID)
	if n.Waiting != "promotion" || n.Environment != "prod" || !strings.Contains(n.Detail, "waiting for someone to promote it to prod") {
		t.Fatalf("%+v", n)
	}
	ps := s.Promotions()
	if len(ps) != 1 || ps[0].Release.ID != r.ID || ps[0].Next.Environment != "prod" {
		t.Fatalf("%+v", ps)
	}
	prod, _, _ := s.Promote(r.ID, "prod", "bob")
	if len(s.Promotions()) != 0 {
		t.Fatal("a promoted release is still listed as waiting")
	}
	s.Decide(prod.ID, "alice", approval.Approve, "")
	prod, _ = s.Decide(prod.ID, "carol", approval.Approve, "")
	succeed(t, s, prod, cfgA)
	if n, _ := s.Next(r.ID); n.Waiting != "done" || n.Detail != "live in prod" {
		t.Fatalf("%+v", n)
	}
	if last := finished[len(finished)-1]; last.Environment != "prod" {
		t.Fatalf("%+v", last)
	}
	// an older release overtaken by a newer one in prod is not offered
	in2 := in
	in2.Commit = strings.Repeat("b", 40)
	r0, dev0, _, _ := s.CreateRelease(in2)
	in3 := in
	in3.Commit = strings.Repeat("c", 40)
	succeed(t, s, dev0, cfgA)
	_ = r0
	if _, _, err := s.Promote("rel-nope", "qa", "x"); err == nil {
		t.Fatal("unknown release promoted")
	}
	if _, err := s.Next("rel-nope"); err == nil {
		t.Fatal("unknown release has a next step")
	}
	// failed
	r3, dev3, _, _ := s.CreateRelease(in3)
	s.Start(dev3.ID, "run")
	s.Finish(dev3.ID, Outcome{Succeeded: false, Reason: "unit tests failed"})
	if n, _ := s.Next(r3.ID); n.Waiting != "failed" || !strings.Contains(n.Detail, "unit tests failed") {
		t.Fatalf("%+v", n)
	}
}

func TestPromotionsSkipOvertakenReleases(t *testing.T) {
	cfg := Example()
	cfg.Environments[1].AutoPromote = false
	cfg.Environments[1].Approvals = 0
	s := open(t, t.TempDir(), cfg)
	old, d1, _, _ := s.CreateRelease(in)
	succeed(t, s, d1, cfgA)
	in2 := in
	in2.Commit = strings.Repeat("b", 40)
	nw, d2, _, _ := s.CreateRelease(in2)
	succeed(t, s, d2, cfgA)
	q, _, _ := s.Promote(nw.ID, "qa", "tarun")
	succeed(t, s, q, cfgA)
	ps := s.Promotions()
	if len(ps) != 1 || ps[0].Release.ID != nw.ID || ps[0].Next.Environment != "prod" {
		t.Fatalf("old %s should be overtaken: %+v", old.ID, ps)
	}
}
