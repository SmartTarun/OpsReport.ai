package server

import (
	"net/http"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/cost"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
)

type boardReply struct {
	ID, Customer     string
	SignedOff        int
	AwaitingApproval int
	StoryCounts      map[string]int
	Stories          []engagements.Story
	Agreements       []engagements.Agreement
	Approvals        []lifecycle.InboxItem
	Costs            []environmentCost
}

func TestDashboardAPI_EngagementsInOneView(t *testing.T) {
	c := setupConsole(t)
	var out []boardReply
	if code := c.call("tarun", "GET", "/api/fde/dashboard", nil, &out); code != 200 || out == nil || len(out) != 0 {
		t.Fatalf("no engagements: %d %+v", code, out)
	}

	if code := c.call("tarun", "POST", "/api/repos", map[string]string{"Name": "orders-infra"}, nil); code != 201 {
		t.Fatalf("repo %d", code)
	}
	file := `version: 1
workspaces:
  - name: app
    dir: infra
policies:
  dir: policies
  rules:
    - {id: security.baseline, category: security, query: data.oprelease.security.deny}
    - {id: network.private, category: network, query: data.oprelease.network.deny}
cost:
  monthlyLimit: 200
monitoring:
  probes:
    - {name: health, type: http, url: "http://127.0.0.1:1/healthz"}
environments:
  qa:
    cost: {monthlyLimit: 50}
`
	if v := checkPipeline([]byte(file)); !v.Valid {
		t.Fatalf("test file: %+v", v.Problems)
	}
	if code := c.call("tarun", "POST", "/api/repos/tarun/orders-infra/commits", map[string]any{"branch": "main", "message": "pipeline",
		"writes": map[string]string{".oprelease.yml": file, "infra/main.tf": "# empty\n"}}, nil); code >= 300 {
		t.Fatalf("commit %d", code)
	}
	for _, e := range []map[string]any{{"name": "Orders platform", "customer": "Acme Retail", "repos": []string{"tarun/orders-infra"}}, {"name": "Tracking", "customer": "Globex Logistics"}} {
		if code := c.call("tarun", "POST", "/api/engagements", e, nil); code != 201 {
			t.Fatalf("engagement %d", code)
		}
	}
	const acme = "acme-retail-orders-platform"
	if _, err := c.es.AddRequirement(acme, engagements.Requirement{Title: "Receipts stay private", Priority: "must", Status: "delivered"}, "tarun"); err != nil {
		t.Fatal(err)
	}

	// The pushed release is live in dev and waits for a person before qa.
	dev := c.lc.Deployments(nil)[0]
	run := c.eng.Store().List()[0]
	if _, err := c.eng.Store().Update(run.ID, func(r *pipeline.Run) { r.Cost = &cost.Report{Currency: "USD", After: 12.5} }); err != nil {
		t.Fatal(err)
	}
	if _, err := c.lc.Start(dev.ID, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.lc.Finish(dev.ID, lifecycle.Outcome{Succeeded: true, ConfigRootHashes: map[string]string{"app": "sha256:1"}}); err != nil {
		t.Fatal(err)
	}

	if code := c.call("alice", "GET", "/api/fde/dashboard", nil, &out); code != 200 || len(out) != 2 {
		t.Fatalf("dashboard %d %+v", code, out)
	}
	by := map[string]boardReply{}
	for _, b := range out {
		by[b.Customer] = b
	}
	a, g := by["Acme Retail"], by["Globex Logistics"]
	if a.ID != acme || len(a.Stories) != 1 || a.StoryCounts["delivered"] != 1 || len(a.Agreements) != 1 || a.Agreements[0].State != "waiting" {
		t.Fatalf("acme %+v", a)
	}
	if len(a.Approvals) != 1 || a.Approvals[0].Deployment.Environment != "qa" || !a.Approvals[0].CanDecide || a.AwaitingApproval != 1 {
		t.Fatalf("approvals %+v", a.Approvals)
	}
	if len(a.Costs) != 1 || a.Costs[0] != (environmentCost{Repo: "tarun/orders-infra", Environment: "dev", Monthly: 12.5, Limit: 200, Currency: "USD"}) {
		t.Fatalf("costs %+v", a.Costs)
	}
	// One customer's delivery data never shows under another.
	if g.Approvals == nil || g.Costs == nil || len(g.Approvals)+len(g.Costs)+len(g.Stories)+len(g.Agreements) != 0 {
		t.Fatalf("globex %+v", g)
	}

	// The person who pushed sees it, but cannot approve it.
	c.call("tarun", "GET", "/api/fde/dashboard", nil, &out)
	for _, b := range out {
		if b.ID == acme && b.Approvals[0].CanDecide {
			t.Fatal("the pusher may not approve their own change")
		}
	}

	res, err := http.Get(c.srv.URL + "/api/fde/dashboard")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without a session: %d", res.StatusCode)
	}
}
