package server

import (
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/approval"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
)

// A requirement linked after its release is already live in the last
// environment is delivered at once, not at some later deployment.
func TestLinkToLiveReleaseMarksDelivered(t *testing.T) {
	c := setupConsole(t)
	if code, out := post(t, c.srv.URL, "push", "d1", mainPush, github.Sign(secret, mainPush)); code != 202 {
		t.Fatalf("push %d %v", code, out)
	}
	rel := c.lc.Releases()[0]
	finish := func(env string) {
		t.Helper()
		for _, d := range c.lc.Deployments(nil) {
			if d.Environment == env && d.ReleaseID == rel.ID {
				c.lc.Start(d.ID, "run-"+env)
				if _, err := c.lc.Finish(d.ID, lifecycle.Outcome{Succeeded: true, ConfigRootHashes: map[string]string{"net": "sha256:1"}}); err != nil {
					t.Fatal(env, err)
				}
				return
			}
		}
		t.Fatal("no deployment in", env)
	}
	approve := func(env string, who ...string) {
		t.Helper()
		for _, d := range c.lc.Deployments(nil) {
			if d.Environment == env && d.ReleaseID == rel.ID {
				for _, u := range who {
					if _, err := c.lc.Decide(d.ID, u, approval.Approve, "ok"); err != nil {
						t.Fatal(env, u, err)
					}
				}
			}
		}
	}
	finish("dev")
	approve("qa", "alice")
	finish("qa")
	if _, _, err := c.lc.Promote(rel.ID, "prod", "tarun"); err != nil {
		t.Fatal(err)
	}
	approve("prod", "alice", "bob")
	finish("prod")

	var e engagements.Engagement
	if code := c.call("tarun", "POST", "/api/engagements", map[string]any{"name": "Cold chain", "customer": "Northfield", "goLive": "2027-02-01",
		"environments": []string{"dev", "qa", "prod"}}, &e); code != 201 {
		t.Fatalf("create %d", code)
	}
	var q engagements.Requirement
	c.call("tarun", "POST", "/api/engagements/"+e.ID+"/requirements", map[string]any{"title": "Late penalties", "priority": "must", "status": "agreed"}, &q)
	q.Status = "agreed"
	q.Delivery = []engagements.DeliveryLink{{Kind: "release", Ref: rel.ID, Note: "o/app"}}
	if code := c.call("tarun", "PUT", "/api/engagements/"+e.ID+"/requirements/"+q.ID, q, &q); code != 200 {
		t.Fatalf("link %d", code)
	}
	if q.Status != "delivered" {
		t.Fatalf("linked to a release live in prod, status %q", q.Status)
	}
}
